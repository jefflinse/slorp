import assert from 'node:assert/strict'
import { after, before, test, type TestContext } from 'node:test'
import { randomUUID } from 'node:crypto'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import plugin, { Slorp } from './slorp.ts'
import { PRESENCE_PREFIX } from './presence.ts'

// The harness chooses the native endpoint: one the caller set is put back after.
const inheritedEndpoint = process.env.SLORP_OPENCODE_URL
before(() => { delete process.env.SLORP_OPENCODE_URL })
after(() => { if (inheritedEndpoint === undefined) delete process.env.SLORP_OPENCODE_URL; else process.env.SLORP_OPENCODE_URL = inheritedEndpoint })

const SID = 'sesTop'
const DIR = '/work/proj'
const usage = { input: 100, output: 20, reasoning: 5, cache: { read: 30, write: 10 } }
const info = (id = SID, extra = {}) => ({ id, projectID: 'project', location: { directory: DIR }, time: { created: 100, updated: 200 },
  agent: 'build', model: { providerID: 'openai', id: 'model', variant: 'high' }, tokens: usage, cost: 0, ...extra })
const user = (id = 'msgUser', text = 'hello', at = 300) => ({ id, type: 'user', text, time: { created: at } })
const assistant = (id = 'msgAnswer', text = 'answer', at = 400, extra = {}) => ({ id, type: 'assistant', time: { created: at, completed: at + 1 },
  agent: 'build', model: { providerID: 'openai', id: 'model', variant: 'high' }, tokens: usage, cost: 0.25, content: [{ type: 'text', text }], ...extra })
const settle = async () => { for (let i = 0; i < 25; i++) await new Promise(resolve => setImmediate(resolve)) }

async function world(t: TestContext, managed?: { file: string; run: string }, configure?: (w: any) => void) {
  t.mock.timers.enable({ apis: ['setInterval', 'setTimeout', 'Date'], now: 10000 })
  const w = {
    infos: { [SID]: info() } as Record<string, any>,
    messages: { [SID]: [user(), assistant()] } as Record<string, any[]>,
    active: {} as Record<string, { type: 'running' }>,
    pending: {} as Record<string, any[]>,
    forms: {} as Record<string, any[]>,
    posts: [] as { path: string; body: any; headers: Headers; signal?: AbortSignal | null }[],
    requests: [] as { path: string; method: string; body: any; signal?: AbortSignal | null }[],
    prompts: [] as any[],
    permissions: [] as any[],
    replies: {} as Record<string, (body: any) => any>,
    reads: {} as Record<string, () => Promise<void>>,
    failPrompt: false,
    failPermission: false,
    listCalls: [] as any[],
    listPages: undefined as ((input: any) => any) | undefined,
    hooks: {} as Record<string, (input: any) => Promise<void>>,
    rpc: undefined as any,
    streamSignal: undefined as AbortSignal | undefined,
  }
  configure?.(w)
  const env = { file: process.env.SLORP_MANAGED_FILE, run: process.env.SLORP_MANAGED_RUN }
  if (managed) { process.env.SLORP_MANAGED_FILE = managed.file; process.env.SLORP_MANAGED_RUN = managed.run }
  else { delete process.env.SLORP_MANAGED_FILE; delete process.env.SLORP_MANAGED_RUN }
  const oldFetch = globalThis.fetch
  t.after(() => {
    globalThis.fetch = oldFetch
    for (const [key, value] of [['SLORP_MANAGED_FILE', env.file], ['SLORP_MANAGED_RUN', env.run]]) {
      if (value === undefined) delete process.env[key!]; else process.env[key!] = value
    }
  })
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    const at = new URL(url), body = init.body ? JSON.parse(String(init.body)) : undefined
    if (at.host === '127.0.0.1:4096') {
      w.requests.push({ path: at.pathname + at.search, method: init.method ?? 'GET', body, signal: init.signal })
      if (at.pathname === '/api/info') return Response.json({ pid: process.pid })
      const match = /^\/api\/session\/([^/]+)\/(message|form)(?:\/([^/]+))?(\/reply)?$/.exec(at.pathname)
      const savedMessages = match?.[2] === 'message' ? structuredClone(w.messages[match[1]!] ?? []) : []
      const savedForms = match?.[2] === 'form' ? structuredClone(w.forms[match[1]!] ?? []) : []
      await w.reads[at.pathname]?.()
      if (at.pathname === '/api/session/active') return Response.json({ data: w.active })
      if (match) {
        const [, id, resource, key] = match
        if (resource === 'form') {
          if (init.method !== 'GET') return new Response(null, { status: 204 })
          return Response.json({ data: savedForms })
        }
        const messages = savedMessages
        if (key) return Response.json({ data: messages.find(m => m.id === key) })
        const limit = Number(at.searchParams.get('limit')), order = at.searchParams.get('order')
        const data = order === 'desc' ? [...messages].reverse().slice(0, limit) : messages
        return Response.json({ data, cursor: { next: null } })
      }
      throw new Error(`Unexpected native route: ${url}`)
    }
    w.posts.push({ path: at.pathname, body, headers: new Headers(init.headers), signal: init.signal })
    const abort = new Promise<never>((_, reject) => {
      if (init.signal?.aborted) reject(new Error('aborted'))
      init.signal?.addEventListener('abort', () => reject(new Error('aborted')), { once: true })
    })
    const result = await Promise.race([Promise.resolve().then(() => w.replies[at.pathname]?.(body)), abort])
    return result instanceof Response ? result : result === undefined ? new Response(null, { status: 204 }) : Response.json(result)
  }) as typeof fetch
  const queue: any[] = []
  let wake = () => {}
  const ctx = {
    app: { version: '2.4.3' }, options: { url: 'http://bridge', revision: 'revision', opencodeURL: managed ? undefined : 'http://127.0.0.1:4096' },
    location: { directory: DIR, project: { id: 'project' } },
    session: {
      get: async ({ sessionID }: any) => { const result = structuredClone(w.infos[sessionID]); await w.reads[`info:${sessionID}`]?.(); if (!result) throw new Error('not found'); return result },
      list: async (input: any) => {
        w.listCalls.push(input)
        return w.listPages?.(input) ?? { data: Object.values(w.infos).filter(s => s.parentID === input.parentID), cursor: { next: null } }
      },
      prompt: async (input: any) => { w.prompts.push(input); if (w.failPrompt) throw new Error('unreachable'); return {} },
      hook: async (name: string, callback: any) => { w.hooks[name] = callback; return { dispose: async () => {} } },
    },
    permission: {
      list: async ({ sessionID }: any) => { const result = structuredClone(w.pending[sessionID] ?? []); await w.reads[`permission:${sessionID}`]?.(); return result },
      reply: async (input: any) => { w.permissions.push(input); if (w.failPermission) throw new Error('unreachable') },
    },
    model: { list: async () => ({ data: [{ id: 'model', providerID: 'openai', limit: { context: 128000 }, settings: {}, package: undefined }] }) },
    provider: { get: async () => ({ data: { id: 'openai', package: '@opencode/ai/providers/openai', settings: {} } }) },
    integration: { connection: { active: async () => undefined } },
    vcs: { get: async () => ({ data: { branch: { current: 'main' } } }) },
    rpc: { register: async (_: any, handlers: any) => { w.rpc = handlers; return { dispose: async () => {}, events: { emit: async () => {} } } } },
    event: { subscribe: async function* ({ signal }: any) {
      w.streamSignal = signal
      signal.addEventListener('abort', () => wake(), { once: true })
      while (!signal.aborted) {
        if (!queue.length) await new Promise<void>(resolve => { wake = resolve })
        while (queue.length && !signal.aborted) yield queue.shift()
      }
    } },
  }
  const dispose = await Slorp(ctx as any)
  t.after(dispose)
  await settle()
  let seq = 0
  const terminalId = randomUUID()
  const emit = async (type: string, data: object, extra = {}) => {
    queue.push({ id: `evt${++seq}`, created: Date.now(), type, data, location: { directory: DIR }, ...extra })
    wake()
    await settle()
  }
  return { w, ctx, dispose, emit, settle,
    to: (path: string) => w.posts.filter(p => p.path === path).map(p => p.body),
    snapshot: () => w.posts.filter(p => p.path === '/api/bridge/poll').at(-1)?.body.snapshot,
    tick: async (ms = 2000) => { t.mock.timers.tick(ms); await settle() },
    open: async (sessionId = SID, extra = {}) => {
      await w.rpc.presence({ command: PRESENCE_PREFIX + JSON.stringify({ version: 1, terminalId, sequence: ++seq, directory: DIR, projectID: 'project', sessionId, ...extra }) })
      await settle()
    },
    say: async (text = 'new prompt', id = 'msgNew') => {
      w.messages[SID]!.push(user(id, text, Date.now()))
      await emit('session.inbox.delivered', { sessionID: SID, inboxID: id })
    },
  }
}

test('V2 definition, idle presence discovery and retained snapshot contract', async t => {
  assert.equal(plugin.id, 'slorp')
  assert.equal(plugin.setup, Slorp)
  const o = await world(t)
  assert.equal(o.to('/api/bridge/poll').length, 0)
  await o.open()
  await o.tick()
  const poll = o.to('/api/bridge/poll').at(-1)
  assert.equal(poll.pluginVersion, '0.9.0')
  assert.equal(poll.pluginRevision, 'revision')
  assert.equal(poll.pluginTui, true)
  assert.equal(poll.branch, 'main')
  assert.equal(poll.cwd, DIR)
  assert.equal(poll.snapshot.lastPrompt, 'hello')
  assert.equal(poll.snapshot.lastReply, 'answer')
  assert.equal(poll.snapshot.model, 'openai/model')
  assert.equal(poll.snapshot.reasoning, 'high')
  assert.deepEqual(poll.snapshot.used, { in: 100, out: 25, cacheRead: 30, cacheWrite: 10 })
  assert.equal(poll.snapshot.costUsd, 0.25)
})

test('startup discovers active roots but excludes unrelated locations', async t => {
  const o = await world(t, undefined, w => {
    w.active = { [SID]: { type: 'running' }, sesOther: { type: 'running' } }
    w.infos.sesOther = info('sesOther', { location: { directory: '/other' } })
  })
  await o.tick()
  assert.deepEqual([...new Set(o.to('/api/bridge/poll').map(p => p.sessionId))], [SID])
  assert.equal(o.snapshot().status, 'working')
})

test('presence project, directory, session identity and lease checks fence discovery', async t => {
  const o = await world(t)
  await o.open(SID, { projectID: 'other' })
  await o.open(SID, { directory: '/other' })
  await o.open(SID, { workspaceID: 'unsupported' })
  assert.equal(o.to('/api/bridge/poll').length, 0)
  let release = () => {}
  o.w.reads[`info:${SID}`] = () => new Promise<void>(resolve => { release = resolve })
  await o.open()
  await o.open(SID, { directory: '/other' })
  release()
  await settle()
  assert.equal(o.to('/api/bridge/poll').length, 0)
})

test('presence expiry changes indicator without retiring a live session', async t => {
  const o = await world(t)
  await o.open()
  await o.tick(12000)
  const poll = o.to('/api/bridge/poll').at(-1)
  assert.equal(poll.pluginTui, false)
  assert.equal(poll.sessionId, SID)
})

test('only durable delivered user input starts turns; replies use current V2 session selection', async t => {
  const o = await world(t)
  assert.deepEqual(Object.keys(o.w.hooks), ['context'])
  await o.emit('session.inbox.enqueued', { sessionID: SID, inboxID: 'pending', item: { type: 'user', payload: { text: 'pending' } } })
  assert.equal(o.to('/api/bridge/event').filter(e => e.type === 'turn.start').length, 0)
  await o.say('durable prompt')
  assert.equal(o.to('/api/bridge/event').filter(e => e.type === 'turn.start').at(-1).text, 'durable prompt')
  o.w.replies['/api/bridge/poll'] = () => ({ replies: [{ id: 'reply1', text: 'from Slorp' }] })
  await o.tick()
  assert.deepEqual(o.w.prompts, [{ sessionID: SID, text: 'from Slorp', metadata: { slorpReply: 'reply1' } }])
  assert.deepEqual(o.to('/api/bridge/ack'), [{ id: 'reply1', state: 'delivered' }])
})

test('reply failures are dropped and acknowledgement retries never resubmit input', async t => {
  const o = await world(t)
  await o.open()
  let claim = true, ack = 0
  o.w.failPrompt = true
  o.w.replies['/api/bridge/poll'] = () => claim ? (claim = false, { replies: [{ id: 'reply1', text: 'reply' }] }) : {}
  o.w.replies['/api/bridge/ack'] = () => ++ack === 1 ? new Response(null, { status: 503 }) : {}
  await o.tick()
  await o.tick()
  assert.equal(o.w.prompts.length, 1)
  assert.ok(o.to('/api/bridge/ack').every(a => a.state === 'dropped'))
  assert.ok(ack >= 2)
})

test('context hook reads V2 model catalog and quota capabilities', async t => {
  const o = await world(t)
  await o.open()
  await o.w.hooks.context!({ sessionID: SID, model: { providerID: 'openai', id: 'model' } })
  await settle()
  await o.tick()
  assert.equal(o.snapshot().contextWindow, 128000)
  assert.equal(o.to('/api/bridge/poll').at(-1).providerLimits[0].status, 'auth_required')
})

test('durable selection events outrank stale transcript metadata and can clear a variant', async t => {
  const o = await world(t)
  await o.open()
  assert.equal(o.snapshot().contextWindow, 128000)
  await o.emit('session.agent.selected', { sessionID: SID, agent: 'review' })
  await o.emit('session.model.selected', { sessionID: SID, model: { providerID: 'openai', id: 'model' } })
  await o.emit('session.step.ended', { sessionID: SID })
  await o.tick()
  assert.equal(o.snapshot().reasoning, '')
  assert.equal(o.snapshot().model, 'openai/model')
})

test('retry, completed answer, failure and interruption update bridge status', async t => {
  const o = await world(t)
  await o.say()
  await o.emit('session.retry.scheduled', { sessionID: SID, error: { message: 'rate limited' } })
  await o.tick()
  assert.equal(o.snapshot().waitingFor, 'Retrying: rate limited')
  o.w.messages[SID]!.push(assistant('msgDone', 'finished', Date.now() + 1))
  await o.emit('session.execution.succeeded', { sessionID: SID })
  await o.tick()
  assert.equal(o.snapshot().status, 'idle')
  assert.equal(o.snapshot().lastReply, 'finished')
  await o.emit('session.execution.failed', { sessionID: SID, error: { message: 'provider down' } })
  await o.tick()
  assert.equal(o.snapshot().status, 'failed')
  assert.equal(o.snapshot().waitingFor, 'provider down')
  await o.emit('session.execution.interrupted', { sessionID: SID, reason: 'user' })
  await o.tick()
  assert.equal(o.snapshot().status, 'idle')
})

test('permissions use V2 scoped reply once and preserve denial feedback', async t => {
  const o = await world(t)
  o.w.replies['/api/bridge/permission'] = () => ({ id: 'approval', answerable: true })
  o.w.replies['/api/bridge/permission/wait'] = () => ({ state: 'deny', message: 'wrong environment' })
  await o.emit('permission.asked', { id: 'perm1', sessionID: SID, action: 'shell', resources: ['deploy'], metadata: { command: 'deploy production' } })
  assert.equal(o.to('/api/bridge/permission')[0].input, 'deploy production')
  assert.deepEqual(o.w.permissions, [{ sessionID: SID, requestID: 'perm1', decision: 'reject', message: 'The user denied this in Slorp and said: wrong environment' }])
})

test('terminal permission settlement cancels pending Slorp wait and retries done', async t => {
  const o = await world(t)
  o.w.replies['/api/bridge/permission'] = () => ({ id: 'approval', answerable: true })
  o.w.replies['/api/bridge/permission/wait'] = () => new Promise(() => {})
  let done = 0
  o.w.replies['/api/bridge/permission/done'] = () => ++done === 1 ? new Response(null, { status: 503 }) : {}
  await o.emit('permission.asked', { id: 'perm1', sessionID: SID, action: 'edit', resources: ['file'] })
  const wait = o.w.posts.find(p => p.path.endsWith('/wait'))!
  await o.emit('permission.replied', { requestID: 'perm1', sessionID: SID, decision: 'once' })
  assert.equal(wait.signal?.aborted, true)
  await o.tick()
  assert.ok(done >= 2)
  assert.equal(o.w.permissions.length, 0)
})

test('forms map ordered selections to keyed values and cancellation', async t => {
  const o = await world(t)
  o.w.replies['/api/bridge/permission'] = () => ({ id: randomUUID(), answerable: true })
  o.w.replies['/api/bridge/permission/wait'] = () => ({ state: 'allow', selections: [['Production'], ['One', 'Two'], ['Yes']] })
  const form = { id: 'form1', sessionID: SID, title: 'Deploy', fields: [
    { key: 'env', type: 'string', options: [{ label: 'Production', value: 'prod' }], custom: false },
    { key: 'zones', type: 'multiselect', options: [{ label: 'One', value: '1' }, { label: 'Two', value: '2' }] },
    { key: 'ready', type: 'boolean' },
  ] }
  await o.emit('form.created', { form })
  assert.deepEqual(o.w.requests.find(r => r.method === 'POST' && r.path.endsWith('/reply'))?.body, { answer: { env: 'prod', zones: ['1', '2'], ready: true } })
  o.w.replies['/api/bridge/permission/wait'] = () => ({ state: 'deny' })
  await o.emit('form.created', { form: { ...form, id: 'form2' } })
  assert.ok(o.w.requests.some(r => r.method === 'DELETE' && r.path.endsWith('/form/form2')))
})

test('conditional or external forms and oversized permissions remain terminal-only', async t => {
  const o = await world(t)
  o.w.replies['/api/bridge/permission'] = () => ({ id: randomUUID(), answerable: false })
  await o.emit('form.created', { form: { id: 'form1', sessionID: SID, title: 'Auth', fields: [{ type: 'external', key: 'auth', url: 'https://example.com' }] } })
  assert.equal(o.to('/api/bridge/permission').at(-1).canAnswer, false)
  await o.emit('form.cancelled', { id: 'form1', sessionID: SID })
  await o.emit('permission.asked', { id: 'perm1', sessionID: SID, action: 'shell', resources: ['x'.repeat(9000)] })
  assert.equal(o.to('/api/bridge/permission').at(-1).canAnswer, false)
})

test('history hydrates nested subagents, totals, failed outcomes and epoch redelivery', async t => {
  const o = await world(t, undefined, w => {
    w.infos.sesChild = info('sesChild', { parentID: SID, agent: 'explore', title: 'Inspect' })
    w.infos.sesGrandchild = info('sesGrandchild', { parentID: 'sesChild' })
    w.messages.sesChild = [user('msgChildUser', 'inspect'), assistant('msgChild', 'child report')]
    w.messages.sesGrandchild = [user('msgGrandUser', 'deep inspect'), assistant('msgGrand', 'grandchild report')]
  })
  o.w.replies['/api/bridge/poll'] = () => ({ epoch: 'first' })
  await o.open('sesChild')
  await o.tick()
  const records = o.to('/api/bridge/subagent')
  assert.ok(records.some(r => r.subagent.id === 'sesChild' && r.subagent.depth === 1 && r.report.report === 'child report'))
  assert.ok(records.some(r => r.subagent.id === 'sesGrandchild' && r.subagent.parentId === 'sesChild' && r.subagent.depth === 2))
  assert.equal(o.snapshot().costUsd, 0.75)
  const count = records.length
  await o.tick()
  assert.equal(o.to('/api/bridge/subagent').length, count)
  o.w.replies['/api/bridge/poll'] = () => ({ epoch: 'second' })
  await o.tick()
  assert.equal(o.to('/api/bridge/subagent').length, count + 2)
  await o.emit('session.execution.failed', { sessionID: 'sesChild', error: { message: 'failed' } })
  await o.tick()
  assert.equal(o.to('/api/bridge/subagent').filter(r => r.subagent.id === 'sesChild').at(-1).subagent.status, 'failed')
})

test('child discovery consumes V2 cursors and withheld totals recover after read failure', async t => {
  const o = await world(t)
  o.w.infos.sesChild = info('sesChild', { parentID: SID })
  o.w.messages.sesChild = [assistant()]
  let failed = true
  o.w.listPages = input => {
    if (input.parentID !== SID && input.cursor !== 'page2') return { data: [], cursor: {} }
    if (failed) throw new Error('temporarily unavailable')
    if (!input.cursor) return { data: [], cursor: { next: 'page2' } }
    return { data: [o.w.infos.sesChild], cursor: {} }
  }
  await o.open()
  assert.equal(o.snapshot().used, undefined)
  failed = false
  await o.tick()
  assert.ok(o.w.listCalls.some(c => c.cursor === 'page2'))
  assert.equal(o.snapshot().costUsd, 0.5)
})

test('session deletion fences late hydration and stops bridge traffic', async t => {
  const o = await world(t)
  await o.open()
  let release = () => {}
  o.w.reads[`/api/session/${SID}/message`] = () => new Promise<void>(resolve => { release = resolve })
  await o.emit('session.text.ended', { sessionID: SID })
  await o.emit('session.deleted', { sessionID: SID })
  const before = o.w.posts.length
  release()
  await o.tick()
  assert.equal(o.w.posts.length, before)
})

test('managed activation requires valid control and run token; removal cancels waits', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'slorp-v2-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const file = join(dir, 'control.json')
  const o = await world(t, { file, run: 'private-run' })
  await o.say()
  await o.tick()
  assert.equal(o.w.posts.length, 0)
  await writeFile(file, JSON.stringify({ sessionId: SID, opencodeURL: 'http://127.0.0.1:4096' }))
  await o.tick()
  await o.tick()
  assert.ok(o.to('/api/bridge/poll').length > 0)
  assert.ok(o.w.posts.every(p => p.headers.get('X-Slorp-Run') === 'private-run'))
  o.w.replies['/api/bridge/permission'] = () => ({ id: 'approval', answerable: true })
  o.w.replies['/api/bridge/permission/wait'] = () => new Promise(() => {})
  await o.emit('permission.asked', { id: 'perm1', sessionID: SID, action: 'edit', resources: ['file'] })
  const wait = o.w.posts.find(p => p.path.endsWith('/wait'))!
  await rm(file)
  await o.tick()
  assert.equal(wait.signal?.aborted, true)
  const before = o.w.posts.length
  await o.tick()
  assert.equal(o.w.posts.length, before)
})

test('cleanup aborts stream, pending bridge waits and timers', async t => {
  const o = await world(t)
  await o.open()
  o.w.replies['/api/bridge/permission'] = () => ({ id: 'approval', answerable: true })
  o.w.replies['/api/bridge/permission/wait'] = () => new Promise(() => {})
  await o.emit('permission.asked', { id: 'perm1', sessionID: SID, action: 'edit', resources: ['file'] })
  await o.dispose()
  assert.equal(o.w.streamSignal?.aborted, true)
  assert.equal(o.w.posts.find(p => p.path.endsWith('/wait'))!.signal?.aborted, true)
  await settle()
  const before = o.w.posts.length
  await o.tick(60000)
  assert.equal(o.w.posts.length, before)
})

test('late permission and form list snapshots cannot resurrect unknown settled requests', async t => {
  const o = await world(t)
  let permissions = () => {}, forms = () => {}
  o.w.pending[SID] = [{ id: 'perm1', sessionID: SID, action: 'edit', resources: ['file'] }]
  o.w.forms[SID] = [{ id: 'form1', sessionID: SID, title: 'Question', fields: [{ type: 'string', key: 'reply' }] }]
  o.w.reads[`permission:${SID}`] = () => new Promise<void>(resolve => { permissions = resolve })
  o.w.reads[`/api/session/${SID}/form`] = () => new Promise<void>(resolve => { forms = resolve })
  await o.open()
  await o.emit('permission.replied', { requestID: 'perm1', sessionID: SID, decision: 'once' })
  await o.emit('form.cancelled', { id: 'form1', sessionID: SID })
  permissions(); forms()
  await settle()
  assert.equal(o.to('/api/bridge/permission').length, 0)
})

test('failed waiting scans retain settlement fences until both lists finish and then retry', async t => {
  for (const failed of ['permission', 'form']) await t.test(failed, async t => {
    const o = await world(t)
    const permissionPath = `permission:${SID}`, formPath = `/api/session/${SID}/form`
    let fail = (_: Error) => {}, release = () => {}, reads = 0
    const failedPath = failed === 'permission' ? permissionPath : formPath
    const pendingPath = failed === 'permission' ? formPath : permissionPath
    o.w.pending[SID] = [{ id: 'perm1', sessionID: SID, action: 'edit', resources: ['file'] }]
    o.w.forms[SID] = [{ id: 'form1', sessionID: SID, title: 'Question', fields: [{ type: 'string', key: 'reply' }] }]
    o.w.reads[failedPath] = () => { reads++; return new Promise<void>((_, reject) => { fail = reject }) }
    o.w.reads[pendingPath] = () => new Promise<void>(resolve => { release = resolve })
    await o.open()
    await o.emit('permission.replied', { requestID: 'perm1', sessionID: SID, decision: 'once' })
    await o.emit('form.cancelled', { id: 'form1', sessionID: SID })
    fail(new Error('list unavailable'))
    await settle()
    await o.tick()
    assert.equal(reads, 1)
    release()
    await settle()
    assert.equal(o.to('/api/bridge/permission').length, 0)
    o.w.pending[SID] = []
    o.w.forms[SID] = []
    o.w.reads[failedPath] = async () => { reads++ }
    delete o.w.reads[pendingPath]
    await o.tick()
    assert.equal(reads, 2)
    assert.equal(o.to('/api/bridge/permission').length, 0)
  })
})

test('progress storms coalesce history reads into one running read and one dirty refresh', async t => {
  const o = await world(t)
  await o.open()
  let release = () => {}
  const path = `/api/session/${SID}/message`
  o.w.reads[path] = () => new Promise<void>(resolve => { release = resolve })
  const before = o.w.requests.filter(r => r.path.startsWith(path + '?')).length
  for (let i = 0; i < 50; i++) await o.emit('session.tool.progress', { sessionID: SID, id: 'tool', metadata: { status: String(i) } })
  assert.equal(o.w.requests.filter(r => r.path.startsWith(path + '?')).length, before + 1)
  delete o.w.reads[path]
  release()
  await settle()
  assert.equal(o.w.requests.filter(r => r.path.startsWith(path + '?')).length, before + 2)
})

test('revert fences a pending child history snapshot and removes absent usage and report parts', async t => {
  const o = await world(t, undefined, w => {
    w.infos.sesChild = info('sesChild', { parentID: SID })
    w.messages.sesChild = [user('msgChildUser', 'child'), assistant('msgStale', 'stale report')]
  })
  await o.open()
  let release = () => {}
  const path = '/api/session/sesChild/message'
  o.w.reads[path] = () => new Promise<void>(resolve => { release = resolve })
  await o.emit('session.text.ended', { sessionID: 'sesChild' })
  o.w.messages.sesChild = [user('msgChildUser', 'child')]
  await o.emit('session.revert.committed', { sessionID: 'sesChild' })
  delete o.w.reads[path]
  release()
  await settle()
  await o.tick()
  assert.equal(o.snapshot().costUsd, 0.25)
  assert.equal(o.to('/api/bridge/subagent').filter(r => r.subagent.id === 'sesChild').at(-1).report.report, '')
})

test('managed control invalidation aborts an already submitted form answer and prevents retries', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'slorp-v2-form-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const file = join(dir, 'control.json')
  await writeFile(file, JSON.stringify({ sessionId: SID, opencodeURL: 'http://127.0.0.1:4096' }))
  const o = await world(t, { file, run: 'private-run' })
  await o.tick()
  await o.tick()
  o.w.replies['/api/bridge/permission'] = () => ({ id: 'approval', answerable: true })
  o.w.replies['/api/bridge/permission/wait'] = () => ({ state: 'allow', selections: [['yes']] })
  let release = () => {}
  const path = `/api/session/${SID}/form/form1/reply`
  o.w.reads[path] = () => new Promise<void>(resolve => { release = resolve })
  await o.emit('form.created', { form: { id: 'form1', sessionID: SID, title: 'Question', fields: [{ type: 'string', key: 'reply' }] } })
  const request = o.w.requests.find(r => r.path === path)!
  assert.ok(request)
  await rm(file)
  await o.tick()
  assert.equal(request.signal?.aborted, true)
  release()
  await o.tick()
  assert.equal(o.w.requests.filter(r => r.path === path).length, 1)
})

test('foreign-location events do not admit roots and moving a local root stops its original bridge loop', async t => {
  const o = await world(t)
  o.w.infos.sesOther = info('sesOther', { location: { directory: '/other' } })
  await o.emit('session.created', { sessionID: 'sesOther', projectID: 'project', location: { directory: '/other' } }, { location: undefined })
  await o.emit('session.execution.started', { sessionID: 'sesOther' }, { location: { directory: '/other' } })
  await o.tick()
  assert.equal(o.w.posts.length, 0)
  await o.open()
  o.w.infos[SID]!.location.directory = '/other'
  await o.emit('session.moved', { sessionID: SID, location: { directory: '/other' } }, { location: { directory: '/other' } })
  const before = o.w.posts.length
  await o.tick()
  assert.equal(o.w.posts.length, before)
})

test('V2 background subagent completion is retained as a handed report', async t => {
  const o = await world(t, undefined, w => {
    w.infos.sesChild = info('sesChild', { parentID: SID, outcome: 'succeeded' })
    w.messages.sesChild = [user('msgChildUser', 'inspect'), assistant('msgChildAnswer', 'child final')]
    w.messages[SID]!.push({
      id: 'msgReport', type: 'synthetic', time: { created: 500 }, text: '<background-result kind="subagent" sessionID="sesChild" state="completed" description="Inspect">\nHanded result\n</background-result>',
      metadata: { source: 'subagent', childID: 'sesChild', state: 'completed' },
    })
  })
  await o.open()
  await o.tick()
  const record = o.to('/api/bridge/subagent').find(r => r.subagent.id === 'sesChild')
  assert.equal(record.report.handed, true)
  assert.equal(record.report.report, 'Handed result')
  assert.equal(record.subagent.status, 'completed')
})

test('completed compaction retains billed usage without presenting the discarded context as current', async t => {
  const o = await world(t, undefined, w => {
    w.messages[SID]!.push({ id: 'msgCompact', type: 'compaction', status: 'completed', reason: 'auto', summary: 'Summary',
      time: { created: 600 }, tokens: { ...usage, input: 50 }, cost: 0.1 })
  })
  await o.open()
  await o.tick()
  assert.equal(o.snapshot().contextTokens, 0)
  assert.equal(o.snapshot().used.in, 150)
  assert.equal(o.snapshot().costUsd, 0.35)
  assert.equal(o.snapshot().compacted.auto, true)
  o.w.messages[SID]!.push(assistant('msgAfter', 'After compaction', 800))
  await o.emit('session.step.ended', { sessionID: SID })
  await o.tick()
  assert.equal(o.snapshot().contextTokens, 165)
})

test('everything said in answer to a prompt is passed on as it is said, and begins again with the next prompt', async t => {
  const o = await world(t)
  await o.open()
  await o.tick()
  assert.deepEqual([o.snapshot().said, o.snapshot().saidEarlier], [['answer'], 0])
  await o.say()
  await o.tick()
  assert.deepEqual([o.snapshot().said, o.snapshot().lastReply], [[], ''])
  o.w.messages[SID]!.push(assistant('msgFirst', 'looking into it', Date.now() + 1))
  await o.emit('session.step.ended', { sessionID: SID })
  await o.tick()
  assert.deepEqual([o.snapshot().said, o.snapshot().lastReply], [['looking into it'], 'looking into it'])
  o.w.messages[SID]!.push(assistant('msgDone', 'finished', Date.now() + 2))
  await o.emit('session.execution.succeeded', { sessionID: SID })
  await o.tick()
  assert.deepEqual([o.snapshot().said, o.snapshot().lastReply], [['looking into it', 'finished'], 'finished'])
  await o.say('another', 'msgNext')
  await o.tick()
  assert.deepEqual(o.snapshot().said, [])
})

const HISTORY = `/api/session/${SID}/message`
const texts = (id: string, parts: string[], at: number) => assistant(id, '', at, { content: parts.map(text => ({ type: 'text', text })) })
/** Tells of a text part of a message as OpenCode does: its start, a piece of it, or its end. */
const part = (o: Awaited<ReturnType<typeof world>>, kind: 'started' | 'delta' | 'ended', message: string, ordinal: number, text?: string) =>
  o.emit(`session.text.${kind}`, { sessionID: SID, assistantMessageID: message, ordinal, ...(kind === 'delta' ? { delta: text } : kind === 'ended' ? { text } : {}) })
const writes = (o: Awaited<ReturnType<typeof world>>) => o.to('/api/bridge/say').map(w => [w.sessionId, w.key, w.n, w.text])
/** Every snapshot sent so far, as what it says has been said and the keys it lists as still being said. */
const shots = (o: Awaited<ReturnType<typeof world>>): [string[], string[]][] => o.w.posts.filter(p => p.body?.snapshot).map(p => [p.body.snapshot.said, p.body.snapshot.saying])
/** Whether each snapshot from the one numbered `from` holds text in what was said or lists key as being said, and never both. */
const once = (o: Awaited<ReturnType<typeof world>>, from: number, key: string, text: string) =>
  shots(o).length > from && shots(o).slice(from).every(([said, saying]) => said.some(entry => entry.includes(text)) !== saying.includes(key))

test('a message goes to Slorp as it is written, and its block is listed until the transcript gives its text', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  const began = shots(o).length
  await part(o, 'started', 'msgA', 0)
  o.w.messages[SID]!.push(texts('msgA', [''], Date.now() + 1))
  await part(o, 'delta', 'msgA', 0, 'Hello ')
  assert.deepEqual(writes(o), [])
  await o.tick(100)
  assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'Hello ']])
  await part(o, 'delta', 'msgA', 0, 'wor')
  await part(o, 'delta', 'msgA', 0, 'ld')
  await o.tick(100)
  assert.deepEqual(writes(o).at(-1), [SID, 'msgA:0', 1, 'world'])
  await o.tick()
  assert.deepEqual(shots(o).at(-1), [[], ['msgA:0']])

  let release = () => {}
  o.w.reads[HISTORY] = () => new Promise<void>(resolve => { release = resolve })
  await o.emit('session.tool.progress', { sessionID: SID, id: 'tool' })
  delete o.w.reads[HISTORY]
  o.w.messages[SID]!.splice(-1, 1, texts('msgA', ['Hello world!'], Date.now() + 1))
  await part(o, 'ended', 'msgA', 0, 'Hello world!')
  await o.tick(100)
  assert.deepEqual(writes(o).at(-1), [SID, 'msgA:0', 2, '!'])
  const before = shots(o).length
  release()
  await settle()
  assert.deepEqual(shots(o).slice(before), [[[], ['msgA:0']], [['Hello world!'], []]])
  assert.ok(once(o, began, 'msgA:0', 'Hello world!'))
  await part(o, 'delta', 'msgA', 0, ' late')
  await o.tick()
  assert.equal(writes(o).length, 3)
  assert.deepEqual(shots(o).at(-1), [['Hello world!'], []])
})

test('a message of two text parts is never said twice nor left out, whichever of its end and the transcript comes first', async t => {
  const o = await world(t)
  await o.open()
  await o.say('two parts')
  const at = Date.now() + 1, began = shots(o).length
  await part(o, 'started', 'msgB', 0)
  await part(o, 'delta', 'msgB', 0, ' first ')
  await o.tick(100)
  o.w.messages[SID]!.push(texts('msgB', [' first '], at))
  await part(o, 'ended', 'msgB', 0, ' first ')
  assert.deepEqual(shots(o).at(-1), [['first'], []])
  const next = shots(o).length
  await part(o, 'started', 'msgB', 1)
  o.w.messages[SID]!.splice(-1, 1, texts('msgB', [' first ', ''], at))
  await part(o, 'delta', 'msgB', 1, 'sec')
  await o.tick(100)
  await o.emit('session.tool.progress', { sessionID: SID, id: 'tool' })
  assert.deepEqual(shots(o).at(-1), [['first'], ['msgB:1']])
  o.w.messages[SID]!.splice(-1, 1, texts('msgB', [' first ', 'second'], at))
  await o.emit('session.tool.progress', { sessionID: SID, id: 'tool' })
  assert.deepEqual(shots(o).at(-1), [['first\n\nsecond'], []])
  await part(o, 'delta', 'msgB', 1, 'ond')
  await part(o, 'ended', 'msgB', 1, 'second')
  await part(o, 'started', 'msgB', 1)
  await part(o, 'delta', 'msgB', 1, 'second')
  await o.tick(100)
  await o.tick()
  assert.deepEqual(writes(o), [[SID, 'msgB:0', 0, ' first '], [SID, 'msgB:1', 0, 'sec']])
  assert.deepEqual(shots(o).at(-1), [['first\n\nsecond'], []])
  assert.ok(once(o, began, 'msgB:0', 'first') && once(o, next, 'msgB:1', 'second'))
})

test('what is written after a tool call is a message of its own', async t => {
  const o = await world(t)
  await o.open()
  await o.say('use a tool')
  const began = shots(o).length
  await part(o, 'started', 'msgC', 0)
  await part(o, 'delta', 'msgC', 0, 'Let me look.')
  await o.tick(100)
  o.w.messages[SID]!.push(assistant('msgC', '', Date.now() + 1, { content: [{ type: 'text', text: 'Let me look.' },
    { type: 'tool', id: 'call1', name: 'glob', time: { created: 1, completed: 2 }, state: { status: 'completed', input: {}, content: [] } }] }))
  await part(o, 'ended', 'msgC', 0, 'Let me look.')
  const next = shots(o).length
  await part(o, 'started', 'msgD', 0)
  await part(o, 'delta', 'msgD', 0, 'Found it.')
  await o.tick(100)
  await o.tick()
  assert.deepEqual(shots(o).at(-1), [['Let me look.'], ['msgD:0']])
  o.w.messages[SID]!.push(texts('msgD', ['Found it.'], Date.now() + 2))
  await part(o, 'ended', 'msgD', 0, 'Found it.')
  assert.deepEqual(shots(o).at(-1), [['Let me look.', 'Found it.'], []])
  assert.deepEqual(writes(o), [[SID, 'msgC:0', 0, 'Let me look.'], [SID, 'msgD:0', 0, 'Found it.']])
  assert.ok(once(o, began, 'msgC:0', 'Let me look.') && once(o, next, 'msgD:0', 'Found it.'))
})

test('one write is with Slorp at a time, the next carries all that gathered, and a snapshot keeps its place among them', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  let release = () => {}
  o.w.replies['/api/bridge/say'] = () => new Promise<void>(resolve => { release = resolve })
  await part(o, 'started', 'msgA', 0)
  await part(o, 'delta', 'msgA', 0, 'one ')
  await o.tick(100)
  const sent = o.w.posts.length
  for (const piece of ['two ', 'three ', 'four ']) {
    await part(o, 'delta', 'msgA', 0, piece)
    await o.tick(100)
  }
  await o.emit('session.tool.progress', { sessionID: SID, id: 'tool' })
  assert.equal(o.w.posts.length, sent)
  delete o.w.replies['/api/bridge/say']
  release()
  await settle()
  await o.tick(100)
  assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'one '], [SID, 'msgA:0', 1, 'two three four ']])
  assert.deepEqual(o.w.posts.slice(sent - 1).map(p => p.body.type ?? p.path), ['/api/bridge/say', 'snapshot', '/api/bridge/say'])
})

test('a block Slorp no longer holds is sent whole the next time, and half of a character waits for the rest', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  let refused = false
  o.w.replies['/api/bridge/say'] = body => body.n === 1 && !refused ? (refused = true, new Response(null, { status: 409 })) : undefined
  await part(o, 'started', 'msgA', 0)
  await part(o, 'delta', 'msgA', 0, 'a\ud83d')
  await o.tick(100)
  await part(o, 'delta', 'msgA', 0, '\ude00b')
  await o.tick(100)
  await o.tick(100)
  await part(o, 'delta', 'msgA', 0, 'c')
  await o.tick(100)
  assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'a'], [SID, 'msgA:0', 1, '😀b'], [SID, 'msgA:0', 0, 'a😀b'], [SID, 'msgA:0', 1, 'c']])
})

test('when Slorp does not hold the session or does not answer, every block waits for a poll and is then sent whole', async t => {
  const refusals = { 'not held': () => new Response(null, { status: 409 }), failing: () => new Response(null, { status: 503 }), unreachable: () => { throw new Error('unreachable') } }
  for (const [name, refusal] of Object.entries(refusals)) {
    await t.test(name, async t => {
      const o = await world(t)
      await o.open()
      await o.say('write')
      await part(o, 'started', 'msgA', 0)
      await part(o, 'delta', 'msgA', 0, 'one ')
      await o.tick(100)
      await part(o, 'started', 'msgA', 1)
      await part(o, 'delta', 'msgA', 1, 'other')
      await o.tick(100)
      o.w.replies['/api/bridge/say'] = body => body.n === 0 || name !== 'not held' ? refusal() : new Response(null, { status: 409 })
      for (let i = 0; i < 5; i++) {
        await part(o, 'delta', 'msgA', 0, 'more ')
        await o.tick(100)
      }
      const refused = name === 'not held' ? [[SID, 'msgA:0', 1, 'more '], [SID, 'msgA:0', 0, 'one more more ']] : [[SID, 'msgA:0', 1, 'more ']]
      assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'one '], [SID, 'msgA:1', 0, 'other'], ...refused])
      delete o.w.replies['/api/bridge/say']
      await o.tick(2000 - 100 * 7)
      await o.tick(100)
      assert.deepEqual(writes(o).slice(2 + refused.length), [[SID, 'msgA:0', 0, 'one more more more more more '], [SID, 'msgA:1', 0, 'other']])
      assert.deepEqual(shots(o).at(-1)![1], ['msgA:0', 'msgA:1'])
    })
  }
})

test('no more is sent of a block Slorp finds too long, while the next goes on', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  o.w.replies['/api/bridge/say'] = body => body.key === 'msgA:0' && body.n === 1 ? new Response(null, { status: 413 })
    : body.key === 'msgA:3' ? new Response(null, { status: 400 }) : undefined
  await part(o, 'started', 'msgA', 0)
  await part(o, 'delta', 'msgA', 0, 'long ')
  await o.tick(100)
  await part(o, 'delta', 'msgA', 0, 'longer ')
  await o.tick(100)
  await part(o, 'delta', 'msgA', 0, 'longest ')
  await part(o, 'started', 'msgA', 1)
  await part(o, 'delta', 'msgA', 1, 'next')
  await o.tick(100)
  await part(o, 'ended', 'msgA', 0, 'long longer longest ')
  await o.tick(100)
  assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'long '], [SID, 'msgA:0', 1, 'longer '], [SID, 'msgA:1', 0, 'next']])
  await part(o, 'started', 'msgA', 2)
  await part(o, 'delta', 'msgA', 2, 'x'.repeat((256 << 10) + 1))
  await o.tick(100)
  await part(o, 'delta', 'msgA', 2, 'y')
  await o.tick(100)
  assert.equal(writes(o).length, 3)
  await part(o, 'started', 'msgA', 3)
  await part(o, 'delta', 'msgA', 3, 'faulty')
  await o.tick(100)
  await part(o, 'delta', 'msgA', 3, ' as Slorp sees it')
  await o.tick(100)
  assert.deepEqual(writes(o).slice(3), [[SID, 'msgA:3', 0, 'faulty']])
  await o.tick()
  assert.deepEqual(shots(o).at(-1)![1], ['msgA:1'])
})

test('a Slorp without the route is sent nothing more of what is written', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  o.w.replies['/api/bridge/say'] = () => new Response(null, { status: 404 })
  await part(o, 'started', 'msgA', 0)
  await part(o, 'delta', 'msgA', 0, 'one ')
  await o.tick(100)
  await part(o, 'delta', 'msgA', 0, 'two ')
  await part(o, 'started', 'msgE', 0)
  await part(o, 'delta', 'msgE', 0, 'another message')
  await o.tick(100)
  await o.tick()
  await o.tick(100)
  assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'one ']])
  assert.deepEqual(shots(o).at(-1)![1], [])
})

test('the end of a part gives its text whole, and what Slorp took of another text is replaced', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  let release = () => {}
  o.w.reads[HISTORY] = () => new Promise<void>(resolve => { release = resolve })
  await part(o, 'started', 'msgA', 0)
  await part(o, 'delta', 'msgA', 0, 'Helo')
  await o.tick(100)
  await part(o, 'ended', 'msgA', 0, 'Hello there')
  await o.tick(100)
  await part(o, 'started', 'msgA', 1)
  await part(o, 'delta', 'msgA', 1, 'So')
  await o.tick(100)
  await part(o, 'ended', 'msgA', 1, 'So far')
  await o.tick(100)
  assert.deepEqual(writes(o), [[SID, 'msgA:0', 0, 'Helo'], [SID, 'msgA:0', 0, 'Hello there'], [SID, 'msgA:1', 0, 'So'], [SID, 'msgA:1', 1, ' far']])
  release()
})

test('pieces of a part are taken ahead of everything else and bring no read of the transcript', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  const reads = () => o.w.requests.filter(r => r.path.startsWith(HISTORY + '?')).length
  await o.emit('session.tool.progress', { sessionID: SID, id: 'tool' }, { id: 'evtKept' })
  const before = reads()
  await part(o, 'started', 'msgA', 0)
  for (let i = 0; i < 4200; i++) await part(o, 'delta', 'msgA', 0, 'x')
  await o.emit('session.tool.progress', { sessionID: SID, id: 'tool' }, { id: 'evtKept' })
  assert.equal(reads(), before)
  await o.tick(100)
  assert.equal(writes(o).at(-1)![3].length, 4200)
})

test('a turn that ends, and a prompt that begins another, leave nothing being said', async t => {
  const o = await world(t)
  await o.open()
  await o.say('write')
  await part(o, 'started', 'msgA', 0)
  o.w.messages[SID]!.push(texts('msgA', [''], Date.now() + 1))
  await part(o, 'delta', 'msgA', 0, 'cut sh')
  await o.tick(100)
  await o.tick()
  assert.deepEqual(shots(o).at(-1)![1], ['msgA:0'])
  await o.emit('session.execution.interrupted', { sessionID: SID })
  assert.deepEqual(shots(o).at(-1), [[], []])
  await part(o, 'started', 'msgF', 0)
  await part(o, 'delta', 'msgF', 0, 'held ')
  o.w.reads[HISTORY] = () => Promise.reject(new Error('unreachable'))
  await part(o, 'ended', 'msgF', 0, 'held by a failed read')
  await o.tick(100)
  await o.tick()
  assert.deepEqual(shots(o).at(-1)![1], ['msgF:0'])
  delete o.w.reads[HISTORY]
  await o.say('next', 'msgNext')
  await o.tick()
  assert.deepEqual(shots(o).at(-1), [[], []])
  await part(o, 'started', 'msgG', 0)
  await part(o, 'delta', 'msgG', 0, 'never in the transcript')
  await part(o, 'ended', 'msgG', 0, 'never in the transcript')
  await o.tick()
  assert.deepEqual(shots(o).at(-1), [[], ['msgG:0']])
  await o.say('again', 'msgAgain')
  await o.tick()
  assert.deepEqual(shots(o).at(-1), [[], []])
})

test('nothing is sent of what a subagent writes, nor of a session Slorp is not shown', async t => {
  const o = await world(t, undefined, w => {
    w.infos.sesChild = info('sesChild', { parentID: SID })
    w.messages.sesChild = [user('msgChildUser', 'inspect')]
  })
  await o.open()
  await o.say('delegate')
  await o.emit('session.created', { sessionID: 'sesIdle', projectID: 'project', location: { directory: DIR } })
  for (const [sessionID, extra] of [['sesChild', {}], ['sesIdle', {}], ['sesOther', { location: { directory: '/other' } }]] as const) {
    await o.emit('session.text.started', { sessionID, assistantMessageID: 'msgS', ordinal: 0 }, extra)
    await o.emit('session.text.delta', { sessionID, assistantMessageID: 'msgS', ordinal: 0, delta: 'not for the page' }, extra)
    await o.tick(100)
  }
  await o.tick()
  await o.tick(100)
  assert.deepEqual(writes(o), [])
  assert.ok(shots(o).every(([, saying]) => saying.length === 0))
})

/** The record OpenCode leaves in a transcript where an execution ends. */
const idle = (id: string, outcome: string, at: number, error?: object) => ({ id, type: 'idle', outcome, time: { created: at }, ...(error ? { error } : {}) })
/** A user message a reply of Slorp's was submitted as. */
const sent = (id: string, text: string, reply: string, at: number) => ({ ...user(id, text, at), metadata: { slorpReply: reply } })
const when = (ms: number) => new Date(ms).toISOString()
/** The ends the latest snapshot sent tells of. */
const told = (o: Awaited<ReturnType<typeof world>>) => o.w.posts.filter(p => p.body?.snapshot).at(-1)!.body.snapshot.ends
/** How many times the whole transcript has been read. */
const wholeReads = (o: Awaited<ReturnType<typeof world>>) => o.w.requests.filter(r => r.path.startsWith(HISTORY + '?') && r.path.includes('order=asc')).length

test('how each execution ended is read from the idle record that closes it', async t => {
  const o = await world(t, undefined, w => {
    w.messages[SID] = [
      sent('msgU1', 'answer this', 'reply1', 300), assistant('msgA1', 'answered', 310), idle('msgEnd1', 'succeeded', 320),
      sent('msgU2', 'interrupt this', 'reply2', 400), assistant('msgA2', 'half of', 410, { finish: 'error' }), idle('msgEnd2', 'interrupted', 420),
      sent('msgU3', 'fail this', 'reply3', 500), assistant('msgA3', '', 510, { finish: 'error' }),
      idle('msgEnd3', 'failed', 520, { type: 'provider.invalid-request', message: 'Fixture 400' }),
      sent('msgU4', 'filter this', 'reply4', 600), assistant('msgA4', 'Filtered', 610, { finish: 'content-filter' }),
      idle('msgEnd4', 'failed', 620, { type: 'provider.content-filter', message: 'Provider blocked the response' }),
    ]
  })
  await o.open()
  await o.tick()
  assert.deepEqual(o.snapshot().ends, [
    { turn: 'msgEnd1', replies: ['reply1'], prompt: 'answer this', answer: 'answered', outcome: 'answered', at: when(320) },
    { turn: 'msgEnd2', replies: ['reply2'], prompt: 'interrupt this', answer: 'half of', outcome: 'interrupted', at: when(420) },
    { turn: 'msgEnd3', replies: ['reply3'], prompt: 'fail this', answer: '', outcome: 'failed', at: when(520) },
    { turn: 'msgEnd4', replies: ['reply4'], prompt: 'filter this', answer: 'Filtered', outcome: 'refused', at: when(620) },
  ])
})

test('a turn tells every message of Slorp\'s it took, one no message began tells none, and an empty last message is no answer', async t => {
  const tool = { type: 'tool', id: 'call1', name: 'glob', time: { created: 1, completed: 2 }, state: { status: 'completed', input: {}, content: [] } }
  const o = await world(t, undefined, w => {
    w.messages[SID] = [
      sent('msgU1', 'first', 'reply1', 300), assistant('msgA1', 'to the first', 310),
      sent('msgU2', 'second', 'reply2', 320), assistant('msgA2', 'to the second', 330), idle('msgJoined', 'succeeded', 340),
      { id: 'msgCompact', type: 'compaction', status: 'completed', reason: 'manual', summary: 'Summary', time: { created: 400 } },
      idle('msgCompacted', 'succeeded', 410),
      user('msgTyped', 'typed in the terminal', 500), assistant('msgTool', '', 510, { content: [{ type: 'text', text: 'Before the tool.' }, tool] }),
      assistant('msgAfter', '', 520), idle('msgToolEnd', 'succeeded', 530),
      idle('msgWoken', 'succeeded', 600),
    ]
  })
  await o.open()
  await o.tick()
  assert.deepEqual(o.snapshot().ends, [
    { turn: 'msgJoined', replies: ['reply1', 'reply2'], joined: true, prompt: 'first', answer: 'to the second', outcome: 'answered', at: when(340) },
    { turn: 'msgCompacted', prompt: '', answer: '', outcome: 'answered', at: when(410) },
    { turn: 'msgToolEnd', prompt: 'typed in the terminal', answer: '', outcome: 'answered', at: when(530) },
    { turn: 'msgWoken', prompt: '', answer: '', outcome: 'answered', at: when(600) },
  ])
  assert.equal(o.snapshot().lastReply, 'Before the tool.')
})

test('an end over before the plugin connected is told at its first read, and ends no event announced at the next read', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'slorp-v2-ends-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  const file = join(dir, 'control.json')
  const o = await world(t, { file, run: 'private-run' }, w => {
    w.messages[SID] = [sent('msgFirst', 'the first prompt', 'message1', 300), assistant('msgA1', 'first answer', 310), idle('msgEnd1', 'succeeded', 320)]
  })
  await o.emit('session.execution.succeeded', { sessionID: SID })
  await o.tick()
  assert.equal(o.w.posts.length, 0)
  await writeFile(file, JSON.stringify({ sessionId: SID, opencodeURL: 'http://127.0.0.1:4096' }))
  await o.tick()
  await o.tick()
  assert.deepEqual(o.snapshot().ends, [{ turn: 'msgEnd1', replies: ['message1'], prompt: 'the first prompt', answer: 'first answer', outcome: 'answered', at: when(320) }])

  const reads = wholeReads(o)
  o.w.messages[SID]!.push(sent('msgU2', 'held', 'reply2', 400), assistant('msgA2', 'held answer', 410), idle('msgEnd2', 'succeeded', 420),
    user('msgU3', 'right behind', 421), assistant('msgA3', 'behind answer', 430), idle('msgEnd3', 'succeeded', 431))
  await o.emit('session.execution.succeeded', { sessionID: SID })
  assert.deepEqual(told(o).map((e: any) => [e.turn, e.replies, e.answer]), [
    ['msgEnd1', ['message1'], 'first answer'], ['msgEnd2', ['reply2'], 'held answer'], ['msgEnd3', undefined, 'behind answer']])
  assert.equal(wholeReads(o), reads + 1)
  await o.tick()
  await o.tick()
  assert.equal(wholeReads(o), reads + 1)
  assert.deepEqual(o.snapshot().ends.map((e: any) => e.turn), ['msgEnd1', 'msgEnd2', 'msgEnd3'])

  o.w.messages[SID]!.push(sent('msgU4', 'unheard', 'reply4', 500), assistant('msgA4', 'unheard answer', 510), idle('msgEnd4', 'succeeded', 520),
    sent('msgU5', 'next', 'reply5', 600), assistant('msgA5', 'on its way', 610))
  await o.emit('session.step.ended', { sessionID: SID })
  assert.deepEqual(told(o).map((e: any) => e.turn), ['msgEnd1', 'msgEnd2', 'msgEnd3', 'msgEnd4'])
})

test('a long text is cut as Slorp cuts one, and no more ends are sent than fit', async t => {
  const o = await world(t, undefined, w => {
    w.messages[SID] = [1, 2, 3, 4, 5].flatMap(n => [sent(`msgU${n}`, `prompt ${n}`, `reply${n}`, n * 100), assistant(`msgA${n}`, `answer ${n}`, n * 100 + 10), idle(`msgEnd${n}`, 'succeeded', n * 100 + 20)])
  })
  await o.open()
  await o.tick()
  assert.deepEqual(o.snapshot().ends.map((e: any) => e.turn), ['msgEnd2', 'msgEnd3', 'msgEnd4', 'msgEnd5'])
  const messages = o.w.messages[SID]!
  messages[12] = sent('msgU5', '𝄞'.repeat(8001), 'reply5', 500)
  for (const n of [10, 13]) messages[n] = assistant(messages[n].id, 'x' + '\u0001'.repeat(40000), messages[n].time.created)
  await o.emit('session.execution.succeeded', { sessionID: SID })
  const [end, ...rest] = told(o)
  assert.deepEqual([end.turn, rest.length], ['msgEnd5', 0])
  assert.equal(end.prompt, '𝄞'.repeat(8000))
  assert.equal(end.answer, '…' + '\u0001'.repeat(30000))
})

test('the snapshot gains the ends and nothing else', async t => {
  const snapshots: any[] = []
  for (const closed of [false, true]) await t.test(closed ? 'closed' : 'open', async t => {
    const o = await world(t, undefined, w => { if (closed) w.messages[SID]!.push(idle('msgEnd', 'succeeded', 401)) })
    await o.open()
    await o.tick()
    snapshots.push(o.snapshot())
  })
  const [open, closed] = snapshots
  assert.deepEqual([open.ends, closed.ends], [[], [{ turn: 'msgEnd', prompt: 'hello', answer: 'answer', outcome: 'answered', at: when(401) }]])
  delete open.ends
  delete closed.ends
  assert.deepEqual(closed, open)
})
