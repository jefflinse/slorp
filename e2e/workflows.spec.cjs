const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { join } = require('node:path')
const { test } = require('node:test')
const { pathToFileURL } = require('node:url')
const { chromium } = require('playwright')
const { advertise } = require('./advertised.cjs')

const PAGE = join(__dirname, '..', 'index.html')
const PROFILES = [{ id: 'p1', name: 'Builder', engine: 'claude', model: 'opus', default: true }, { id: 'p2', name: 'Critic', engine: 'opencode', opencodeModel: 'openai/gpt-5' }]
const HANDOFFS = [
  { id: 'h1', name: 'Request review', text: 'Review this:\n{{response}}\n\nEnd with {{phrases.changes_required}} or {{phrases.work_approved}}.' },
  { id: 'h2', name: 'Return findings', text: 'The reviewer found:\n{{response}}' },
  { id: 'h3', name: 'Review this', text: 'Review this part of the work:\n{{response}}' },
  { id: 'h4', name: 'Report back', text: 'A reviewer reports:\n{{response}}' },
]
const PHRASES = [{ id: 'ph1', name: 'changes_required', text: 'CHANGES REQUIRED' }, { id: 'ph2', name: 'work_approved', text: 'WORK APPROVED' }]
const node = (id, label, profile, x, y, gather = false) => ({ id, label, profile, gather, x, y })
const edge = (id, from, to, handoff, more = {}) => ({ id, from, to, handoff, when: '', limit: 1, then: 'ask', ...more })
const LOOP = { id: 'w1', name: 'Implement and Review', about: 'Build, then review until approved', entry: 'n1', opening: '', ceiling: 0,
  nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p2', 580, 200)],
  edges: [edge('e1', 'n1', 'n2', 'h1', { limit: 3 }), edge('e2', 'n2', 'n1', 'h2', { when: 'ph1', limit: 2 })] }

/* The loop and both deep reviews as each is to be saved, by label in place of the ids the page chooses. */
const LOOP_SHAPE = name => ({ name, about: '', entry: 'Implementer', opening: '', ceiling: 0,
  nodes: [{ label: 'Implementer', profile: 'p1', gather: false }, { label: 'Reviewer', profile: 'p2', gather: false }],
  edges: [{ from: 'Implementer', to: 'Reviewer', handoff: 'h1', when: '', limit: 3, then: 'ask' }, { from: 'Reviewer', to: 'Implementer', handoff: 'h2', when: 'ph1', limit: 2, then: 'ask' }] })
const REVIEWERS = ['Correctness', 'Security', 'Tests']

/* A workflow as it can be compared whole: its nodes and edges by label in place of the ids the page chose, and
   without positions. */
const shape = w => {
  const label = id => w.nodes.find(n => n.id === id)?.label ?? `(no node ${id})`
  return { name: w.name, about: w.about, entry: w.entry ? label(w.entry) : '', opening: w.opening, ceiling: w.ceiling,
    nodes: w.nodes.map(({ label, profile, gather }) => ({ label, profile, gather })),
    edges: w.edges.map(e => ({ from: label(e.from), to: label(e.to), handoff: e.handoff, when: e.when, limit: e.limit, then: e.then })) }
}
const overlap = (a, b) => a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height

const ago = mins => new Date(Date.now() - mins * 60000).toISOString()
const session = (id, label, more) => ({ id, agent: 'claude', kind: 'background', label, cwd: '/work/app', branch: 'main', status: 'idle', startedAt: ago(9), activeAt: ago(1),
  lastPrompt: '', lastReply: '', used: {}, canReply: true, timeline: [], effort: '', ...more })
/* A run of the loop, whole, as GET /api/runs/{id} gives it: the implementer at work on the input, the reviewer not
   yet started. */
const RUN = (id, more = {}) => ({ id, graph: structuredClone(LOOP), handoffs: structuredClone(HANDOFFS.slice(0, 2)), phrases: structuredClone(PHRASES), profiles: structuredClone(PROFILES),
  dir: '/work/app', effort: '', input: 'Add a cache', state: 'running', sent: {}, held: [], delivered: 0, ceiling: 50, startedAt: ago(5), holds: 0,
  nodes: { n1: { state: 'working', session: 'ses_a', entered: 1, message: { id: 'm1', text: 'Add a cache', sentAt: ago(5), reachedAt: ago(5) } }, n2: { state: 'fresh', entered: 0 } }, ...more })
/* A run as the snapshot has it: every text blank. */
const brief = r => {
  const b = structuredClone(r)
  b.timelineCount = b.timeline?.length || 0
  delete b.timeline
  b.input = ''
  for (const x of b.reached || []) x.text = ''
  for (const n of Object.values(b.nodes)) {
    if (n.message) n.message.text = ''
    for (const w of n.waiting || []) w.text = ''
    if (n.turn) Object.assign(n.turn, { response: '', prompt: '' })
  }
  for (const h of b.held) { h.text = ''; if (h.turn) Object.assign(h.turn, { response: '', prompt: '' }) }
  return b
}

/* A service that keeps workflows as Slorp's does, an end with an empty profile and no gathering, refuses one for
   what Slorp refuses one for, and records every request made of them. A test can set the check's problems for a workflow, have the next save refused with a
   reason or held until it is let go, hold each read of the sessions with what it had when it was asked for until
   it is let go, and publish a snapshot. Given runs, it keeps them whole and lists them briefly in the snapshot,
   starts one as asked, an ordinary one at /api/runs, which refuses a body that names from, and one with a node bound to a session at /api/runs/from, which answers 405 where runsFrom is not advertised and 409 where the node is gone, an end, or of another label, answers what one holds, stops one, and records each of those requests, and each reply sent to a session; o.next refuses the
   next of them with a status and a body. o.holdWhole holds the next read of a run whole until it is let go, and
   o.failRead fails it with a reason; each such read is recorded. It advertises what it takes of permissions and of a
   run begun from a session, each unless `off` names it ('claude', 'codex' or 'runsFrom'), and one that does not
   begins a run as an ordinary one whatever `from` it is sent. The page fails the test on any page or console
   error. */
async function world(t, { workflows = [], problems = {}, bare = false, demo = false, runs = null, sessions = [], items = [], workspaces = [], efforts = [], plugins = {}, profiles = PROFILES, off = [] } = {}) {
  const data = { sessions: structuredClone(sessions), items: structuredClone(items), efforts: structuredClone(efforts), journal: [], summarizer: { model: 'lab/fixture-model' }, capabilities: { codex: {} }, actions: [], settings: {}, plugins: structuredClone(plugins),
    knowledge: { questions: [], context: [], routing: [], roles: [], workspaces: structuredClone(workspaces), profiles: structuredClone(profiles), handoffs: structuredClone(HANDOFFS), phrases: structuredClone(PHRASES), workflows: structuredClone(workflows) },
    problems: structuredClone(problems) }
  advertise(data, off)
  data.reviewBudgets = true
  if (bare) { delete data.knowledge.workflows; delete data.problems }
  const o = { data, asked: [], seq: workflows.length, refuse: '', hold: false, release: null, holdReads: false, heldReads: [], events: [], errors: [], allowed: [],
    runs: runs && structuredClone(runs), runAsked: [], replied: [], next: null, runSeq: 0, holdWhole: false, releaseWhole: null, runReads: [] }
  const runOf = id => o.runs?.find(r => r.id === id)
  const kept = () => data.knowledge.workflows
  const read = async req => { let body = ''; for await (const chunk of req) body += chunk; return body ? JSON.parse(body) : null }
  /* Why the service would not keep w in place of the workflow with that id, or as a new one without. */
  const refusal = (w, id) => {
    const ints = w && [w.ceiling, ...(w.nodes || []).flatMap(n => [n.x, n.y]), ...(w.edges || []).map(e => e.limit)]
    if (!w || !Array.isArray(w.nodes) || !Array.isArray(w.edges) || !ints.every(Number.isInteger)) return 'bad request body'
    const name = String(w.name || '').trim(), nodes = new Set(w.nodes.map(n => n.id))
    if (!name) return 'a workflow needs a name'
    if (kept().some(x => x.id !== id && x.name.toLowerCase() === name.toLowerCase())) return 'a workflow already has that name'
    if (w.ceiling < 0 || w.ceiling > 500) return "a workflow's ceiling is from 0 to 500"
    if (w.nodes.some(n => !n.id) || nodes.size !== w.nodes.length) return 'a workflow has two nodes with the same id'
    if (w.edges.some(e => !e.id) || new Set(w.edges.map(e => e.id)).size !== w.edges.length) return 'a workflow has two edges with the same id'
    if (w.edges.some(e => !nodes.has(e.from) || !nodes.has(e.to))) return "a workflow's edge starts or ends at a node the workflow does not have"
    if (w.edges.some(e => e.limit < 0 || e.limit > 20)) return "a workflow's edge goes on its own from 0 to 20 times"
    if (w.edges.some(e => e.then !== 'ask' && e.then !== 'stop')) return "a workflow's edge asks or stops after its limit"
    if (w.nodes.some(n => n.end !== undefined && n.end !== 'success' && n.end !== 'failure')) return "a workflow's end is a success or a failure"
    if (w.edges.some(e => w.nodes.find(n => n.id === e.from)?.end)) return "a workflow's edge starts at an end"
    return ''
  }
  const keep = (w, id) => ({ ...w, id, name: w.name.trim(), about: (w.about || '').trim(), nodes: w.nodes.map(n => ({ ...n, label: n.label.trim(), ...(n.end ? { profile: '', gather: false } : {}) })) })
  const server = createServer(async (req, res) => {
    const json = (code, v) => { res.writeHead(code, { 'content-type': 'application/json' }); res.end(JSON.stringify(v)) }
    const refuse = why => { res.writeHead(400, { 'content-type': 'text/plain' }); res.end(why) }
    const one = /^\/api\/workflows\/([^/]+)$/.exec(req.url)
    const ofRun = /^\/api\/runs\/([^/]+)(?:\/(held|nodes|stop)(?:\/([^/]+))?(?:\/latest)?)?$/.exec(req.url)
    if (o.runs && (req.url === '/api/runs' || req.url === '/api/runs/from' || ofRun) && req.method === 'POST') {
      const body = await read(req)
      o.runAsked.push({ url: req.url, body })
      if (o.next) { const { status, body: said } = o.next; o.next = null; res.writeHead(status, { 'content-type': typeof said === 'string' ? 'text/plain' : 'application/json' }); res.end(typeof said === 'string' ? said : JSON.stringify(said)); return }
      if (req.url === '/api/runs' || req.url === '/api/runs/from') {
        const bound = req.url === '/api/runs/from', w = kept().find(x => x.id === body.workflow), id = `r${++o.runSeq}`
        if (bound) o.allowed.push(m => /status of (405|409)/.test(m.text()))
        if (bound && !data.runsFrom) { res.writeHead(405, { 'content-type': 'text/plain' }); res.end('Method Not Allowed'); return }
        if (!bound && body.from) { refuse('a run from a session is begun at /api/runs/from'); return }
        const at = bound && w?.nodes.find(x => x.id === body.from?.node)
        if (bound && (!at || at.end || (at.label || '') !== body.from.label)) { res.writeHead(409, { 'content-type': 'text/plain' }); res.end('That node has changed since it was chosen.'); return }
        const nodes = bound ? { [body.from.node]: { state: 'resting', session: body.from.session, entered: 1, bound: true } } : { [w.entry]: { state: 'starting', entered: 0 } }
        o.runs.unshift(RUN(id, { graph: structuredClone(w), dir: body.dir, effort: body.effort, input: body.input, startedAt: ago(0), nodes }))
        json(202, { id }); return
      }
      const r = runOf(ofRun[1])
      if (ofRun[2] === 'held' && !['send', 'drop', 'phrase', 'route'].includes(body?.do)) { refuse(`no such answer: ${body?.do}`); return }
      if (body?.do === 'route' && !body.edge === !body.end) { refuse('a route is to an edge or an end'); return }
      if (ofRun[2] === 'held') r.held = r.held.filter(h => h.id !== ofRun[3])
      if (ofRun[2] === 'stop') Object.assign(r, { state: 'stopped', endedAt: ago(0), held: [] })
      res.writeHead(204); res.end()
    } else if (req.url.includes('/timeline?after=') && req.method === 'GET') {
      const url = new URL(req.url, 'http://localhost')
      const run = runOf(url.pathname.split('/')[3])
      json(200, run.timeline.slice(Number(url.searchParams.get('after'))))
    } else if (o.runs && ofRun && req.method === 'GET') {
      o.runReads.push(ofRun[1])
      if (o.failRead) { const why = o.failRead; o.failRead = ''; res.writeHead(500, { 'content-type': 'text/plain' }); res.end(why); return }
      if (o.holdWhole) { o.holdWhole = false; await new Promise(resolve => { o.releaseWhole = resolve }) }
      json(200, runOf(ofRun[1]))
    } else if (/^\/api\/sessions\/[^/]+\/reply$/.test(req.url) && req.method === 'POST') {
      o.replied.push({ to: req.url.split('/')[3], ...await read(req) }); json(202, {})
    } else if (req.url === '/api/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream' }); res.write(': connected\n\n'); o.events.push(res)
    } else if (req.url === '/api/sessions' && req.method === 'GET') {
      const body = JSON.stringify(o.runs ? { ...data, runs: o.runs.map(brief) } : data)
      if (o.holdReads) await new Promise(resolve => { o.heldReads.push(resolve) })
      res.writeHead(200, { 'content-type': 'application/json' }); res.end(body)
    } else if (req.url === '/api/profiles' && req.method === 'POST') {
      const p = await read(req), profiles = data.knowledge.profiles
      if (profiles.some(x => x.name === p.name)) { refuse('a profile already has that name'); return }
      const id = 'profile-' + (profiles.length + 1)
      profiles.push({ ...p, id })
      json(200, { id })
    } else if (req.url === '/api/workflows' && req.method === 'POST') {
      const w = await read(req), why = refusal(w, '')
      o.asked.push({ method: 'POST', url: req.url, body: w })
      if (why) { refuse(why); return }
      const id = `w${++o.seq}`
      kept().push(keep(w, id)); data.problems[id] ||= []
      json(200, { id, problems: data.problems[id] })
    } else if (one && req.method === 'POST') {
      const w = await read(req)
      o.asked.push({ method: 'POST', url: req.url, body: w })
      if (o.hold) { o.hold = false; await new Promise(resolve => { o.release = resolve }) }
      const why = o.refuse || refusal(w, one[1]), at = kept().findIndex(x => x.id === one[1])
      o.refuse = ''
      if (why || at < 0) { refuse(why || 'no such workflow'); return }
      kept()[at] = keep(w, one[1])
      json(200, { problems: data.problems[one[1]] || [] })
    } else if (one && req.method === 'DELETE') {
      o.asked.push({ method: 'DELETE', url: req.url, body: null })
      data.knowledge.workflows = kept().filter(x => x.id !== one[1]); res.writeHead(204); res.end()
    } else {
      res.setHeader('content-type', 'text/html'); res.end(readFileSync(PAGE))
    }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const browser = await chromium.launch({ headless: true })
  t.after(async () => {
    try { assert.deepEqual(o.errors, []) } finally { await browser.close(); server.closeAllConnections(); server.close() }
  })
  const page = await browser.newPage({ viewport: { width: 1500, height: 900 } })
  page.setDefaultTimeout(5000)
  page.on('pageerror', error => o.errors.push(error.message))
  page.on('console', m => { if (m.type() === 'error' && !o.allowed.some(ok => ok(m))) o.errors.push(`${m.text()} (${m.location().url})`) })
  await page.goto(demo ? `${pathToFileURL(PAGE).href}#workflows` : `http://127.0.0.1:${server.address().port}/#workflows`)
  if (!demo) await page.waitForFunction(() => typeof live !== 'undefined' && live !== null)
  const panel = page.locator('.wpanel')
  return Object.assign(o, {
    page, panel, toast: page.locator('#toast'),
    card: label => page.locator('#wfcanvas .wnode').filter({ has: page.locator('b', { hasText: new RegExp(`^${label}$`) }) }),
    chip: text => page.locator('#wfcanvas .wchip').filter({ hasText: text }),
    /* What the page last sent for a workflow, and what the service keeps. */
    sent: () => o.asked.filter(a => a.method === 'POST').at(-1).body,
    saved: id => kept().find(w => w.id === id),
    /* Sends the page a change and waits for it to have read and drawn the service again. */
    run: id => runOf(id),
    /* The canvas's card of a node and its status line, a run in the left list, and the run's panel. */
    status: label => o.card(label).locator('.wr'),
    listed: () => page.locator('.kbnav .wrun:not(.wmore)'),
    /* Refuses the next request of a run's with a status and a body, and lets the console say so. */
    refuseNext: (status, body) => { o.next = { status, body }; o.allowed.push(m => m.text().includes(`status of ${status}`)) },
    publish: async () => {
      const before = await page.evaluate(() => staleReads)
      for (const res of o.events) res.write('data: changed\n\n')
      await page.waitForFunction(n => staleReads > n, before)
    },
    /* Waits for every change made on the page to have been saved and read back. */
    settled: () => page.waitForFunction(() => !Object.keys(wfLocal).length),
    /* Presses at one point, moves to another in steps and lets go there. */
    drag: async (from, to, steps = 12) => {
      await page.mouse.move(from.x, from.y); await page.mouse.down()
      await page.mouse.move(to.x, to.y, { steps }); await page.mouse.up()
    },
  })
}
const centre = async locator => { const b = await locator.boundingBox(); return { x: b.x + b.width / 2, y: b.y + b.height / 2 } }
const until = async ok => { while (!ok()) await new Promise(resolve => setTimeout(resolve, 10)) }

/* Pointer helpers: a node added and named and given a profile, and an edge drawn from one card's handle to another card. */
async function addNodeByPointer(o, label, profile) {
  await o.panel.getByRole('button', { name: 'Add Node' }).click()
  const box = o.panel.getByLabel('Label', { exact: true })
  await box.fill(label)
  await box.press('Enter')
  await o.panel.getByLabel(/^Profile/).selectOption(profile)
  await o.panel.getByRole('button', { name: /^‹ / }).click()
}
async function linkByPointer(o, from, to) {
  await o.drag(await centre(o.card(from).locator('.whandle')), await centre(o.card(to)))
  await o.panel.getByRole('heading', { name: `${from} to ${to === from ? 'itself' : to}` }).waitFor()
}
async function newWorkflow(o, name, press) {
  if (press) await press(o.page.getByRole('button', { name: 'New Workflow' }))
  else await o.page.getByRole('button', { name: 'New Workflow' }).click()
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-name') && document.activeElement.selectionEnd > 0)
  await o.page.keyboard.type(name)
  await o.page.keyboard.press('Enter')
}

/* Keyboard helpers: each reaches what it works on by focus alone, and works it with typing, Enter, Space and the
   options of a list. */
const press = key => async locator => { await locator.focus(); await locator.page().keyboard.press(key) }
async function addNodeByKeys(o, label, profile) {
  await press('Enter')(o.panel.getByRole('button', { name: 'Add Node' }))
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-label'))
  await o.page.keyboard.type(label)
  await o.page.keyboard.press('Enter')
  await o.panel.getByLabel(/^Profile/).selectOption(profile)
  await o.page.keyboard.press('Escape')
  await o.panel.getByRole('button', { name: 'Add Node' }).waitFor()
}
async function linkByKeys(o, from, to, { handoff, when, limit, then }) {
  await press('Enter')(o.card(from))
  await o.panel.getByLabel('Add Handoff To').selectOption({ label: to === from ? `${to} (itself)` : to })
  await o.panel.getByRole('heading', { name: `${from} to ${to === from ? 'itself' : to}` }).waitFor()
  await o.page.waitForFunction(() => document.activeElement?.matches('.wpanel select[data-key="handoff"]'))
  await o.panel.getByLabel(/^Handoff/).selectOption(handoff)
  if (when) await o.panel.getByLabel(/^When/).selectOption(when)
  if (limit !== undefined) {
    await o.panel.getByLabel(/^Goes on Its Own/).focus()
    await o.page.keyboard.press('ControlOrMeta+A')
    await o.page.keyboard.type(String(limit))
    await o.page.keyboard.press('Enter')
  }
  if (then) await press('Space')(o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: then }))
  await o.page.keyboard.press('Escape')
}
/* Sets an edge, already selected, as the pointer would. */
async function setEdgeByPointer(o, { handoff, when, limit, then }) {
  await o.panel.getByLabel(/^Handoff/).selectOption(handoff)
  if (when) await o.panel.getByLabel(/^When/).selectOption(when)
  if (limit !== undefined) { await o.panel.getByLabel(/^Goes on Its Own/).fill(String(limit)); await o.panel.getByLabel(/^Goes on Its Own/).press('Enter') }
  if (then) await o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: then }).click()
}

test('the implement and review loop is built from nothing with the pointer', async t => {
  const o = await world(t)
  await o.page.getByText('A workflow is sessions joined by handoffs.').waitFor()
  await newWorkflow(o, 'Implement and Review')
  await addNodeByPointer(o, 'Implementer', 'p1')
  await addNodeByPointer(o, 'Reviewer', 'p2')

  await linkByPointer(o, 'Implementer', 'Reviewer')
  await setEdgeByPointer(o, { handoff: 'h1', limit: 3, then: 'Stop' })
  await o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: 'Ask Me' }).click()
  await linkByPointer(o, 'Reviewer', 'Implementer')
  await setEdgeByPointer(o, { handoff: 'h2', when: 'ph1', limit: 2 })
  /* Empty canvas clears the selection. */
  await o.page.locator('#wfcanvas svg').click({ position: { x: 600, y: 700 } })
  await o.panel.getByRole('button', { name: 'Add Node' }).waitFor()
  await o.settled()

  assert.deepEqual(shape(o.saved('w1')), LOOP_SHAPE('Implement and Review'))
  assert.deepEqual(shape(o.sent()), LOOP_SHAPE('Implement and Review'))
  assert.deepEqual(Object.keys(o.sent().nodes[0]).sort(), ['gather', 'id', 'label', 'profile', 'x', 'y'])
  assert.deepEqual(Object.keys(o.sent().edges[0]).sort(), ['from', 'handoff', 'id', 'limit', 'then', 'to', 'when'])
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip').allTextContents(), ['Request review · 3× then ask', 'Return findings · changes_required · 2× then ask'])
  assert.equal(await o.card('Implementer').locator('.tag').textContent(), 'Entry')
  assert.equal(await o.card('Implementer').locator('.wm').textContent(), 'Claude Code · Opus')
  assert.equal(await o.card('Reviewer').locator('.wm').textContent(), 'OpenCode · openai/gpt-5')
  assert.match(await o.page.locator('.kbnav button.on').textContent(), /^Implement and Review2$/)
})

test('the deep review with a separate aggregator is built from nothing with the pointer', async t => {
  const o = await world(t)
  await newWorkflow(o, 'Deep Review')
  for (const label of ['Splitter', ...REVIEWERS, 'Aggregator']) await addNodeByPointer(o, label, label === 'Security' ? 'p2' : 'p1')
  for (const r of REVIEWERS) {
    await linkByPointer(o, 'Splitter', r)
    await setEdgeByPointer(o, { handoff: 'h3' })
    await linkByPointer(o, r, 'Aggregator')
    await setEdgeByPointer(o, { handoff: 'h4' })
  }
  await o.card('Aggregator').click()
  await o.panel.getByRole('group', { name: 'Gathers' }).getByRole('button', { name: 'On' }).click()
  await o.settled()

  assert.deepEqual(shape(o.saved('w1')), { name: 'Deep Review', about: '', entry: 'Splitter', opening: '', ceiling: 0,
    nodes: [{ label: 'Splitter', profile: 'p1', gather: false }, ...REVIEWERS.map(label => ({ label, profile: label === 'Security' ? 'p2' : 'p1', gather: false })), { label: 'Aggregator', profile: 'p1', gather: true }],
    edges: REVIEWERS.flatMap(r => [{ from: 'Splitter', to: r, handoff: 'h3', when: '', limit: 1, then: 'ask' }, { from: r, to: 'Aggregator', handoff: 'h4', when: '', limit: 1, then: 'ask' }]) })
  assert.deepEqual(shape(o.sent()), shape(o.saved('w1')))
  assert.equal(await o.card('Aggregator').locator('.tag').textContent(), 'Gathers')
  assert.equal(await o.page.locator('#wfcanvas .wchip').count(), 6)
  const chips = await o.page.locator('#wfcanvas .wchip').evaluateAll(all => all.map(c => c.getBoundingClientRect().toJSON()))
  chips.forEach((a, i) => chips.slice(i + 1).forEach(b => assert.ok(!overlap(a, b), 'no two chips meet')))
})

test('the implement and review loop is built from nothing with the keyboard alone', async t => {
  const o = await world(t)
  await newWorkflow(o, 'Implement and Review', press('Enter'))
  await addNodeByKeys(o, 'Implementer', 'p1')
  await addNodeByKeys(o, 'Reviewer', 'p2')
  await linkByKeys(o, 'Implementer', 'Reviewer', { handoff: 'h1', limit: 3, then: 'Stop' })
  await linkByKeys(o, 'Reviewer', 'Implementer', { handoff: 'h2', when: 'ph1', limit: 2 })
  await press('Enter')(o.chip('Request review'))
  await press('Space')(o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: 'Ask Me' }))
  await o.settled()
  assert.deepEqual(shape(o.saved('w1')), LOOP_SHAPE('Implement and Review'))
  assert.deepEqual(shape(o.sent()), LOOP_SHAPE('Implement and Review'))
})

test('the deep review with a re-entrant coordinator is built from nothing with the keyboard alone', async t => {
  const o = await world(t)
  await newWorkflow(o, 'Coordinated Review', press('Enter'))
  await press('Enter')(o.panel.getByRole('button', { name: 'Add Node' }))
  await o.page.keyboard.type('Coordinator')
  await o.page.keyboard.press('Enter')
  await press('Space')(o.panel.getByRole('group', { name: 'Gathers' }).getByRole('button', { name: 'On' }))
  await o.page.keyboard.press('Escape')
  for (const r of REVIEWERS) await addNodeByKeys(o, r, 'p2')
  for (const r of REVIEWERS) {
    await linkByKeys(o, 'Coordinator', r, { handoff: 'h3', then: 'Stop' })
    await linkByKeys(o, r, 'Coordinator', { handoff: 'h4' })
  }
  await o.settled()
  const want = { name: 'Coordinated Review', about: '', entry: 'Coordinator', opening: '', ceiling: 0,
    nodes: [{ label: 'Coordinator', profile: 'p1', gather: true }, ...REVIEWERS.map(label => ({ label, profile: 'p2', gather: false }))],
    edges: REVIEWERS.flatMap(r => [{ from: 'Coordinator', to: r, handoff: 'h3', when: '', limit: 1, then: 'stop' }, { from: r, to: 'Coordinator', handoff: 'h4', when: '', limit: 1, then: 'ask' }]) }
  assert.deepEqual(shape(o.saved('w1')), want)
  assert.deepEqual(shape(o.sent()), want)
  assert.deepEqual(await o.card('Coordinator').locator('.tag').allTextContents(), ['Entry', 'Gathers'])
})

test('a node dragged while the service publishes stays under the pointer, and is saved where it was dropped', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const card = o.card('Implementer'), start = await card.boundingBox()
  const grip = { x: start.x + 40, y: start.y + 30 }
  await o.page.mouse.move(grip.x, grip.y)
  await o.page.mouse.down()
  await o.page.mouse.move(grip.x + 60, grip.y + 140, { steps: 8 })
  /* The service renames the node: the page reads it and draws it again, and the card is still where it is held. */
  o.saved('w1').nodes[0].label = 'Builder'
  await o.publish()
  const held = o.card('Builder')
  await held.waitFor()
  const mid = await held.boundingBox()
  assert.deepEqual([mid.x - start.x, mid.y - start.y], [60, 140])
  await o.page.mouse.move(grip.x + 130, grip.y + 210, { steps: 8 })
  const end = await held.boundingBox()
  assert.deepEqual([end.x - start.x, end.y - start.y], [130, 210])
  await o.page.mouse.up()
  await o.settled()
  const sent = o.sent().nodes.find(n => n.id === 'n1')
  assert.deepEqual([sent.x, sent.y, sent.label], [80 + 130, 200 + 210, 'Builder'])
  assert.deepEqual((await held.boundingBox()), end)
  assert.equal(await o.panel.getByLabel('Name', { exact: true }).count(), 1, 'a drag does not select the node')
})

test('a snapshot with the old workflow, read between a change and its save\'s answer, does not draw the old state again', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.chip('Request review').click()
  o.hold = true
  const limit = o.panel.getByLabel(/^Goes on Its Own/)
  await limit.fill('5')
  await limit.press('Enter')
  await o.chip('Request review · 5× then ask').waitFor()
  while (!o.release) await new Promise(resolve => setTimeout(resolve, 10))
  await o.publish()
  assert.equal(await o.chip('Request review').textContent(), 'Request review · 5× then ask')
  assert.equal(await limit.inputValue(), '5')

  /* Changes made while that save is under way go after it, in one save of the latest whole. */
  await o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: 'Stop' }).click()
  await o.panel.getByLabel(/^When/).selectOption('ph2')
  await o.publish()
  assert.equal(await o.chip('Request review').textContent(), 'Request review · work_approved · 5× then stop')
  assert.equal(o.asked.length, 1)

  /* A box being typed in keeps the user, the caret and what is typed while the page is drawn again. */
  await o.page.getByRole('button', { name: /^‹ / }).click()
  const about = o.panel.getByLabel(/^What It Is For/)
  await about.click()
  await o.page.keyboard.press('End')
  await o.page.keyboard.type(' and merged')
  await o.page.keyboard.press('ArrowLeft')
  await o.page.keyboard.press('ArrowLeft')
  await o.publish()
  assert.deepEqual(await about.evaluate(el => [el === document.activeElement, el.value, el.selectionStart]),
    [true, 'Build, then review until approved and merged', 'Build, then review until approved and merg'.length])

  o.release()
  await o.page.waitForFunction(() => Object.values(wfLocal).every(s => !s.busy))
  await about.press('Enter')
  await o.settled()
  assert.deepEqual(o.asked.map(a => [a.method, a.url]), [['POST', '/api/workflows/w1'], ['POST', '/api/workflows/w1'], ['POST', '/api/workflows/w1']])
  assert.deepEqual(o.asked.map(a => [a.body.edges[0].limit, a.body.edges[0].then, a.body.edges[0].when, a.body.about]), [
    [5, 'ask', '', 'Build, then review until approved'],
    [5, 'stop', 'ph2', 'Build, then review until approved'],
    [5, 'stop', 'ph2', 'Build, then review until approved and merged'],
  ])
  assert.equal(o.saved('w1').about, 'Build, then review until approved and merged')
})

test('a read of the service begun before a save was answered, and taken in after it, does not draw the old workflow again', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.chip('Request review').click()
  o.hold = true
  const limit = o.panel.getByLabel(/^Goes on Its Own/)
  await limit.fill('5')
  await limit.press('Enter')
  await until(() => o.release)
  /* A read begins while the save is under way, and holds the workflow as it was. */
  o.holdReads = true
  for (const res of o.events) res.write('data: changed\n\n')
  await until(() => o.heldReads.length === 1)
  /* The save is answered, and the read the page asks for then is held behind the first. */
  o.release()
  await until(() => o.heldReads.length === 2)
  const take = async () => {
    const before = await o.page.evaluate(() => staleReads)
    o.heldReads.shift()()
    await o.page.waitForFunction(n => staleReads > n, before)
  }
  await take()
  assert.equal(await o.chip('Request review').textContent(), 'Request review · 5× then ask')
  await take()
  o.holdReads = false
  await o.settled()
  assert.equal(await o.chip('Request review').textContent(), 'Request review · 5× then ask')
  assert.equal(o.saved('w1').edges[0].limit, 5)
})

test('a card dragged past the edges of the canvas is kept inside it, and saved where it is kept', async t => {
  const o = await world(t, { workflows: [{ ...LOOP, nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p2', 3700, 2300)] }] })
  const canvas = o.page.locator('#wfcanvas')
  const dragBy = async (label, dx, dy) => {
    const b = await o.card(label).boundingBox(), from = { x: b.x + 40, y: b.y + 30 }
    await o.drag(from, { x: from.x + dx, y: from.y + dy })
    await o.settled()
    const c = await canvas.boundingBox(), at = await o.card(label).boundingBox(), sent = o.sent().nodes.find(n => n.label === label)
    return { drawn: [at.x - c.x, at.y - c.y], sent: [sent.x, sent.y] }
  }
  assert.deepEqual(await dragBy('Implementer', -200, -260), { drawn: [0, 0], sent: [0, 0] })
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = el.scrollWidth; el.scrollTop = el.scrollHeight })
  assert.deepEqual(await dragBy('Reviewer', 400, 100), { drawn: [4000 - 196, 2400 - 72], sent: [4000 - 196, 2400 - 72] })
})

test('a change that changes nothing sends nothing', async t => {
  const o = await world(t, { workflows: [LOOP] })
  /* A card moved away and back, and one pressed and let go in place. */
  const card = o.card('Implementer'), b = await card.boundingBox(), grip = { x: b.x + 40, y: b.y + 30 }
  await o.page.mouse.move(grip.x, grip.y)
  await o.page.mouse.down()
  await o.page.mouse.move(grip.x + 120, grip.y + 80, { steps: 6 })
  await o.page.mouse.move(grip.x, grip.y, { steps: 6 })
  await o.page.mouse.up()
  await card.click()
  /* Fields committed with what they had, once the service's trimming and rounding are done, and toggles and a
     list set to what they are. */
  const label = o.panel.getByLabel('Label', { exact: true })
  await label.fill('Implementer  ')
  await label.press('Enter')
  await o.panel.getByLabel(/^Profile/).selectOption('p1')
  await o.panel.getByRole('group', { name: 'Entry' }).getByRole('button', { name: 'On' }).click()
  await o.panel.getByRole('group', { name: 'Gathers' }).getByRole('button', { name: 'Off' }).click()
  await o.chip('Request review').click()
  await o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: 'Ask Me' }).click()
  const limit = o.panel.getByLabel(/^Goes on Its Own/)
  await limit.fill('03')
  await limit.press('Enter')
  /* One change that does change something goes after any save those would have made, so by its end all are in. */
  await o.panel.getByRole('group', { name: 'Then' }).getByRole('button', { name: 'Stop' }).click()
  await o.settled()
  assert.deepEqual(o.asked.map(a => [a.method, a.url, a.body.edges[0].then]), [['POST', '/api/workflows/w1', 'stop']])
  assert.deepEqual(shape(o.sent()), { ...shape(LOOP), edges: [{ ...shape(LOOP).edges[0], then: 'stop' }, shape(LOOP).edges[1]] })
})

test('edges between the same nodes, either way, and loops on one node are drawn apart, their chips never meeting', async t => {
  const o = await world(t, { workflows: [{ id: 'w1', name: 'Tangle', about: '', entry: 'a', opening: '', ceiling: 0,
    nodes: [node('a', 'Left', 'p1', 260, 220), node('b', 'Right', 'p1', 760, 220), node('c', 'Below', 'p2', 260, 560)],
    edges: [edge('ab', 'a', 'b', 'h1', { limit: 3 }), edge('ba', 'b', 'a', 'h2', { when: 'ph1', limit: 2 }),
      edge('ac1', 'a', 'c', 'h3'), edge('ac2', 'a', 'c', 'h4', { when: 'ph2', then: 'stop' }),
      edge('bb1', 'b', 'b', 'h1'), edge('bb2', 'b', 'b', 'h2', { limit: 4 })] }] })
  const drawn = await o.page.evaluate(() => Object.fromEntries([...document.querySelectorAll('#wfcanvas .wedge')].map(p => {
    const id = p.id.slice(4), length = p.getTotalLength(), end = p.getPointAtLength(length), mid = p.getPointAtLength(length / 2)
    return [id, { end: { x: end.x, y: end.y }, mid: { x: mid.x, y: mid.y }, chip: document.getElementById(`wfc-${id}`).getBoundingClientRect().toJSON() }]
  })))
  for (const [a, b] of [['ab', 'ba'], ['ac1', 'ac2'], ['bb1', 'bb2']]) {
    assert.ok(Math.hypot(drawn[a].mid.x - drawn[b].mid.x, drawn[a].mid.y - drawn[b].mid.y) >= 20, `${a} and ${b} are drawn apart`)
    assert.ok(!overlap(drawn[a].chip, drawn[b].chip), `the chips of ${a} and ${b} do not meet`)
  }
  const ids = Object.keys(drawn)
  ids.forEach((a, i) => ids.slice(i + 1).forEach(b => assert.ok(!overlap(drawn[a].chip, drawn[b].chip), `the chips of ${a} and ${b} do not meet`)))
  /* Each arrow ends just outside the card it points at, never under it. */
  const cards = { a: { x: 260, y: 220 }, b: { x: 760, y: 220 }, c: { x: 260, y: 560 } }, to = { ab: 'b', ba: 'a', ac1: 'c', ac2: 'c', bb1: 'b', bb2: 'b' }
  for (const [id, { end }] of Object.entries(drawn)) {
    const c = cards[to[id]], dx = Math.max(c.x - end.x, 0, end.x - (c.x + 196)), dy = Math.max(c.y - end.y, 0, end.y - (c.y + 72))
    assert.ok(Math.hypot(dx, dy) > 0.5 && Math.hypot(dx, dy) < 6, `${id} ends at the border of its card (${dx}, ${dy})`)
  }
  assert.ok(drawn.bb1.chip.y > drawn.bb2.chip.y + drawn.bb2.chip.height, 'the second loop stands above the first')
})

test('the check\'s problems show in the panel and on the canvas, lead to what they are about, and follow the service', async t => {
  const o = await world(t, { workflows: [LOOP], problems: { w1: [
    { level: 'error', node: 'n2', text: 'The profile of the node "Reviewer" is gone.' },
    { level: 'error', text: 'The opening handoff is gone.' },
    { level: 'warning', edge: 'e1', text: 'The edge from "Implementer" to "Reviewer" goes whatever the answer, though a handoff into "Implementer" asks for a phrase.' },
  ] } })
  const listed = o.panel.locator('.wprob')
  assert.deepEqual(await listed.allTextContents(), ['!The profile of the node "Reviewer" is gone.', '!The opening handoff is gone.', '!The edge from "Implementer" to "Reviewer" goes whatever the answer, though a handoff into "Implementer" asks for a phrase.'])
  assert.deepEqual(await listed.evaluateAll(all => all.map(el => el.tagName)), ['BUTTON', 'DIV', 'BUTTON'])
  assert.deepEqual(await o.page.locator('#wfcanvas .err, #wfcanvas .warn').evaluateAll(all => all.filter(el => !el.matches('marker, .wmark')).map(el => `${el.id} ${el.classList.contains('err') ? 'err' : 'warn'}`)),
    ['wfe-e1 warn', 'wfn-n2 err', 'wfc-e1 warn'])
  assert.equal(await o.card('Reviewer').locator('.wmark.err').getAttribute('aria-label'), 'Error')
  assert.equal(await o.chip('Request review').locator('.wmark.warn').getAttribute('aria-label'), 'Warning')
  assert.equal(await o.page.locator('.kbnav button.on .wmark.err').count(), 1)

  await listed.nth(0).click()
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).inputValue(), 'Reviewer')
  assert.equal(await o.page.evaluate(() => document.activeElement.id), 'wfn-n2')
  assert.equal(await o.card('Reviewer').getAttribute('aria-pressed'), 'true')
  assert.deepEqual(await o.panel.locator('.wprob').allTextContents(), ['!The profile of the node "Reviewer" is gone.'])
  await o.page.keyboard.press('Escape')
  await listed.nth(2).click()
  await o.panel.getByRole('heading', { name: 'Implementer to Reviewer' }).waitFor()
  assert.equal(await o.page.evaluate(() => document.activeElement.id), 'wfc-e1')

  /* The service's check changes, with no save: what is drawn follows. */
  o.data.problems.w1 = [{ level: 'warning', node: 'n1', text: 'The gathering node "Implementer" has fewer than two edges into it.' }]
  await o.publish()
  assert.equal(await o.page.locator('#wfcanvas .wnode.err, #wfcanvas .wchip.warn, #wfcanvas .wedge.warn').count(), 0)
  assert.equal(await o.card('Implementer').locator('.wmark.warn').count(), 1)
  assert.equal(await o.page.locator('.kbnav .wmark').count(), 0)
  await o.page.keyboard.press('Escape')
  assert.deepEqual(await o.panel.locator('.wprob').allTextContents(), ['!The gathering node "Implementer" has fewer than two edges into it.'])
})

test('a save the service refuses says why, and the page goes back to what the service has', async t => {
  const o = await world(t, { workflows: [LOOP, { ...LOOP, id: 'w2', name: 'Other' }] })
  o.allowed.push(m => /status of 400/.test(m.text()) && m.location().url.endsWith('/api/workflows/w1'))
  const name = o.panel.getByLabel('Name', { exact: true })
  await name.fill('other')
  await name.press('Enter')
  await o.toast.getByText('That did not work: a workflow already has that name', { exact: true }).waitFor()
  await o.page.waitForFunction(() => document.querySelector('.kbnav button.on')?.firstChild.textContent === 'Implement and Review')
  assert.equal(await name.inputValue(), 'Implement and Review')

  o.refuse = 'the workflow "Implement and Review" is busy'
  o.hold = true
  await o.chip('Return findings').click()
  await o.panel.getByRole('button', { name: 'Remove Edge' }).click()
  assert.equal(await o.chip('Return findings').count(), 0)
  while (!o.release) await new Promise(resolve => setTimeout(resolve, 10))
  o.release()
  await o.toast.getByText('That did not work: the workflow "Implement and Review" is busy', { exact: true }).waitFor()
  await o.chip('Return findings').waitFor()
  await o.settled()
  assert.deepEqual(shape(o.saved('w1')), shape(LOOP))
  assert.equal(o.asked.length, 2)
})

test('removing a node removes its edges and, from the entry, leaves no entry; removing a workflow asks first and sends the removal', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.card('Implementer').click()
  await o.panel.getByRole('button', { name: 'Remove Node' }).click()
  await o.toast.getByText('Removed Implementer').waitFor()
  await o.settled()
  assert.deepEqual(shape(o.sent()), { ...shape(LOOP), entry: '', nodes: [{ label: 'Reviewer', profile: 'p2', gather: false }], edges: [] })
  assert.equal(await o.page.locator('#wfcanvas .wnode').count(), 1)
  assert.equal(await o.page.locator('#wfcanvas .wchip, #wfcanvas .wedge').count(), 0)
  assert.equal(await o.card('Reviewer').locator('.tag').count(), 0)

  await o.panel.getByRole('button', { name: 'Remove Workflow' }).click()
  await o.toast.getByText('Remove the workflow "Implement and Review"?').waitFor()
  assert.equal(o.asked.filter(a => a.method === 'DELETE').length, 0)
  await o.toast.getByRole('button', { name: 'Remove' }).click()
  await o.page.getByText('A workflow is sessions joined by handoffs.').waitFor()
  assert.deepEqual(o.asked.at(-1), { method: 'DELETE', url: '/api/workflows/w1', body: null })
  assert.deepEqual(o.data.knowledge.workflows, [])
})

test('an edge leads to the text of its handoff under Settings', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.chip('Return findings').click()
  await o.panel.getByRole('button', { name: 'Edit Its Text in Settings' }).click()
  const form = o.page.locator('#main form[data-form="handoff"][data-id="h2"]')
  await form.waitFor()
  assert.equal(await o.page.evaluate(() => location.hash), '#settings')
  assert.equal(await o.page.locator('#main h1').textContent(), 'Handoffs')
  assert.equal(await o.page.evaluate(() => document.activeElement.dataset.keep), 'handoff-h2-text')
  assert.equal(await form.locator('textarea').inputValue(), HANDOFFS[1].text)
  await o.page.goBack()
  await o.panel.getByRole('heading', { name: 'Reviewer to Implementer' }).waitFor()
})

test('a service that sends no workflows and no problems draws the view with none', async t => {
  const o = await world(t, { bare: true })
  await o.page.getByText('A workflow is sessions joined by handoffs.').waitFor()
  assert.equal(await o.page.getByRole('button', { name: 'New Workflow' }).count(), 1)
  assert.equal(await o.page.locator('.kbnav').getByText('No workflows yet.').count(), 1)
})

test('the demo says workflows are run by the Slorp service, and names the view between Sessions and PRs', async t => {
  const o = await world(t, { demo: true })
  await o.page.getByText('Workflows are run by the Slorp service, which this demo is not connected to.').waitFor()
  assert.deepEqual(await o.page.locator('#nav button').evaluateAll(all => all.map(b => b.firstChild.textContent)), ['Home', 'Efforts', 'Sessions', 'Workflows', 'PRs', 'Journal', 'Knowledge'])
  assert.equal(await o.page.locator('#wfcanvas').count(), 0)
})

/* Ends. The loop with an end each way out of the reviewer: approval to a success, and anything to a failure. */
const end = (id, label, kind, x, y) => ({ id, label, end: kind, x, y })
const ENDED = { ...LOOP, nodes: [...LOOP.nodes, { ...end('n3', 'Approved', 'success', 1000, 260), profile: '', gather: false }, end('n4', 'Rejected', 'failure', 600, 560)],
  edges: [...LOOP.edges, edge('e3', 'n2', 'n3', 'h2', { when: 'ph2' }), edge('e4', 'n2', 'n4', '')] }
const rect = async locator => (await locator.boundingBox())

test('an end is added, named, made a failure and drawn to with the pointer, and saved with no profile', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.panel.getByRole('button', { name: 'Add End' }).click()
  await o.page.waitForFunction(() => /-n[0-9a-f]{16}-label$/.test(document.activeElement?.dataset?.keep || '') && document.activeElement.selectionEnd === 4)
  assert.equal(await o.panel.locator('.label').first().textContent(), 'End')
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).inputValue(), 'Done')
  const box = o.panel.getByLabel('Label', { exact: true })
  await box.fill('Approved')
  await box.press('Enter')
  /* Its panel has a label, its kind and Remove, and nothing of a session's. */
  assert.equal(await o.panel.getByLabel(/^Profile/).count(), 0)
  assert.equal(await o.panel.getByRole('group', { name: 'Entry' }).count(), 0)
  assert.equal(await o.panel.getByRole('group', { name: 'Gathers' }).count(), 0)
  assert.equal(await o.panel.getByLabel('Add Handoff To').count(), 0)
  assert.deepEqual(await o.panel.getByRole('group', { name: 'Kind' }).getByRole('button').evaluateAll(all => all.map(b => [b.textContent, b.getAttribute('aria-pressed')])), [['Success', 'true'], ['Failure', 'false']])
  assert.equal(await o.panel.getByRole('button', { name: 'Remove End' }).count(), 1)
  const card = o.card('Approved')
  assert.deepEqual(await card.evaluate(c => [c.querySelector('.wk').textContent, c.querySelector('.wm').textContent, !!c.querySelector('.whandle'), c.querySelectorAll('.tag').length]), ['✓', 'Success', false, 0])
  await o.panel.getByRole('group', { name: 'Kind' }).getByRole('button', { name: 'Failure' }).click()
  assert.deepEqual(await card.evaluate(c => [c.querySelector('.wk').textContent, c.querySelector('.wm').textContent]), ['✕', 'Failure'])
  const size = await rect(card), node = await rect(o.card('Reviewer'))
  assert.deepEqual([size.width, size.height], [168, 52])
  assert.ok(size.width < node.width && size.height < node.height, 'an end is smaller than a node')
  for (const label of ['Implementer', 'Reviewer']) assert.ok(!overlap(size, await rect(o.card(label))), `the new end is clear of ${label}`)

  await o.page.getByRole('button', { name: /^‹ / }).click()
  await linkByPointer(o, 'Reviewer', 'Approved')
  /* An edge into an end has a closing handoff and When, and nothing of a limit. */
  assert.equal(await o.panel.getByLabel(/^Closing Handoff/).inputValue(), '')
  assert.equal(await o.panel.getByLabel(/^Closing Handoff/).locator('option').first().textContent(), 'None, the Response as Written')
  assert.equal(await o.panel.getByLabel(/^Goes on Its Own/).count(), 0)
  assert.equal(await o.panel.getByRole('group', { name: 'Then' }).count(), 0)
  assert.equal(await o.chip('Always').count(), 1)
  await o.panel.getByLabel(/^When/).selectOption('ph2')
  await o.chip('work_approved').waitFor()
  await o.settled()
  const sent = o.sent(), at = sent.nodes[2]
  assert.match(at.id, /^n[0-9a-f]{16}$/)
  assert.deepEqual(sent.nodes[2], { id: at.id, label: 'Approved', end: 'failure', x: at.x, y: at.y })
  assert.ok(Number.isInteger(at.x) && Number.isInteger(at.y))
  assert.deepEqual(sent.edges[2], { id: 'e3', from: 'n2', to: at.id, handoff: '', when: 'ph2', limit: 1, then: 'ask' })
  assert.equal(sent.entry, 'n1')

  await o.panel.getByLabel(/^Closing Handoff/).selectOption('h2')
  await o.settled()
  assert.equal(o.sent().edges[2].handoff, 'h2')
  assert.deepEqual(Object.keys(o.sent().nodes[2]).sort(), ['end', 'id', 'label', 'x', 'y'], 'what the service gave back is not sent again')
  assert.equal(await o.chip('work_approved').textContent(), 'Return findings · work_approved')
  assert.equal(await o.panel.getByRole('button', { name: 'Edit Its Text in Settings' }).count(), 1)
  /* An end is offered as where a node's edge goes. */
  await o.card('Implementer').click()
  assert.deepEqual(await o.panel.getByLabel('Add Handoff To').locator('option:not([disabled])').allTextContents(), ['Implementer (itself)', 'Reviewer', 'Approved'])
})

test('an end is added and joined to with the keyboard alone, and a node added after it is the entry', async t => {
  const o = await world(t)
  await newWorkflow(o, 'Approval', press('Enter'))
  await press('Enter')(o.panel.getByRole('button', { name: 'Add End' }))
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-label') && document.activeElement.selectionEnd === 4)
  await o.page.keyboard.type('Approved')
  await o.page.keyboard.press('Enter')
  await press('Space')(o.panel.getByRole('group', { name: 'Kind' }).getByRole('button', { name: 'Failure' }))
  await press('Space')(o.panel.getByRole('group', { name: 'Kind' }).getByRole('button', { name: 'Success' }))
  await o.page.keyboard.press('Escape')
  await addNodeByKeys(o, 'Reviewer', 'p2')
  await press('Enter')(o.card('Reviewer'))
  await o.panel.getByLabel('Add Handoff To').selectOption({ label: 'Approved' })
  await o.panel.getByRole('heading', { name: 'Reviewer to Approved' }).waitFor()
  await o.page.waitForFunction(() => document.activeElement?.matches('.wpanel select[data-key="handoff"]'))
  await o.panel.getByLabel(/^Closing Handoff/).selectOption('h2')
  await o.panel.getByLabel(/^When/).selectOption('ph2')
  await o.page.keyboard.press('Escape')
  await o.settled()
  const sent = o.sent(), [a, b] = sent.nodes
  for (const id of [a.id, b.id]) assert.match(id, /^n[0-9a-f]{16}$/)
  assert.notEqual(a.id, b.id)
  assert.deepEqual(sent.nodes, [{ id: a.id, label: 'Approved', end: 'success', x: a.x, y: a.y }, { id: b.id, label: 'Reviewer', profile: 'p2', gather: false, x: b.x, y: b.y }])
  assert.deepEqual(sent.edges, [{ id: 'e1', from: b.id, to: a.id, handoff: 'h2', when: 'ph2', limit: 1, then: 'ask' }])
  assert.equal(sent.entry, b.id)
  assert.equal(await o.card('Reviewer').locator('.tag').textContent(), 'Entry')
  assert.equal(await o.page.locator('#wfcanvas .whandle').count(), 1)
})

test('an end is drawn smaller, its curves end at its border, no chip meets a card, and it is dragged but never drawn from', async t => {
  const o = await world(t, { workflows: [ENDED], problems: { w1: [{ level: 'error', node: 'n4', text: 'Nothing leads to the node "Rejected" from the entry.' }] } })
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip').allTextContents(), ['Request review · 3× then ask', 'Return findings · changes_required · 2× then ask', 'Return findings · work_approved', 'Always'])
  const drawn = await o.page.evaluate(() => Object.fromEntries([...document.querySelectorAll('#wfcanvas .wedge')].map(p => {
    const id = p.id.slice(4), end = p.getPointAtLength(p.getTotalLength())
    return [id, { end: { x: end.x, y: end.y }, chip: document.getElementById(`wfc-${id}`).getBoundingClientRect().toJSON() }]
  })))
  const cards = { n2: { x: 580, y: 200, w: 196, h: 72 }, n3: { x: 1000, y: 260, w: 168, h: 52 }, n4: { x: 600, y: 560, w: 168, h: 52 } }
  for (const [id, to] of [['e3', 'n3'], ['e4', 'n4']]) {
    const c = cards[to], { end } = drawn[id], dx = Math.max(c.x - end.x, 0, end.x - (c.x + c.w)), dy = Math.max(c.y - end.y, 0, end.y - (c.y + c.h))
    assert.ok(Math.hypot(dx, dy) > 0.5 && Math.hypot(dx, dy) < 6, `${id} ends at the border of its end (${dx}, ${dy})`)
  }
  const boxes = await o.page.locator('#wfcanvas .wnode').evaluateAll(all => all.map(c => c.getBoundingClientRect().toJSON()))
  const chips = Object.values(drawn).map(d => d.chip)
  chips.forEach((a, i) => { boxes.forEach(b => assert.ok(!overlap(a, b), 'no chip meets a card')); chips.slice(i + 1).forEach(b => assert.ok(!overlap(a, b), 'no two chips meet')) })
  assert.equal(await o.card('Approved').locator('.whandle').count(), 0)
  assert.equal(await o.page.locator('#wfcanvas .whandle').count(), 2)

  /* A problem with an end leads to it, as one with a node does. */
  await o.panel.locator('.wprob').first().click()
  assert.equal(await o.page.evaluate(() => document.activeElement.id), 'wfn-n4')
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).inputValue(), 'Rejected')
  assert.equal(await o.panel.getByRole('group', { name: 'Kind' }).getByRole('button', { name: 'Failure' }).getAttribute('aria-pressed'), 'true')
  await o.panel.getByRole('group', { name: 'Kind' }).getByRole('button', { name: 'Failure' }).click()
  await o.page.keyboard.press('Escape')

  /* Dragged from anywhere, an end moves and draws no edge; past the canvas's edge it is kept inside, by its own size. */
  const from = await centre(o.card('Rejected'))
  await o.drag(from, await centre(o.card('Implementer')))
  await o.settled()
  assert.equal(o.sent().edges.length, 4)
  const moved = await centre(o.card('Rejected')), under = await centre(o.card('Implementer'))
  assert.ok(Math.hypot(moved.x - under.x, moved.y - under.y) < 1.5, 'it moved with the pointer')
  Object.assign(o.saved('w1').nodes.find(n => n.id === 'n4'), { x: 3700, y: 2300 })
  await o.publish()
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = el.scrollWidth; el.scrollTop = el.scrollHeight })
  const b = await rect(o.card('Rejected')), grip = { x: b.x + 30, y: b.y + 20 }
  await o.drag(grip, { x: grip.x + 400, y: grip.y + 100 })
  await o.settled()
  const c = await rect(o.page.locator('#wfcanvas')), kept = await rect(o.card('Rejected')), sent = o.sent().nodes.find(n => n.id === 'n4')
  assert.deepEqual([kept.x - c.x, kept.y - c.y, sent.x, sent.y], [4000 - 168, 2400 - 52, 4000 - 168, 2400 - 52])
  assert.deepEqual(Object.keys(sent).sort(), ['end', 'id', 'label', 'x', 'y'])
  assert.deepEqual(Object.keys(o.sent().nodes.find(n => n.id === 'n3')).sort(), ['end', 'id', 'label', 'x', 'y'], 'an end is sent without the profile the service gives it')
  assert.equal(o.asked.length, 2, 'a kind set to what it is sends nothing')
})

/* Runs. */
const CODEX = { id: 'p3', name: 'Codex Critic', engine: 'codex', codexModel: 'gpt-5-codex' }
const runSessions = () => [session('ses_a', 'Implement and Review · Implementer', { status: 'working' }), session('ses_b', 'Implement and Review · Reviewer', { agent: 'opencode', status: 'idle' })]
const runWorld = (t, runs, more = {}) => world(t, { workflows: [LOOP], runs, sessions: runSessions(), ...more })
/* Shows a run by its row in the left list. */
const mode = (o, name) => o.page.getByRole('group', { name: 'Workflow mode' }).getByRole('button', { name, exact: true })
async function openRun(o, i = 0) {
  if (await mode(o, 'Runs').getAttribute('aria-pressed') !== 'true') await mode(o, 'Runs').click()
  await o.listed().nth(i).click()
  await o.page.locator('#wfcanvas.run').waitFor()
}
const posted = o => o.runAsked.at(-1)

test('profiles create session lanes at the drop point on a zoomed and scrolled canvas, or by keyboard', async t => {
  const profiles = [{ ...PROFILES[0], effortLevel: 'high', permissionMode: 'auto' }, { ...PROFILES[1], opencodeVariant: 'medium' }]
  const o = await world(t, { profiles, runs: [RUN('r1')] })
  await newWorkflow(o, 'Review changes')
  assert.equal(await o.listed().count(), 0)
  await zoomTo(o, 50)
  const pane = o.page.locator('.wscroll'), point = { x: 270, y: 180 }
  await pane.evaluate(el => el.scrollTo(340, 120))
  const palette = o.page.locator('.wprofiles')
  await palette.getByRole('button', { name: /Critic/ }).dragTo(pane, { targetPosition: point })
  await o.card('Step 1').waitFor()
  await o.settled()
  const first = o.saved('w1').nodes[0], critic = o.saved('w1').lanes[0]
  assert.deepEqual([critic.name, critic.profile, first.lane, first.x, first.y, o.saved('w1').entry], ['Critic', 'p2', critic.id, (340 + point.x) * 2 - 98, (120 + point.y) * 2 - 36, first.id])
  const label = o.panel.getByLabel('Label', { exact: true })
  await label.fill('Pre-review')
  await label.press('Enter')
  await palette.getByRole('button', { name: /Builder/ }).press('Enter')
  await o.card('Step 1').waitFor()
  await label.fill('Implement')
  await label.press('Enter')
  await o.panel.getByRole('button', { name: 'Add Step', exact: true }).click()
  await o.card('Step 2').waitFor()
  await label.fill('Address feedback')
  await label.press('Enter')
  await o.panel.getByLabel('Step instructions').fill('Fix the reported issues.')
  await o.panel.getByLabel('Step instructions').press('Tab')
  await o.settled()
  const w = o.saved('w1')
  assert.deepEqual(w.lanes.map(l => l.profile), ['p2', 'p1'])
  assert.deepEqual(w.nodes.map(n => n.lane), [critic.id, w.lanes[1].id, w.lanes[1].id])
  assert.equal(w.nodes[2].instructions, 'Fix the reported issues.')
  assert.deepEqual(await o.page.locator('.wlane small').allTextContents(), ['OpenCode · openai/gpt-5 · medium', 'Claude Code · Opus · high effort'])
  assert.equal(await o.page.locator('.wlane .unasked').count(), 1)
  assert.equal(await o.page.locator('.wnode .wm, .wnode .unasked').count(), 0)
  await o.panel.getByLabel('Add Handoff To').selectOption({ label: 'Critic · Pre-review' })
  await o.panel.getByLabel(/^Handoff/).selectOption('h1')
  await o.settled()
  assert.equal(o.saved('w1').edges[0].to, first.id)
  await o.page.getByRole('button', { name: 'Arrange', exact: true }).click()
  await o.settled()
  const before = o.saved('w1').nodes.map(n => [n.x, n.y])
  assert.equal(before[1][0], before[2][0])
  assert.notEqual(before[0][0], before[1][0])
  const grip = await centre(o.card('Address feedback'))
  await o.drag(grip, { x: grip.x + 12, y: grip.y + 12 })
  await o.settled()
  const delta = o.saved('w1').nodes.map((n, i) => [n.x - before[i][0], n.y - before[i][1]])
  assert.deepEqual(delta[0], [0, 0])
  assert.ok(delta[1][0] > 0 && delta[1][1] > 0)
  assert.deepEqual(delta[1], delta[2])
  await o.card('Address feedback').press('Enter')
  const posts = o.asked.length
  await mode(o, 'Runs').click()
  assert.equal(await palette.count(), 0)
  assert.equal(await o.page.locator('.kbnav [data-act="wfSel"]').count(), 0)
  await o.page.keyboard.press('k')
  assert.equal(await o.page.locator('#wfcanvas.run').count(), 1)
  await mode(o, 'Editor').click()
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).inputValue(), 'Address feedback')
  assert.equal(o.asked.length, posts)
})

test('a workflow bundle downloads and can be chosen for import on another machine', async t => {
  const source = await world(t, { workflows: [LOOP] })
  const bundle = { format: 'slorp.definitions', version: 1, workflows: [LOOP], profiles: PROFILES, handoffs: HANDOFFS, phrases: PHRASES }
  await source.page.route('**/api/definitions/export?kind=workflow&id=w1', route => route.fulfill({ json: bundle }))
  const downloading = source.page.waitForEvent('download')
  await source.panel.getByRole('button', { name: 'Export Workflow' }).click()
  const file = await downloading
  assert.equal(file.suggestedFilename(), 'Implement-and-Review.slorp.json')
  const contents = readFileSync(await file.path())
  assert.deepEqual(JSON.parse(contents), bundle)

  const team = await world(t)
  await team.page.route('**/api/definitions/import', route => {
    assert.deepEqual(JSON.parse(route.request().postData()), bundle)
    team.data.knowledge.workflows = [{ ...LOOP, id: 'w42' }]
    return route.fulfill({ json: { workflow: 'w42', added: 9, reused: 0 } })
  })
  const choosing = team.page.waitForEvent('filechooser')
  await team.page.getByRole('button', { name: 'Import Definitions…' }).click()
  await (await choosing).setFiles({ name: file.suggestedFilename(), mimeType: 'application/json', buffer: contents })
  await team.card('Implementer').waitFor()
  assert.match(await team.toast.innerText(), /Imported nine definitions/)
  assert.equal(await team.page.locator('.kbnav button.on').getAttribute('data-id'), 'w42')
})

test('replacing definitions requires confirmation after choosing the bundle', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const bundle = { format: 'slorp.definitions', version: 1, workflows: [{ ...LOOP, name: 'Revised delivery' }], profiles: PROFILES, handoffs: HANDOFFS, phrases: PHRASES }
  let puts = 0
  await o.page.route('**/api/definitions', route => {
    assert.equal(route.request().method(), 'PUT')
    assert.deepEqual(route.request().postDataJSON(), bundle)
    o.data.knowledge.workflows = [{ ...bundle.workflows[0], id: 'w42' }]
    puts++
    return route.fulfill({ json: { added: 9, reused: 0, workflow: 'w42' } })
  })
  for (const accept of [false, true]) {
    const choosing = o.page.waitForEvent('filechooser')
    await o.page.getByRole('button', { name: 'Replace from Bundle…' }).click()
    const chooser = await choosing
    o.page.once('dialog', dialog => {
      assert.match(dialog.message(), /team.slorp.json/)
      return accept ? dialog.accept() : dialog.dismiss()
    })
    await chooser.setFiles({ name: 'team.slorp.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(bundle)) })
    if (accept) await o.toast.getByText('Workflow library replaced').waitFor()
    assert.equal(puts, accept ? 1 : 0)
    assert.equal(await o.page.locator('.kbnav button.on').getAttribute('data-id'), accept ? 'w42' : LOOP.id)
  }
})

test('a new profile can be configured, saved and used without leaving the workflow', async t => {
  const o = await world(t, { profiles: [] })
  o.data.capabilities.codex.workflowAutoPermissions = true
  await o.publish()
  await newWorkflow(o, 'Plan')
  const newProfile = o.page.getByRole('button', { name: 'New Profile' })
  const dialog = o.page.getByRole('dialog', { name: 'New Session Profile' })
  await newProfile.click()
  await dialog.getByLabel('Profile name').fill('Discarded')
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  assert.deepEqual(o.data.knowledge.profiles, [])
  await newProfile.click()
  await dialog.getByLabel('Profile name').fill('Planner')
  await dialog.getByRole('button', { name: 'Codex', exact: true }).click()
  await dialog.getByLabel('Profile Codex model').fill('test-model')
  await dialog.getByLabel('Profile sandbox').selectOption('read-only')
  assert.equal(await dialog.getByLabel('Profile approvals').inputValue(), 'auto-review')
  await dialog.getByRole('button', { name: 'Create Profile' }).click()
  await dialog.waitFor({ state: 'detached' })
  const card = o.page.locator('.wprofile', { hasText: 'Planner' })
  assert.match(await card.innerText(), /Codex · test-model/)
  await card.click()
  await o.settled()
  assert.equal(o.saved('w1').lanes[0].profile, o.data.knowledge.profiles[0].id)
  await newProfile.click()
  await dialog.getByLabel('Profile name').fill('Planner')
  o.allowed.push(m => m.text().includes('400') && m.location().url.endsWith('/api/profiles'))
  await dialog.getByRole('button', { name: 'Create Profile' }).click()
  await dialog.getByRole('alert').getByText('a profile already has that name').waitFor()
  await dialog.getByLabel('Profile name').fill('Writer')
  await dialog.getByRole('button', { name: 'Create Profile' }).click()
  await dialog.waitFor({ state: 'detached' })
  await o.page.reload()
  await o.page.locator('.wlane strong', { hasText: 'Planner' }).waitFor()
  assert.deepEqual(await o.page.locator('.wprofile b').allTextContents(), ['Planner', 'Writer'])
  assert.equal(o.saved('w1').nodes.length, 1)
})

test('review budgets save on the step and the run shows the recorded pass and escalation route', async t => {
  const graph = structuredClone(LOOP)
  graph.nodes.push({ id: 'decision', label: 'Coordinator decision', profile: 'p1', x: 920, y: 300 })
  graph.edges.push(edge('escalate', 'n2', 'decision', 'h2', { when: 'ph1' }))
  const snapshot = structuredClone(graph)
  Object.assign(snapshot.nodes[1], { reviewPasses: 3, reviewEscalation: 'escalate' })
  const o = await runWorld(t, [RUN('r1', { graph: snapshot, nodes: { n2: { state: 'working', entered: 3, reviewPass: 3 } } })], { workflows: [graph] })
  await o.card('Reviewer').click()
  await o.panel.getByLabel('Review budget').selectOption('3')
  await o.panel.getByLabel('Escalation handoff', { exact: false }).selectOption('escalate')
  await o.settled()
  assert.equal(o.saved('w1').nodes[1].reviewPasses, 3)
  assert.equal(o.saved('w1').nodes[1].reviewEscalation, 'escalate')
  await openRun(o)
  assert.match(await o.card('Reviewer').innerText(), /Blocker resolution · 3 of 3/)
  await o.page.getByLabel('Edge visibility').selectOption('future')
  assert.match(await o.page.locator('#wfc-escalate').innerText(), /Review escalated/)
})

test('the run shows the active review step and both conditional destinations', async t => {
  const graph = { ...structuredClone(LOOP), lanes: [{ id: 'builder', name: 'Builder', profile: 'p1' }, { id: 'reviewer', name: 'Pre-Reviewer', profile: 'p2' }],
    nodes: [{ id: 'n1', lane: 'builder', label: 'Address feedback', x: 60, y: 34 }, { id: 'n2', lane: 'reviewer', label: 'Check revision', x: 560, y: 60 },
      { id: 'done', end: 'success', label: 'Approved', x: 1060, y: 60 }],
    edges: [edge('changes', 'n2', 'n1', 'h2', { when: 'ph1' }), edge('approved', 'n2', 'done', '', { when: 'ph2' })] }
  const copies = [{ ...PROFILES[0], effortLevel: 'medium' }, { ...CODEX, id: 'p2', codexEffort: 'high' }]
  const o = await world(t, { workflows: [graph], runs: [RUN('r1', { graph, profiles: copies, nodes: { n1: { state: 'resting', entered: 1 }, n2: { state: 'working', session: 'ses_b', entered: 1 } } })], sessions: runSessions() })
  async function checkHeaderSpacing() {
    const lane = o.page.locator('#wfl-builder')
    const [canvas, frame, title, subtitle, step] = await Promise.all([
      rect(o.page.locator('#wfcanvas')), rect(lane), rect(lane.locator('strong')), rect(lane.locator('small')), rect(o.card('Address feedback')),
    ])
    assert.ok(frame.y >= canvas.y, 'a saved lane near the canvas edge has its entire header in view')
    assert.ok(title.y - frame.y >= 10)
    assert.ok(subtitle.y - (title.y + title.height) >= 3)
    assert.ok(step.y - (subtitle.y + subtitle.height) >= 12)
  }
  await checkHeaderSpacing()
  await openRun(o)
  await checkHeaderSpacing()
  assert.deepEqual(await o.page.locator('.wlane strong').allTextContents(), ['Builder', 'Pre-Reviewer'])
  assert.deepEqual(await o.page.locator('.wlane small').allTextContents(), ['Claude Code · Opus · medium effort', 'Codex · gpt-5-codex · high reasoning'])
  assert.equal(await o.page.locator('.wnode:not(.wend) .wm').count(), 0)
  await o.panel.getByText('Pre-Reviewer · Check revision', { exact: true }).waitFor()
  await o.panel.getByText('CHANGES REQUIRED → Builder · Address feedback', { exact: true }).waitFor()
  await o.panel.getByText('WORK APPROVED → Approved', { exact: true }).waitFor()
  assert.equal(await o.page.locator('.wnode.live b').textContent(), 'Check revision')
})

test('the run browser handles an empty list and keeps snapshots of removed definitions accessible', async t => {
  const o = await world(t, { runs: [] })
  await mode(o, 'Runs').click()
  await o.page.getByRole('heading', { name: 'No runs yet' }).waitFor()
  assert.equal(await o.page.getByRole('button', { name: 'New Workflow' }).count(), 0)
  o.runs.push(RUN('r1'), RUN('r2', { state: 'stopped' }))
  await o.publish()
  assert.match(await o.page.locator('.wgone').innerText(), /Implement and Review.*removed/s)
  await o.page.keyboard.press('j')
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statestopped/)
  await mode(o, 'Editor').click()
  assert.equal(await o.listed().count(), 0)
  await newWorkflow(o, 'Another definition')
  assert.equal(await o.page.locator('.wprofiles').count(), 1)
  await mode(o, 'Runs').click()
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statestopped/)
})

test('a run is started from its dialog: what keeps it from starting is listed there, and once begun it is shown', async t => {
  const o = await world(t, { workflows: [LOOP], runs: [], workspaces: [{ id: 'ws1', name: 'App', dir: '/work/app' }], efforts: [{ id: 'e1', name: 'Cache', dirs: ['/work/app'] }],
    problems: { w1: [{ level: 'error', text: 'The opening handoff is gone.' }] } })
  const run = o.panel.getByRole('button', { name: 'Run…' })
  assert.equal(await run.isDisabled(), true)
  assert.match(await o.panel.locator('.wgo').textContent(), /Its errors keep it from running\./)
  o.data.problems.w1 = []
  await o.publish()
  await run.click()
  const dialog = o.page.getByRole('dialog', { name: 'Run Implement and Review' })
  assert.equal(await dialog.getByText(/Start Codex's app server/).count(), 0, 'no node runs on Codex')
  assert.equal(await o.page.evaluate(() => document.activeElement.name), 'input')
  await o.page.keyboard.type('Add a cache')
  await dialog.getByLabel('Workspace').selectOption('ws1')
  assert.equal(await dialog.getByLabel(/^File Under/).inputValue(), 'e1')
  const problems = ['The directory must be an absolute path, or start with ~.', 'Claude Code does not have the Slorp plugin, which tells Slorp how each turn ends.']
  o.refuseNext(400, problems)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.getByRole('alert').waitFor()
  assert.deepEqual(await dialog.locator('.wwhy li').allTextContents(), problems)
  assert.deepEqual(posted(o), { url: '/api/runs', body: { workflow: 'w1', dir: '/work/app', effort: 'e1', input: 'Add a cache', startRuntime: false } })

  await dialog.getByLabel('Workspace').selectOption('__other')
  await o.page.waitForFunction(() => document.activeElement?.dataset.keep === 'run-dir')
  await o.page.keyboard.type('~/dev/app')
  await dialog.getByLabel(/^File Under/).selectOption('')
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs', body: { workflow: 'w1', dir: '~/dev/app', effort: '', input: 'Add a cache', startRuntime: false } })
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.equal(await o.page.locator('.kbnav .wrun.on').count(), 1)
  assert.match(await o.page.locator('.kbnav .wrun.on').textContent(), /running$/)
  assert.equal(await o.panel.getByRole('heading', { name: 'Implement and Review' }).count(), 1)
  assert.equal(await o.status('Implementer').textContent(), 'starting')
})

test('the choice to start Codex is offered only when a node runs on Codex and it is not running, and is sent', async t => {
  const codexLoop = { ...LOOP, nodes: [LOOP.nodes[0], { ...LOOP.nodes[1], profile: 'p3' }] }
  const o = await world(t, { workflows: [codexLoop], runs: [], profiles: [...PROFILES, CODEX], plugins: { codex: { running: false } } })
  await o.panel.getByRole('button', { name: 'Run…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Run Implement and Review' })
  await dialog.getByLabel('Input', { exact: false }).fill('Add a cache')
  await dialog.getByLabel('Directory').fill('/work/app')
  /* Left unticked, no consent is sent; the service refuses, and the dialog stays. */
  o.refuseNext(400, ['Codex is not running. Choose to start its app server, or open Codex in a terminal first.'])
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.getByRole('alert').waitFor()
  assert.equal(posted(o).body.startRuntime, false)
  await dialog.getByRole('checkbox', { name: /Start Codex's app server/ }).check()
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.equal(posted(o).body.startRuntime, true)

  /* With Codex running there is nothing to consent to, and none is sent. */
  o.data.plugins.codex.running = true
  await o.publish()
  await o.page.getByRole('button', { name: /^‹ / }).click()
  await o.panel.getByRole('button', { name: 'Run…' }).click()
  await dialog.getByLabel('Input', { exact: false }).fill('Add a cache')
  await dialog.getByLabel('Directory').fill('/work/app')
  assert.equal(await dialog.getByRole('checkbox').count(), 0)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.equal(o.runAsked.length, 3)
  assert.equal(posted(o).body.startRuntime, false)
})

test('a run is watched as the service changes it, to its end', async t => {
  const o = await runWorld(t, [RUN('r1')])
  await mode(o, 'Runs').click()
  assert.deepEqual(await o.listed().evaluateAll(all => all.map(b => b.lastChild.textContent)), ['running'])
  await openRun(o)
  const dot = label => o.card(label).locator('.dot').getAttribute('class')
  assert.equal(await dot('Implementer'), 'dot running')
  assert.equal(await o.status('Implementer').textContent(), 'working')
  assert.equal(await o.card('Implementer').locator('.wn').textContent(), '1×')
  assert.equal(await o.status('Reviewer').textContent(), 'not started')
  assert.equal(await o.card('Reviewer').locator('.dot').count(), 0)
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip').allTextContents(), [])
  assert.equal(await o.card('Implementer').locator('.wm').textContent(), 'Claude Code · Opus')
  /* The node at work is marked, and the edge its message came along; the run's first message came along none. */
  const marked = async () => [await o.page.locator('#wfcanvas .wnode.live b').allTextContents(), await o.page.locator('#wfcanvas .wedge.via').evaluateAll(all => all.map(p => [p.id, p.getAttribute('marker-end')].join(' '))),
    await o.page.locator('#wfcanvas .wchip.via').evaluateAll(all => all.map(c => c.id))]
  assert.deepEqual(await marked(), [['Implementer'], [], []])
  assert.equal(await o.card('Implementer').evaluate(c => getComputedStyle(c).animationName), 'wlive')
  assert.equal(await o.card('Reviewer').evaluate(c => getComputedStyle(c).animationName), 'none')

  /* The implementer's turn ends and its response goes to the reviewer, whose message waits while it starts. */
  Object.assign(o.run('r1'), { sent: { e1: 1 }, delivered: 1 })
  Object.assign(o.run('r1').nodes, { n1: { state: 'resting', session: 'ses_a', entered: 1 }, n2: { state: 'starting', entered: 0, message: { id: 'm2', text: 'Review this', via: ['e1'] }, waiting: [{ edge: 'e1', text: 'Review this' }] } })
  o.data.sessions[0].status = 'idle'
  await o.publish()
  assert.deepEqual(await marked(), [['Reviewer'], ['wfe-e1 url(#wfm-via)'], ['wfc-e1']])
  assert.equal(await dot('Implementer'), 'dot idle')
  assert.equal(await o.status('Reviewer').textContent(), 'starting · 1 waiting')
  assert.equal(await o.chip('Request review').textContent(), 'Request review · 1 / 3')

  Object.assign(o.run('r1'), { sent: { e1: 2, e2: 1 }, delivered: 3 })
  Object.assign(o.run('r1').nodes, { n1: { state: 'working', session: 'ses_a', entered: 2, message: { id: 'm3', text: 'Fix it', via: ['e2'] } }, n2: { state: 'sending', session: 'ses_b', entered: 1, message: { id: 'm4', text: 'Again', via: ['e1'] } } })
  o.data.sessions[0].status = 'working'
  await o.publish()
  assert.deepEqual(await marked(), [['Implementer', 'Reviewer'], ['wfe-e1 url(#wfm-via)', 'wfe-e2 url(#wfm-via)'], ['wfc-e1', 'wfc-e2']])
  assert.equal(await o.card('Implementer').locator('.wn').textContent(), '2×')
  assert.equal(await o.status('Reviewer').textContent(), 'sending')
  assert.equal(await dot('Reviewer'), 'dot idle')
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip').allTextContents(), ['Request review · 2 / 3', 'Return findings · changes_required · 1 / 2'])
  assert.match(await o.panel.locator('.wfacts').textContent(), /Handoffs Sent3 of 50/)

  Object.assign(o.run('r1'), { state: 'finished', endedAt: ago(0) })
  Object.assign(o.run('r1').nodes, { n1: { state: 'resting', session: 'ses_a', entered: 2 }, n2: { state: 'resting', session: 'ses_b', entered: 1 } })
  o.data.sessions = o.data.sessions.slice(1)
  o.data.archive = [{ id: 'ses_a', agent: 'claude', label: 'Implement and Review · Implementer', endedAt: ago(0) }]
  await o.publish()
  assert.equal(await dot('Implementer'), 'dot done')
  assert.deepEqual(await marked(), [[], [], []])
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statefinished.*Ended/)
  assert.equal(await o.panel.getByRole('button', { name: 'Stop Run' }).count(), 0)
  assert.equal(await o.page.locator('.kbnav .wrun.on').evaluate(b => b.lastChild.textContent), 'finished')
})

test('run timeline follows separate visits, keeps expanded turns open and separates later session activity', async t => {
  const events = [
    { kind: 'started', at: ago(9) },
    { kind: 'turn', at: ago(8), node: 'n1', text: 'Implement it', session: 'ses_a' },
    { kind: 'response', at: ago(7), visit: 2, node: 'n1', text: 'Ready for review' },
    { kind: 'handoff', at: ago(7), visit: 2, node: 'n2', edge: 'e1' },
    { kind: 'turn', at: ago(6), node: 'n2', text: 'Review this change', parents: [2], via: ['e1'] }
  ]
  const o = await runWorld(t, [RUN('r1', { timeline: events, nodes: { n1: { state: 'resting', visit: 2, session: 'ses_a' }, n2: { state: 'working', visit: 5, session: 'ses_b' } } })])
  await openRun(o)
  const views = o.page.getByRole('group', { name: 'Run view' })
  await views.getByRole('button', { name: 'Timeline' }).click()
  const tl = o.page.getByRole('region', { name: 'Run timeline' })
  const firstReview = tl.getByRole('button', { name: /Reviewer.*Visit 1/ })
  await firstReview.click()
  await tl.getByText('Implementer (visit 1)', { exact: false }).waitFor()
  await tl.getByText('Review this change', { exact: true }).waitFor()
  const r = o.run('r1')
  r.timeline.push({ kind: 'response', at: ago(5), visit: 5, node: 'n2', text: 'Please simplify this', phrase: 'ph1' },
    { kind: 'turn', node: 'n1', at: ago(4), text: 'Revise it', parents: [5], via: ['e2'] })
  Object.assign(r.nodes.n1, { state: 'working', visit: 7 })
  await o.publish()
  await tl.getByText('Please simplify this').waitFor()
  assert.equal(await firstReview.getAttribute('aria-expanded'), 'true')
  await tl.getByRole('button', { name: /Implementer.*Visit 2/ }).waitFor()
  r.timeline.push({ kind: 'dropped', visit: 7, node: 'n1', edge: 'e1', at: ago(3) })
  Object.assign(r, { state: 'finished', outcome: 'incomplete', endedAt: ago(3) })
  o.data.sessions[0].timeline = [{ at: ago(1), prompt: 'Merged after the run ended' }]
  await o.publish()
  await tl.getByText('Handoff dropped').waitFor()
  await tl.getByText('Later activity outside this run').waitFor()
  assert.match(await tl.innerText(), /Merged after the run ended/)
  await views.getByRole('button', { name: 'Graph' }).click()
  await o.page.locator('#wfcanvas.run').waitFor()
})

test('sequence follows delivered handoffs across sessions and within one session, live and after completion', async t => {
  const graph = structuredClone(LOOP)
  graph.lanes = [{ id: 'builder', name: 'Builder', profile: 'p1' }]
  graph.nodes[0].lane = 'builder'
  graph.nodes.push({ ...node('wrap', 'Wrap up', 'p1', 80, 400), lane: 'builder' })
  graph.edges.push(edge('next', 'n1', 'wrap', 'h2'))
  const events = [
    { kind: 'started', at: ago(7) },
    { kind: 'turn', at: ago(6), node: 'n1', text: 'Build the feature' },
    { kind: 'handoff', at: ago(5), node: 'n2', edge: 'e1', visit: 2 },
    { kind: 'turn', at: ago(5), node: 'n2', text: 'Review the change' },
    { kind: 'handoff', at: ago(4), node: 'n1', edge: 'e2', visit: 4 },
    { kind: 'turn', at: ago(4), node: 'n1', text: 'Revise after review' }
  ]
  const o = await runWorld(t, [RUN('seq', { graph, timeline: events, nodes: {
    n1: { state: 'working', visit: 6 }, n2: { state: 'resting', visit: 4 }, wrap: { state: 'fresh' }
  } })])
  await openRun(o)
  const views = o.page.getByRole('group', { name: 'Run view' })
  const sequence = views.getByRole('button', { name: 'Sequence' })
  await sequence.click()
  const diagram = o.page.getByRole('region', { name: 'Run sequence diagram' })
  const revision = diagram.getByRole('button', { name: /Implementer.*Visit 2/ })
  await revision.waitFor()
  assert.match(await revision.innerText(), /working/)
  const messages = diagram.getByRole('img')
  assert.match(await messages.nth(0).getAttribute('aria-label'), /Builder · Implementer → Reviewer, Request review/)
  assert.match(await messages.nth(1).getAttribute('aria-label'), /Reviewer → Builder · Implementer, Return findings/)
  const lines = await diagram.locator('.wseqlife').evaluateAll(els => els.map(el => el.getBoundingClientRect().x))
  const arrow = await messages.first().boundingBox()
  assert.equal(lines.length, 2)
  assert.ok(Math.abs(arrow.x - lines[0]) < 2 && Math.abs(arrow.x + arrow.width - lines[1]) < 2)
  await revision.click()
  const timeline = o.page.getByRole('region', { name: 'Run timeline' })
  await timeline.getByText('Revise after review', { exact: true }).waitFor()
  assert.equal(await timeline.getByRole('button', { name: /Implementer.*Visit 2/ }).getAttribute('aria-expanded'), 'true')
  await sequence.click()
  const r = o.run('seq')
  r.timeline.push({ kind: 'handoff', at: ago(2), node: 'wrap', edge: 'next', visit: 6 },
    { kind: 'turn', at: ago(2), node: 'wrap', text: 'Summarize the change' })
  Object.assign(r, { state: 'finished', endedAt: ago(1) })
  await o.publish()
  await diagram.getByText('Run finished').waitFor()
  await diagram.getByRole('button', { name: /Wrap up.*Visit 1/ }).waitFor()
  assert.equal(await diagram.locator('.wseqlife').count(), 2)
  assert.equal(await messages.count(), 3)
  assert.match(await diagram.locator('.wseqmsg.self').getAttribute('aria-label'), /Builder · Implementer → Builder · Wrap up/)
  await views.getByRole('button', { name: 'Timeline' }).click()
  await timeline.getByText('Run finished').waitFor()
})

test('an older run timeline shows the retained step messages without inventing earlier visits', async t => {
  const o = await runWorld(t, [RUN('old', { state: 'finished', endedAt: ago(1), nodes: {
    n1: { state: 'resting', entered: 3, message: { sentAt: ago(2), text: 'Last revision' } }
  } })])
  await openRun(o)
  await o.page.getByRole('button', { name: 'Timeline', exact: true }).click()
  const tl = o.page.getByRole('region', { name: 'Run timeline' })
  await tl.getByText(/predates turn recording/).waitFor()
  assert.equal(await tl.locator('.xc').count(), 1)
  await tl.getByRole('button', { name: /Implementer.*Last saved message/ }).click()
  await tl.getByText('Last revision', { exact: true }).waitFor()
  await o.page.getByRole('button', { name: 'Sequence', exact: true }).click()
  await o.page.getByText(/predates handoff recording/).waitFor()
  assert.equal(await o.page.locator('.wseqlife').count(), 0)
})

test('live edge visibility follows actual arrivals, past deliveries and reachable branches through a loop', async t => {
  const graph = structuredClone(LOOP)
  graph.nodes.push(node('prior', 'Intake', 'p1', 50, 10), node('finish', 'Close', 'p1', 850, 200))
  graph.edges.push(edge('manual', 'prior', 'n1', 'h1'), edge('unused', 'prior', 'finish', 'h2'), edge('close', 'n2', 'finish', 'h2'))
  graph.edges.push(edge('spent', 'n2', 'prior', 'h2', { then: 'stop', limit: 1 }))
  const nodes = { n1: { state: 'resting' }, n2: { state: 'working', message: { via: ['e1'] } } }
  const o = await runWorld(t, [RUN('r1', { graph, nodes, traversed: ['spent', 'manual', 'e1'], sent: { e1: 1, spent: 1 } })], { workflows: [graph] })
  await openRun(o)
  const select = o.page.getByRole('combobox', { name: 'Edge visibility' })
  const check = async ids => {
    for (const selector of ['.wedge', '.wchip']) {
      assert.deepEqual(await o.page.locator('#wfcanvas ' + selector).evaluateAll(items => items.map(el => el.id.slice(4)).sort()), [...ids].sort())
    }
    assert.equal(await o.page.locator('#wfcanvas .wnode').count(), 4)
  }
  assert.equal(await select.inputValue(), 'active')
  await check(['e1'])
  await select.selectOption('past')
  await check(['manual', 'e1', 'spent'])
  await select.selectOption('future')
  await check(['e1', 'e2', 'close'])
  await select.selectOption('all')
  await check(graph.edges.map(e => e.id))
  await select.selectOption('active')
  Object.assign(o.run('r1').nodes, { n1: { state: 'working', message: { via: ['e2', 'manual'] } }, n2: { state: 'resting' } })
  await o.publish()
  await check(['e2', 'manual'])
  await select.selectOption('past')
  await o.page.reload()
  await select.waitFor()
  assert.equal(await select.inputValue(), 'past')
  Object.assign(o.run('r1'), { state: 'finished', endedAt: ago(0) })
  await o.publish()
  assert.equal(await select.count(), 0)
  await check(graph.edges.map(e => e.id))
  await mode(o, 'Editor').click()
  assert.equal(await select.count(), 0)
  await check(graph.edges.map(e => e.id))
})

test('a run is drawn from its own graph when the workflow has changed since, and cannot be changed on the canvas', async t => {
  const changed = { ...LOOP, nodes: [{ ...LOOP.nodes[0], label: 'Builder', x: 300 }, LOOP.nodes[1], node('n3', 'Tester', 'p1', 900, 500)], edges: [LOOP.edges[0]] }
  const o = await world(t, { workflows: [changed], runs: [RUN('r1')], sessions: runSessions() })
  await mode(o, 'Runs').click()
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.deepEqual(await o.page.locator('#wfcanvas .wnode b').allTextContents(), ['Implementer', 'Reviewer'])
  await o.page.getByLabel('Edge visibility').selectOption('all')
  assert.equal(await o.page.locator('#wfcanvas .wchip').count(), 2)
  assert.equal((await o.card('Implementer').boundingBox()).x - (await o.page.locator('#wfcanvas').boundingBox()).x, 80)
  assert.equal(await o.page.locator('#wfcanvas .whandle').count(), 0)
  assert.equal(await o.panel.locator('input, select').count(), 0)

  const before = await o.card('Reviewer').boundingBox(), grip = { x: before.x + 40, y: before.y + 30 }
  await o.drag(grip, { x: grip.x + 150, y: grip.y + 120 })
  assert.deepEqual(await o.card('Reviewer').boundingBox(), before)
  await o.drag(await centre(o.card('Implementer')), await centre(o.card('Reviewer')))
  await o.card('Reviewer').click()
  await o.toast.getByText('Its session has not started yet').waitFor()
  assert.equal(o.asked.length, 0, 'nothing is sent to the workflow')
  assert.equal(o.saved('w1').nodes[1].x, 580)

  await mode(o, 'Editor').click()
  await o.card('Builder').waitFor()
  assert.equal(await o.page.locator('#wfcanvas.run').count(), 0)
})

test('a held handoff at its limit is shown, opened in the Send To dialog with the run\'s message, changed and sent, or dropped', async t => {
  const held = { id: 'h1', kind: 'limit', node: 'n2', edge: 'e2', text: 'The reviewer found:\nCache keys collide.\n\nCHANGES REQUIRED' }
  const nodes = { n1: { state: 'working', session: 'ses_a', entered: 2, message: { id: 'm2', text: 'Fix it', via: ['e2'] } }, n2: { state: 'resting', session: 'ses_b', entered: 2 } }
  const o = await runWorld(t, [RUN('r1', { nodes, held: [held, { ...held, id: 'h2', text: 'Again' }], sent: { e1: 3, e2: 2 }, delivered: 5 })])
  await mode(o, 'Runs').click()
  assert.equal(await o.listed().locator('.wmark.warn').count(), 1)
  await openRun(o)
  const chip = o.chip('Return findings')
  assert.match(await chip.getAttribute('class'), /held/)
  assert.equal(await chip.locator('.wmark.held').count(), 1)
  assert.match(await o.page.locator('#wfe-e2').getAttribute('class'), /held/)
  assert.equal(await o.page.locator('#wfcanvas :is(.wedge, .wchip).via').count(), 0)
  assert.equal(await o.page.locator('#wfe-e2').getAttribute('marker-end'), 'url(#wfm-held)')
  const rows = o.panel.locator('.wheld')
  assert.equal(await rows.count(), 2)
  assert.match(await rows.first().textContent(), /Held at Its Limit.*Reviewer to Implementer.*has gone 2 times on its own, as many as it may/)

  await rows.first().getByRole('button', { name: 'Send…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Held at Its Limit' })
  const box = dialog.getByLabel(/^Message/)
  await box.waitFor()
  assert.equal(await box.inputValue(), held.text)
  assert.equal(await o.page.evaluate(() => document.activeElement.name), 'text')
  assert.match(await dialog.textContent(), /From Reviewer to Implementer, in a run of Implement and Review\./)
  await box.fill('The reviewer found:\nCache keys collide. Use the tenant in the key.')
  await o.publish()
  assert.equal(await box.inputValue(), 'The reviewer found:\nCache keys collide. Use the tenant in the key.')
  await dialog.getByRole('button', { name: 'Send', exact: true }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h1', body: { do: 'send', text: 'The reviewer found:\nCache keys collide. Use the tenant in the key.' } })
  await o.page.waitForFunction(() => document.querySelectorAll('.wpanel .wheld').length === 1)

  /* Opened from its chip, it is dropped. */
  await chip.click()
  await dialog.getByLabel(/^Message/).waitFor()
  await dialog.getByRole('button', { name: 'Drop' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h2', body: { do: 'drop' } })
  await o.panel.getByText('Nothing is held.').waitFor()
  assert.equal(await o.page.locator('#wfcanvas .held:not(marker)').count(), 0)
})

test('a zero-limit self handoff accepts a reply in the run or a recheck without a reply', async t => {
  const graph = structuredClone(LOOP)
  graph.edges.push(edge('wait', 'n2', 'n2', 'h2', { limit: 0 }))
  const held = { id: 'wait1', kind: 'limit', node: 'n2', edge: 'wait', text: 'May I open the PR?\nPR PENDING' }
  const o = await runWorld(t, [RUN('r1', { graph, held: [held] })])
  await openRun(o)
  const row = o.panel.locator('#wfh-wait1')
  assert.match(await row.innerText(), /Dropping this handoff ends this path/)
  await row.getByRole('button', { name: 'Reply and continue…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Waiting for your reply' })
  const reply = dialog.getByLabel(/Your reply/)
  await reply.fill('Approved. Open the PR.')
  await o.publish()
  assert.equal(await reply.inputValue(), 'Approved. Open the PR.')
  assert.equal(await dialog.getByLabel('Message from this step').inputValue(), held.text)
  await dialog.getByRole('button', { name: 'Continue run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/wait1', body: { do: 'send', text: held.text + '\n\nUser reply:\nApproved. Open the PR.' } })

  o.run('r1').held.push({ ...held, id: 'wait2', text: 'Check whether the PR has merged.' })
  await o.publish()
  await o.panel.getByRole('button', { name: 'Reply and continue…' }).click()
  await reply.waitFor()
  assert.equal(await reply.inputValue(), '')
  await dialog.getByRole('button', { name: 'Continue run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/wait2', body: { do: 'send', text: 'Check whether the PR has merged.' } })
})

test('a message that failed is tried again, a cut response says why, and a refusal is shown', async t => {
  const o = await runWorld(t, [RUN('r1', { held: [
    { id: 'h1', kind: 'failed', node: 'n2', edge: 'e1', text: '/review this', why: 'Claude Code runs a message beginning with / as a command.' },
    { id: 'h2', kind: 'cut', node: 'n1', edge: 'e1', text: '…the end of it', why: 'the record could not be read' },
    { id: 'h3', kind: 'failed', node: 'n1', text: 'Add a cache', why: 'the session could not be started' },
    { id: 'h4', kind: 'ceiling', node: 'n2', edge: 'e2', text: 'The reviewer found: more' }], delivered: 50 })])
  await openRun(o)
  assert.match(await o.card('Implementer').getAttribute('class'), /held/)
  await o.page.getByLabel('Edge visibility').selectOption('all')
  for (const id of ['wfc-e1', 'wfe-e1', 'wfc-e2', 'wfe-e2']) assert.match(await o.page.locator(`#${id}`).getAttribute('class'), /held/)
  assert.match(await o.panel.locator('#wfh-h4').textContent(), /Held at the Ceiling.*Reviewer to Implementer.*The run has sent 50 handoffs, as many as it may before it asks\. Sending this lets it send as many again\./)
  await o.chip('Return findings').click()
  const ceiling = o.page.getByRole('dialog', { name: 'Held at the Ceiling' })
  assert.equal(await ceiling.getByLabel(/^Message/).inputValue(), 'The reviewer found: more')
  await o.page.keyboard.press('Escape')
  const rows = o.panel.locator('.wheld')
  assert.match(await rows.nth(1).textContent(), /Only the End of the Response.*The whole of Implementer's response could not be read \(the record could not be read\), so what would go to Reviewer is only the end of it\./)
  assert.match(await rows.nth(2).textContent(), /The run's input to Implementer.*The message to Implementer could not be sent: the session could not be started\./)

  await rows.first().getByRole('button', { name: 'Try Again…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Not Sent' })
  await dialog.getByLabel(/^Message/).waitFor()
  assert.match(await dialog.textContent(), /could not be sent: Claude Code runs a message beginning with \/ as a command\./)
  await dialog.getByLabel(/^Message/).fill('Review this')
  o.refuseNext(400, 'the run has ended')
  await dialog.getByRole('button', { name: 'Try Again' }).click()
  await o.toast.getByText('That did not work: the run has ended', { exact: true }).waitFor()
  assert.equal(await dialog.isVisible(), true)
  await dialog.getByRole('button', { name: 'Try Again' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h1', body: { do: 'send', text: 'Review this' } })

  await rows.first().getByRole('button', { name: 'Send…' }).click()
  const cut = o.page.getByRole('dialog', { name: 'Only the End of the Response' })
  assert.equal(await cut.getByLabel(/^Message/).inputValue(), '…the end of it')
  assert.match(await cut.textContent(), /is only the end of it/)
})

test('a held phrase is answered in place with a phrase, or with none', async t => {
  const turn = { response: '', prompt: '', session: 'ses_b', dir: '/work/app', branch: 'main', asked: ['ph1', 'ph2'] }
  const o = await runWorld(t, [RUN('r1', { held: [{ id: 'h1', kind: 'phrase', node: 'n2', turn }, { id: 'h2', kind: 'phrase', node: 'n2', turn }] })])
  await openRun(o)
  assert.equal(await o.card('Reviewer').locator('.wmark.held').count(), 2)
  const row = o.panel.locator('.wheld').first()
  assert.match(await row.textContent(), /Which Phrase\?.*Reviewer's response ends with none of the phrases it was asked for/)
  assert.deepEqual(await row.getByRole('button').allTextContents(), ['changes_required', 'work_approved', 'None of These'])
  await row.getByRole('button', { name: 'changes_required' }).click()
  await o.page.waitForFunction(() => document.querySelectorAll('.wpanel .wheld').length === 1)
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h1', body: { do: 'phrase', phrase: 'ph1' } })
  await o.panel.getByRole('button', { name: 'None of These' }).click()
  await o.panel.getByText('Nothing is held.').waitFor()
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h2', body: { do: 'phrase', phrase: '' } })
})

test('a stuck node says why in words, and Use Latest Response is offered only where the run offers it', async t => {
  const reasons = { interrupted: 'Its turn was interrupted.', refused: 'Its model refused the turn.', failed: 'Its turn failed.', joined: 'Another message joined its turn, so its answer may be to that.',
    'no answer': 'Its turn ended without an answer.', 'waiting on the user': 'Its session is waiting on you, with a permission prompt or a question.', 'session failed': 'Its session failed.', 'session closed': 'Its session closed.',
    'not known to be at work': 'Slorp could not tell whether its session was still at work, so it did not stop it.' }
  const short = { interrupted: 'interrupted', refused: 'refused', failed: 'turn failed', joined: 'joined', 'no answer': 'no answer', 'waiting on the user': 'waiting on you', 'session failed': 'session failed', 'session closed': 'session closed', 'not known to be at work': 'left alone' }
  const keys = Object.keys(reasons)
  const graph = { ...LOOP, nodes: keys.map((k, i) => node(`s${i}`, `Node ${i}`, 'p1', 40 + (i % 4) * 260, 80 + Math.floor(i / 4) * 200)), edges: [{ ...LOOP.edges[0], from: 's0', to: 's1' }] }
  const nodes = Object.fromEntries(keys.map((k, i) => [`s${i}`, { state: 'working', session: 'ses_a', entered: 1, stuck: k, message: { id: `m${i}`, text: '', via: [LOOP.edges[0].id] }, ...(i < 2 ? { latest: true } : {}) }]))
  const o = await runWorld(t, [RUN('r1', { graph, nodes })])
  await mode(o, 'Runs').click()
  assert.equal(await o.listed().locator('.wmark.err').count(), 1)
  await openRun(o)
  assert.equal(await o.page.locator('#wfcanvas .wedge').count(), 0)
  await o.page.getByLabel('Edge visibility').selectOption('past')
  assert.equal(await o.page.locator('#wfcanvas .wedge').count(), 1)
  assert.equal(await o.page.locator('#wfcanvas :is(.wedge, .wchip).via').count(), 0)
  for (const [i, k] of keys.entries()) {
    assert.equal(await o.status(`Node ${i}`).textContent(), `Stuck: ${short[k]}`)
    assert.doesNotMatch(await o.page.locator(`#wfn-s${i}`).getAttribute('class'), /live/)
    assert.match(await o.panel.locator(`#wfs-s${i}`).textContent(), new RegExp(reasons[k].replace(/[.?]/g, '\\$&')))
    assert.equal(await o.page.locator(`#wfn-s${i}`).getAttribute('title'), `Node ${i}: ${reasons[k]} Entered one time.`)
  }
  assert.equal(await o.panel.getByRole('button', { name: 'Use Latest Response' }).count(), 2)
  assert.equal(await o.panel.locator('#wfs-s2').getByRole('button', { name: 'Use Latest Response' }).count(), 0)
  await o.panel.locator('#wfs-s1').getByRole('button', { name: 'Use Latest Response' }).click()
  await o.toast.getByText('Took its latest response').waitFor()
  assert.deepEqual(posted(o), { url: '/api/runs/r1/nodes/s1/latest', body: {} })
  o.refuseNext(502, 'the response could not be read: the record is gone')
  await o.panel.locator('#wfs-s0').getByRole('button', { name: 'Use Latest Response' }).click()
  await o.toast.getByText('That did not work: the response could not be read: the record is gone', { exact: true }).waitFor()
  assert.deepEqual(posted(o), { url: '/api/runs/r1/nodes/s0/latest', body: {} })
})

test('Stop asks first and is sent, a paused run says so, and a run that has ended offers no Stop', async t => {
  const o = await runWorld(t, [RUN('r2', { state: 'paused', nodes: { n1: { state: 'working', session: 'ses_a', entered: 1, mayHaveBegun: true }, n2: { state: 'fresh', entered: 0 } } }), RUN('r1')])
  await openRun(o, 1)
  const live = o.page.locator('#wfcanvas .wnode.live')
  assert.equal(await live.count(), 1)
  await o.panel.getByRole('button', { name: 'Stop Run' }).click()
  await o.toast.getByText('Stop the run of "Implement and Review"?').waitFor()
  assert.equal(o.runAsked.length, 0)
  await o.toast.getByRole('button', { name: 'Stop' }).click()
  await o.page.waitForFunction(() => !document.querySelector('.wpanel [data-act="wfStop"]'))
  assert.deepEqual(posted(o), { url: '/api/runs/r1/stop', body: {} })
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statestopped/)
  assert.equal(await o.status('Implementer').textContent(), 'working')
  assert.equal(await live.count(), 0)

  await openRun(o, 0)
  assert.match(await o.panel.getByRole('status').textContent(), /Slorp restarted while this run was going, so it was paused\. It cannot be continued.*A message to Implementer may have begun a turn before it stopped\./)
  assert.equal(await o.panel.getByRole('button', { name: 'Stop Run' }).count(), 1)
  assert.equal(await live.count(), 0)
})

test('a held handoff and a finished run under Attention open what they are about', async t => {
  const finished = RUN('r2', { state: 'finished', endedAt: ago(1), startedAt: ago(30) })
  const turn = { response: '', prompt: '', session: 'ses_b', dir: '/work/app', branch: 'main', asked: ['ph1', 'ph2'] }
  const running = RUN('r1', { held: [{ id: 'h1', kind: 'limit', node: 'n2', edge: 'e2', text: 'Held text' }, { id: 'h2', kind: 'phrase', node: 'n2', turn }] })
  const items = [
    { id: 'run-r1-h1', kind: 'handoff', urgency: 'awaiting', title: 'Implement and Review', ask: 'The handoff from Reviewer to Implementer has gone as many times as it may on its own. Send it or drop it.', summary: '', run: 'r1', held: 'h1', at: ago(2), replies: [] },
    { id: 'run-r1-h2', kind: 'handoff', urgency: 'awaiting', title: 'Implement and Review', ask: "Reviewer's response ends with none of the phrases it was asked for. Say which it was.", summary: '', run: 'r1', held: 'h2', at: ago(3), replies: [] },
    { id: 'run-r2', kind: 'review', urgency: 'whenever', title: 'Implement and Review', ask: 'The run has finished.', run: 'r2', at: ago(1), replies: [] }]
  const o = await runWorld(t, [running, finished], { items })
  await o.page.locator('#nav').getByRole('button', { name: /^Home/ }).click()
  assert.equal(await o.page.locator('#nav .count').textContent(), '3')
  const queue = o.page.locator('.queue .qi')
  assert.equal(await queue.count(), 3)
  assert.match(await queue.first().textContent(), /Workflow/)
  await queue.first().getByRole('button', { name: 'Open It…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Held at Its Limit' })
  assert.equal(await dialog.getByLabel(/^Message/).inputValue(), 'Held text')
  assert.equal(await o.page.evaluate(() => location.hash), '#workflows')
  await o.page.keyboard.press('Escape')
  await o.page.locator('.wpanel').getByRole('heading', { name: 'Implement and Review' }).waitFor()
  assert.equal(await o.page.locator('#wfcanvas.run').count(), 1)

  await o.page.goBack()
  await o.page.keyboard.press('j')
  await queue.nth(1).getByRole('button', { name: 'Answer It on the Run ›' }).click()
  await o.page.waitForFunction(() => document.activeElement?.closest('[role="group"]')?.getAttribute('aria-label') === 'Which phrase it ended with')
  assert.equal(await o.page.evaluate(() => document.activeElement.textContent), 'changes_required')

  await o.page.goBack()
  await o.page.keyboard.press('j')
  await o.page.keyboard.press('j')
  await queue.nth(2).getByRole('button', { name: 'Open the Run ›' }).click()
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statefinished/)
  assert.equal(await o.page.locator('.kbnav .wrun.on').evaluate(b => b.lastChild.textContent), 'finished')
})

test('in the Attention view, a held handoff and a finished run are listed, moved between with the keyboard, and open what they are about', async t => {
  const running = RUN('r1', { held: [{ id: 'h1', kind: 'limit', node: 'n2', edge: 'e2', text: 'Held text' }] })
  const finished = RUN('r2', { state: 'finished', endedAt: ago(1), startedAt: ago(30) })
  const items = [
    { id: 'run-r1-h1', kind: 'handoff', urgency: 'awaiting', title: 'Implement and Review', ask: 'The handoff from Reviewer to Implementer has gone as many times as it may on its own. Send it or drop it.', summary: '', run: 'r1', held: 'h1', at: ago(2), replies: [] },
    { id: 'run-r2', kind: 'review', urgency: 'whenever', title: 'Implement and Review', ask: 'The run has finished.', run: 'r2', at: ago(1), replies: [] }]
  const o = await runWorld(t, [running, finished], { items })
  await o.page.evaluate(() => { state.legacyAttention = true; go('attention'); render() })
  const rows = o.page.locator('#main .pane.list .row'), detail = o.page.locator('#main .pane.detail')
  assert.equal(await rows.count(), 2)
  assert.deepEqual(await rows.evaluateAll(all => all.map(r => r.querySelector('.kind').textContent)), ['Workflow', 'Workflow'])
  assert.equal(await o.page.locator('#main .pane.side').count(), 0)
  assert.equal(await detail.locator('.ask').textContent(), items[0].ask)

  await o.page.keyboard.press('j')
  await detail.getByText('The run has finished.').waitFor()
  assert.match(await rows.nth(1).getAttribute('class'), /\bsel\b/)
  await o.page.keyboard.press('k')
  await detail.getByText(items[0].ask).waitFor()
  await detail.getByRole('button', { name: 'Open It…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Held at Its Limit' })
  assert.equal(await dialog.getByLabel(/^Message/).inputValue(), 'Held text')
  await o.page.keyboard.press('Escape')

  await o.page.goBack()
  await rows.nth(1).click()
  await detail.getByRole('button', { name: 'Open the Run ›' }).click()
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statefinished/)
})

test('a session of a run names its run and node, and leads back to the run', async t => {
  const o = await runWorld(t, [RUN('r1')])
  await o.page.evaluate(() => { showSession('ses_a'); render() })
  const back = o.page.getByRole('button', { name: 'Implementer in a run of Implement and Review ›' })
  await back.waitFor()
  await back.click()
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.equal(await o.page.locator('.kbnav .wrun.on').count(), 1)
  /* A closed one does too. */
  o.data.archive = [{ id: 'ses_old', agent: 'claude', label: 'Implement and Review · Reviewer', startedAt: ago(9), endedAt: ago(2), cwd: '/work/app' }]
  o.run('r1').nodes.n2 = { state: 'resting', session: 'ses_old', entered: 1 }
  await o.publish()
  await o.page.evaluate(() => { showSession('ses_old'); render() })
  await o.page.getByRole('button', { name: 'Reviewer in a run of Implement and Review ›' }).click()
  await o.page.locator('#wfcanvas.run').waitFor()
  /* A card with a session opens it. */
  await o.card('Implementer').click()
  await back.waitFor()
  assert.equal(await o.page.evaluate(() => location.hash), '#sessions')
})

test('a snapshot with no runs draws the editor as before', async t => {
  const o = await world(t, { workflows: [LOOP], sessions: runSessions() })
  assert.equal(await o.page.locator('.kbnav .wrun').count(), 0)
  assert.equal(await o.page.locator('#wfcanvas.run').count(), 0)
  assert.equal(await o.page.locator('#wfcanvas .whandle').count(), 2)
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip').allTextContents(), ['Request review · 3× then ask', 'Return findings · changes_required · 2× then ask'])
  await o.page.evaluate(() => { showSession('ses_a'); render() })
  await o.page.getByRole('heading', { name: /Implementer/ }).waitFor()
  assert.equal(await o.page.getByRole('button', { name: /in a run of/ }).count(), 0)
})

/* Runs of a workflow with ends. */
const RESULT = 'The reviewer found:\nThe cache is keyed by tenant.\n\nWORK APPROVED'
const resting = () => ({ n1: { state: 'resting', session: 'ses_a', entered: 1 }, n2: { state: 'resting', session: 'ses_b', entered: 1 } })
const ENDED_RUN = (id, more) => RUN(id, { graph: structuredClone(ENDED), state: 'finished', endedAt: ago(1), nodes: resting(), ...more })
const endWorld = (t, runs, more = {}) => runWorld(t, runs, { workflows: [ENDED], ...more })
const labels = o => o.panel.locator('.label').allTextContents()

test('a run that reached a success end marks the end and its edge, says how it ended, and reads, shows and copies the result', async t => {
  const o = await endWorld(t, [ENDED_RUN('r1', { outcome: 'success', end: 'n3', reached: [{ end: 'n3', node: 'n2', edge: 'e3', text: RESULT, at: ago(1) }],
    lost: [{ kind: 'limit', node: 'n2', edge: 'e2' }] })])
  o.holdWhole = true
  await mode(o, 'Runs').click()
  assert.deepEqual(await o.listed().evaluateAll(all => all.map(b => b.lastChild.textContent)), ['Approved'])
  assert.equal(await o.listed().locator('.wmark').count(), 0)
  await openRun(o)
  await o.page.evaluate(() => { window.copied = []; Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copied.push(text) } } }) })
  assert.deepEqual(await o.page.locator('#wfcanvas .wend').evaluateAll(all => all.map(c => [c.querySelector('b').textContent, c.querySelector('.wm').textContent, c.classList.contains('reached'), c.tagName])),
    [['Approved', 'Success · reached', true, 'BUTTON'], ['Rejected', 'Failure · not reached', false, 'BUTTON']])
  const colour = async (sel, prop) => o.page.evaluate(([s, p]) => getComputedStyle(document.querySelector(s))[p], [sel, prop])
  const green = await o.page.evaluate(() => { const i = document.createElement('i'); i.style.color = 'var(--k-local)'; document.body.append(i); const c = getComputedStyle(i).color; i.remove(); return c })
  assert.equal(await colour('#wfn-n3', 'borderTopColor'), green)
  assert.notEqual(await colour('#wfn-n4', 'borderTopColor'), green)
  assert.deepEqual(await o.page.locator('#wfcanvas .wedge.via').evaluateAll(all => all.map(p => [p.id, p.getAttribute('marker-end')].join(' '))), ['wfe-e3 url(#wfm-via)'])
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip.via').evaluateAll(all => all.map(c => c.id)), ['wfc-e3'])
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip').allTextContents(), ['Request review · 0 / 3', 'Return findings · changes_required · 0 / 2', 'Return findings · work_approved', 'Always'])
  assert.match(await o.panel.locator('.wfacts').textContent(), /Statefinished.*Ended.*Outcome✓Approved/)
  assert.equal(await o.panel.locator('.wfacts .wout.success').count(), 1)
  assert.deepEqual(await labels(o), ['Run', 'Result', 'Held for You'])

  /* Until the run is read whole, the result says it is being read; the snapshot's copy is blank. */
  const row = o.panel.locator('#wfr-0')
  assert.match(await row.textContent(), /Approved.*Reviewer's response.*Reading the result…/s)
  assert.equal(await row.getByRole('button', { name: 'Copy' }).isDisabled(), true)
  await until(() => o.releaseWhole)
  o.releaseWhole()
  await row.locator('.wtext').waitFor()
  assert.equal(await row.locator('.wtext').evaluate(el => el.textContent), RESULT)
  assert.equal(await o.panel.locator('input, select, textarea').count(), 0)
  await row.getByRole('button', { name: 'Copy' }).click()
  await o.toast.getByText('Copied').waitFor()
  assert.deepEqual(await o.page.evaluate(() => window.copied), [RESULT])

  /* An end reached again is read again; a read that fails says why, and is tried again when asked. */
  o.run('r1').reached.push({ end: 'n3', node: 'n1', edge: '', text: 'Done by hand.', at: ago(0) })
  o.failRead = 'the run is busy'
  o.allowed.push(m => m.text().includes('status of 500'))
  await o.publish()
  await o.panel.locator('#wfr-1').getByText('The result could not be read: the run is busy.').waitFor()
  assert.match(await o.panel.locator('#wfr-1').textContent(), /Implementer's response/)
  assert.equal(await row.locator('.wtext').evaluate(el => el.textContent), RESULT)
  await o.panel.locator('#wfr-1').getByRole('button', { name: 'Read It Again' }).click()
  await o.panel.locator('#wfr-1 .wtext').waitFor()
  assert.equal(await o.panel.locator('#wfr-1 .wtext').textContent(), 'Done by hand.')
  assert.deepEqual(o.runReads, ['r1', 'r1', 'r1'])

  /* The end's card leads to the last result it was reached with; one not reached says so. */
  await o.page.locator('.wpanel').evaluate(el => { el.scrollTop = 0 })
  await o.page.evaluate(() => document.activeElement.blur())
  await o.card('Approved').click()
  assert.equal(await o.page.evaluate(() => document.activeElement.closest('.wres')?.id), 'wfr-1')
  await o.card('Rejected').click()
  await o.toast.getByText('The run has not reached it').waitFor()
  assert.equal(await o.page.evaluate(() => location.hash), '#workflows')
})

test('a run that failed, and one that reached no end, are marked in the list and say what was lost', async t => {
  const o = await endWorld(t, [
    ENDED_RUN('r2', { outcome: 'failure', end: 'n4', reached: [{ end: 'n4', node: 'n2', edge: 'e4', text: 'No.', at: ago(1) }],
      lost: [{ kind: 'limit', node: 'n2', edge: 'e2' }, { kind: 'dropped', node: 'n2', edge: 'e1' }, { kind: 'dropped', node: 'n1' }] }),
    ENDED_RUN('r3', { outcome: 'incomplete', lost: [{ kind: 'limit', node: 'n1', edge: 'e1' }] })])
  await mode(o, 'Runs').click()
  assert.deepEqual(await o.listed().evaluateAll(all => all.map(b => [b.lastChild.lastChild.textContent, b.querySelector('.wmark.err')?.title])), [['Rejected', 'It ended in failure'], ['incomplete', 'It reached no end']])

  await openRun(o, 0)
  assert.match(await o.panel.locator('.wfacts').textContent(), /Outcome✕Rejected/)
  const red = await o.page.evaluate(() => { const i = document.createElement('i'); i.style.color = 'var(--err)'; document.body.append(i); const c = getComputedStyle(i).color; i.remove(); return c })
  assert.equal(await o.panel.locator('.wfacts .wout').evaluate(el => getComputedStyle(el).color), red)
  assert.equal(await o.page.locator('#wfn-n4').evaluate(c => getComputedStyle(c).borderTopColor), red)
  assert.deepEqual(await labels(o), ['Run', 'Result', 'Lost', 'Held for You'])
  await o.panel.locator('#wfr-0 .wtext').waitFor()
  assert.match(await o.panel.locator('#wfr-0').textContent(), /Rejected.*Reviewer's response.*No\./s)
  assert.deepEqual(await o.panel.locator('.wlost li').allTextContents(), ['The handoff from Reviewer to Implementer stopped at its limit.', 'You dropped what Implementer had for Reviewer.', 'You dropped what was held for Implementer.'])
  assert.deepEqual(await o.page.locator('#wfcanvas .wedge.bad').evaluateAll(all => all.map(p => [p.id, p.getAttribute('marker-end')].join(' '))), ['wfe-e4 url(#wfm-bad)'])
  assert.deepEqual(await o.page.locator('#wfcanvas .wchip.bad').evaluateAll(all => all.map(c => c.id)), ['wfc-e4'])
  assert.equal(await o.page.locator('#wfcanvas :is(.wedge, .wchip).via').count(), 0)

  await openRun(o, 1)
  assert.match(await o.panel.locator('.wfacts').textContent(), /OutcomeIncomplete/)
  assert.deepEqual(await labels(o), ['Run', 'Lost', 'Held for You'])
  assert.deepEqual(await o.panel.locator('.wlost li').allTextContents(), ['The handoff from Implementer to Reviewer stopped at its limit.'])
  assert.equal(await o.page.locator('#wfcanvas .wend.reached, #wfcanvas :is(.wedge, .wchip).via').count(), 0)
  assert.deepEqual(await o.page.locator('#wfcanvas .wend .wm').allTextContents(), ['Success · not reached', 'Failure · not reached'])
})

test('a finished run with no outcome is drawn as before', async t => {
  const o = await runWorld(t, [RUN('r1', { state: 'finished', endedAt: ago(1), nodes: resting(), lost: [{ kind: 'limit', node: 'n2', edge: 'e2' }] })])
  await mode(o, 'Runs').click()
  assert.deepEqual(await o.listed().evaluateAll(all => all.map(b => [b.lastChild.textContent, b.querySelectorAll('.wmark').length])), [['finished', 0]])
  await openRun(o)
  assert.deepEqual(await o.panel.locator('.wfacts dt').allTextContents(), ['State', 'Began', 'Ended', 'Directory', 'Handoffs Sent'])
  assert.deepEqual(await labels(o), ['Run', 'Held for You'])
  assert.equal(await o.page.locator('#wfcanvas .wend, #wfcanvas :is(.wedge, .wchip).via, .wpanel .wres').count(), 0)
  assert.deepEqual(o.runReads, [])
})

test('a response with nowhere to go is held on its node, and sent along an edge, to an end, or dropped', async t => {
  const turn = { response: '', prompt: '', session: 'ses_b', dir: '/work/app', branch: 'main', asked: [] }
  const held = ['h1', 'h2', 'h3', 'h4'].map(id => ({ id, kind: 'nowhere', node: id === 'h3' ? 'n1' : 'n2', turn }))
  const o = await endWorld(t, [RUN('r1', { graph: structuredClone(ENDED), held, nodes: resting() })])
  await mode(o, 'Runs').click()
  assert.equal(await o.listed().locator('.wmark.warn').count(), 1)
  await openRun(o)
  assert.match(await o.card('Reviewer').getAttribute('class'), /held/)
  assert.deepEqual(await o.card('Reviewer').locator('.wmark.held').allTextContents(), ['?', '?', '?'])
  assert.equal(await o.page.locator('#wfcanvas .wchip.held').count(), 0)
  const row = o.panel.locator('#wfh-h1')
  assert.equal(await row.locator('.wht').textContent(), '?Nowhere to GoReviewer')
  assert.equal(await row.locator('p').textContent(), "Reviewer's response goes along no edge of the workflow. Where should it go?")
  assert.deepEqual(await row.getByRole('group', { name: 'Where it goes' }).getByRole('button').allTextContents(),
    ['To Implementer · Return findings', 'End as Approved', 'End as Rejected', 'Drop'])
  assert.deepEqual(await o.panel.locator('#wfh-h3').getByRole('group', { name: 'Where it goes' }).getByRole('button').allTextContents(),
    ['To Reviewer · Request review', 'End as Approved', 'End as Rejected', 'Drop'])

  /* An end is reached along the node's own edge into it, and straight from a node that has none. */
  await row.getByRole('button', { name: 'To Implementer · Return findings' }).click()
  await o.page.waitForFunction(() => document.querySelectorAll('.wpanel .wheld').length === 3)
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h1', body: { do: 'route', edge: 'e2' } })
  await o.panel.locator('#wfh-h2').getByRole('button', { name: 'End as Rejected' }).click()
  await o.page.waitForFunction(() => document.querySelectorAll('.wpanel .wheld').length === 2)
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h2', body: { do: 'route', edge: 'e4' } })
  await o.panel.locator('#wfh-h3').getByRole('button', { name: 'End as Approved' }).click()
  await o.page.waitForFunction(() => document.querySelectorAll('.wpanel .wheld').length === 1)
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h3', body: { do: 'route', end: 'n3' } })
  await o.panel.locator('#wfh-h4').getByRole('button', { name: 'Drop' }).click()
  await o.panel.getByText('Nothing is held.').waitFor()
  assert.deepEqual(posted(o), { url: '/api/runs/r1/held/h4', body: { do: 'drop' } })
  assert.equal(await o.page.locator('.modal').count(), 0)
})

test('a response with nowhere to go under Attention, on Home and in the Attention view, opens its run to be answered', async t => {
  const turn = { response: '', prompt: '', session: 'ses_b', dir: '/work/app', branch: 'main', asked: [] }
  const items = [{ id: 'run-r1-h1', kind: 'handoff', urgency: 'awaiting', title: 'Implement and Review', ask: "Reviewer's response has nowhere to go. Say where to send it.", summary: '', run: 'r1', held: 'h1', at: ago(2), replies: [] }]
  const o = await endWorld(t, [RUN('r1', { graph: structuredClone(ENDED), held: [{ id: 'h1', kind: 'nowhere', node: 'n2', turn }], nodes: resting() })], { items })
  const focused = () => o.page.waitForFunction(() => document.activeElement?.closest('[role="group"]')?.getAttribute('aria-label') === 'Where it goes' && document.activeElement.textContent === 'To Implementer · Return findings')
  await o.page.locator('#nav').getByRole('button', { name: /^Home/ }).click()
  await o.page.locator('.queue .qi').first().getByRole('button', { name: 'Answer It on the Run ›' }).click()
  await focused()
  assert.equal(await o.page.locator('#wfcanvas.run').count(), 1)
  assert.equal(await o.page.locator('.modal').count(), 0)

  await o.page.evaluate(() => { state.legacyAttention = true; go('attention'); render() })
  await o.page.locator('#main .pane.detail').getByRole('button', { name: 'Answer It on the Run ›' }).click()
  await focused()
  assert.equal(await o.page.locator('.modal').count(), 0)
  assert.equal(o.runAsked.length, 0)
})

/* The canvas's zoom and pan. */
/* What the pane scrolls past the canvas's bottom by, in pixels at any zoom. */
const ROOM = 64
const bar = o => o.page.getByRole('group', { name: 'Canvas' })
const zoomButton = (o, name) => bar(o).getByRole('button', { name })
const percent = o => bar(o).locator('[data-to="reset"]').textContent()
const zoomOf = (o, id = 'w1') => o.page.evaluate(id => state.wfZoom[id] ?? 1, id)
/* What the browser has kept of a workflow's zoom. */
const keptZoom = (o, id = 'w1') => o.page.evaluate(id => JSON.parse(localStorage.getItem('slorp.proto.v1')).wfZoom[id], id)
/* Presses a zoom button until the canvas is at pct, from where it is. */
async function zoomTo(o, pct) {
  await zoomButton(o, /Back to 100%/).click()
  const out = pct < 100
  for (let i = 0; i < 8 && (await percent(o)) !== `${pct}%`; i++) await zoomButton(o, out ? 'Zoom Out' : 'Zoom In').click()
  assert.equal(await percent(o), `${pct}%`)
}
const scrolled = o => o.page.locator('.wscroll').evaluate(el => [el.scrollLeft, el.scrollTop])
/* The canvas point under a point of the screen. */
const canvasAt = async (o, at) => {
  const c = await o.page.locator('#wfcanvas').boundingBox(), z = await zoomOf(o)
  return { x: (at.x - c.x) / z, y: (at.y - c.y) / z }
}
/* The middle of the pane, where the buttons zoom about. */
const middleOf = o => o.page.locator('.wscroll').evaluate(el => { const r = el.getBoundingClientRect(); return { x: r.x + el.clientWidth / 2, y: r.y + el.clientHeight / 2 } })
const near = (a, b, within, what) => { assert.ok(Math.abs(a.x - b.x) <= within && Math.abs(a.y - b.y) <= within, `${what}: ${JSON.stringify(a)} is not near ${JSON.stringify(b)}`) }
/* Scrolls with a key held, as a pinch on a trackpad does. */
async function wheelWith(o, key, at, deltaY) {
  await o.page.mouse.move(at.x, at.y)
  await o.page.keyboard.down(key)
  await o.page.mouse.wheel(0, deltaY)
  await o.page.keyboard.up(key)
}

test('the canvas is 4000 by 2400, and its scroll follows how far it is zoomed', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const size = () => o.page.locator('.wscroll').evaluate(el => [el.scrollWidth, el.scrollHeight])
  assert.deepEqual(await size(), [4000, 2400 + ROOM])
  assert.deepEqual(await o.page.locator('#wfcanvas').evaluate(c => [c.offsetWidth, c.offsetHeight]), [4000, 2400])
  assert.equal(await percent(o), '100%')
  await zoomTo(o, 50)
  assert.deepEqual(await size(), [2000, 1200 + ROOM])
  assert.deepEqual(await o.page.locator('#wfcanvas').evaluate(c => [c.getBoundingClientRect().width, c.getBoundingClientRect().height]), [2000, 1200])
  await zoomTo(o, 150)
  assert.deepEqual(await size(), [6000, 3600 + ROOM])
  const b = await o.card('Implementer').boundingBox()
  assert.deepEqual([b.width, b.height], [294, 108], 'text and cards scale together')
  assert.equal(await o.page.locator('#wfcanvas').evaluate(c => getComputedStyle(c).transform), 'matrix(1.5, 0, 0, 1.5, 0, 0)')
})

test('the zoom buttons step from 20% to 150%, the percentage returns to 100%, and all are buttons the keyboard works', async t => {
  const o = await world(t, { workflows: [LOOP] })
  assert.deepEqual(await bar(o).getByRole('button').evaluateAll(all => all.map(b => b.getAttribute('aria-label') || b.textContent)), ['Zoom Out', '100%, Back to 100%', 'Zoom In', 'Fit', 'Arrange'])
  const steps = []
  for (let i = 0; i < 8; i++) { await zoomButton(o, 'Zoom Out').click(); steps.push(await percent(o)) }
  assert.deepEqual(steps, ['75%', '67%', '50%', '33%', '25%', '20%', '20%', '20%'])
  await zoomButton(o, /Back to 100%/).click()
  assert.equal(await percent(o), '100%')
  const up = []
  for (let i = 0; i < 4; i++) { await zoomButton(o, 'Zoom In').click(); up.push(await percent(o)) }
  assert.deepEqual(up, ['125%', '150%', '150%', '150%'])

  /* Each is reached by the keyboard alone, and keeps the focus it was given. */
  await press('Enter')(zoomButton(o, 'Zoom Out'))
  assert.equal(await percent(o), '125%')
  assert.equal(await o.page.evaluate(() => document.activeElement.getAttribute('aria-label')), 'Zoom Out')
  await o.page.keyboard.press('Tab')
  assert.equal(await o.page.evaluate(() => document.activeElement.dataset.to), 'reset')
  await o.page.keyboard.press('Space')
  assert.equal(await percent(o), '100%')
  await o.page.keyboard.press('Tab')
  await o.page.keyboard.press('Enter')
  assert.equal(await percent(o), '125%')
  await o.page.keyboard.press('Tab')
  assert.equal(await o.page.evaluate(() => document.activeElement.textContent), 'Fit')
  await o.page.keyboard.press('Tab')
  assert.equal(await o.page.evaluate(() => document.activeElement.textContent), 'Arrange')
  assert.equal(o.asked.length, 0, 'zooming sends nothing to the service')
})

test('the buttons stay in their corner of the pane as the canvas scrolls', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const pane = await o.page.locator('.wpane').boundingBox(), before = await bar(o).boundingBox()
  assert.ok(before.x + before.width <= pane.x + pane.width && before.y + before.height <= pane.y + pane.height, 'inside the pane')
  assert.ok(before.x > pane.x + pane.width / 2 && before.y > pane.y + pane.height / 2, 'in a corner')
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 900; el.scrollTop = 700 })
  assert.deepEqual(await bar(o).boundingBox(), before)
  /* A shorter percentage makes it narrower, and it stays in its corner. */
  await zoomTo(o, 50)
  const after = await bar(o).boundingBox()
  assert.deepEqual([after.x + after.width, after.y + after.height], [before.x + before.width, before.y + before.height])
})

test('a card in the canvas\'s bottom-right corner is scrolled clear of the buttons, at 100% and at the lowest zoom', async t => {
  const o = await world(t, { workflows: [{ ...LOOP, nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p2', 3700, 2300)] }] })
  /* The window is made short, so that even the lowest zoom has a canvas taller than the pane. */
  await o.page.setViewportSize({ width: 1500, height: 420 })
  const inset = Number.parseFloat(await bar(o).evaluate(el => getComputedStyle(el).bottom))
  for (const pct of [100, 20]) {
    await zoomTo(o, pct)
    await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = el.scrollWidth; el.scrollTop = el.scrollHeight })
    const [width, height, across, down] = await o.page.locator('.wscroll').evaluate(el => [el.scrollWidth, el.scrollHeight, el.clientWidth, el.clientHeight])
    const z = pct / 100, buttons = await bar(o).boundingBox(), card = await o.card('Reviewer').boundingBox()
    assert.equal(width, Math.max(4000 * z, across), `${pct}%: the width is the canvas's, or the pane's where that is less`)
    assert.equal(height, 2400 * z + ROOM, `${pct}%: the height is the canvas's and the room`)
    assert.ok(height > down, `${pct}%: there is something to scroll`)
    assert.ok(ROOM >= buttons.height + inset, `${pct}%: room for the buttons ${buttons.height} and their inset ${inset}`)
    assert.ok(!overlap(card, buttons), `${pct}%: the card is clear of the buttons`)
    const pressed = await o.page.evaluate(at => document.elementFromPoint(at.x, at.y)?.closest('.wnode')?.id, { x: card.x + card.width / 2, y: card.y + card.height / 2 })
    assert.equal(pressed, 'wfn-n2', `${pct}%: the card is what a press there reaches`)
  }
  assert.equal(o.asked.length, 0)
})

test('zooming about a point and Fit are right with the room under the canvas', async t => {
  const o = await world(t, { workflows: [{ ...LOOP, nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p2', 3700, 2300)] }] })
  /* Scrolled to the end, with the room under the canvas in view, a point is held through zooming in and out. */
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = el.scrollWidth; el.scrollTop = el.scrollHeight })
  const at = { x: 900, y: 700 }, under = await canvasAt(o, at)
  await wheelWith(o, 'Control', at, -100)
  near(await canvasAt(o, at), under, 1, 'in at the end')
  await wheelWith(o, 'Control', at, 100)
  near(await canvasAt(o, at), under, 1, 'and out again')
  /* Fit shows both cards, which are in opposite corners, and not the room. */
  await zoomButton(o, 'Fit').click()
  const view = await o.page.locator('.wscroll').evaluate(el => ({ ...el.getBoundingClientRect().toJSON(), width: el.clientWidth, height: el.clientHeight }))
  for (const label of ['Implementer', 'Reviewer']) {
    const b = await o.card(label).boundingBox()
    assert.ok(b.x >= view.x && b.x + b.width <= view.x + view.width && b.y >= view.y && b.y + b.height <= view.y + view.height, `${label} is in the pane`)
  }
  assert.equal(await zoomOf(o), 0.2, 'at the lowest, the cards are as far apart as the canvas is wide')
})

test('a card dragged at 50% and at 150% stays under the pointer and is saved in the canvas\'s own units', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const dragCard = async (label, dx, dy) => {
    const b = await o.card(label).boundingBox(), grip = { x: b.x + b.width / 4, y: b.y + b.height / 4 }
    await o.drag(grip, { x: grip.x + dx, y: grip.y + dy })
    const a = await o.card(label).boundingBox()
    return [a.x - b.x, a.y - b.y]
  }
  await zoomTo(o, 50)
  assert.deepEqual(await dragCard('Implementer', 100, 60), [100, 60])
  await o.settled()
  assert.deepEqual([o.sent().nodes[0].x, o.sent().nodes[0].y], [80 + 200, 200 + 120])
  await zoomTo(o, 150)
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 0; el.scrollTop = 0 })
  assert.deepEqual(await dragCard('Implementer', 90, 45), [90, 45])
  await o.settled()
  assert.deepEqual([o.sent().nodes[0].x, o.sent().nodes[0].y], [280 + 60, 320 + 30])
  assert.deepEqual([o.sent().nodes[1].x, o.sent().nodes[1].y], [580, 200], 'the other card is where it was')
  assert.ok(o.sent().nodes.every(n => Number.isInteger(n.x) && Number.isInteger(n.y)))
})

test('an edge is drawn at 50% from a card\'s handle, and a press moved by a few pixels draws none', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await zoomTo(o, 50)
  const handle = await centre(o.card('Implementer').locator('.whandle'))
  /* Three pixels on the screen are six on the canvas, and not enough. */
  await o.drag(handle, { x: handle.x - 3, y: handle.y }, 3)
  assert.equal(o.asked.length, 0)
  await o.drag(handle, await centre(o.card('Reviewer')))
  await o.panel.getByRole('heading', { name: 'Implementer to Reviewer' }).waitFor()
  await o.settled()
  assert.deepEqual(o.sent().edges.map(e => e.id), ['e1', 'e2', 'e3'])
})

test('a card is dragged past the canvas\'s edge at 50% and kept inside it', async t => {
  const o = await world(t, { workflows: [{ ...LOOP, nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p2', 3700, 2300)] }] })
  await zoomTo(o, 50)
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = el.scrollWidth; el.scrollTop = el.scrollHeight })
  const b = await o.card('Reviewer').boundingBox(), grip = { x: b.x + 20, y: b.y + 10 }
  await o.drag(grip, { x: grip.x + 150, y: grip.y + 150 })
  await o.settled()
  assert.deepEqual([o.sent().nodes[1].x, o.sent().nodes[1].y], [4000 - 196, 2400 - 72])
})

test('the zoom is kept for each workflow in the browser and not in the workflow, and a run is drawn at its workflow\'s', async t => {
  const other = { ...LOOP, id: 'w2', name: 'Other', entry: 'n1', nodes: LOOP.nodes.map(n => ({ ...n })), edges: LOOP.edges.map(e => ({ ...e })) }
  const o = await world(t, { workflows: [LOOP, other], runs: [RUN('r1')], sessions: runSessions() })
  await zoomTo(o, 50)
  await o.page.getByRole('button', { name: /^Other/ }).click()
  await o.page.getByRole('heading', { name: 'Workflow' }).or(o.panel.getByLabel('Name', { exact: true })).first().waitFor()
  assert.equal(await percent(o), '100%', 'a workflow never zoomed opens at 100%')
  await zoomTo(o, 125)
  await o.page.locator('.kbnav button', { hasText: /^Implement and Review/ }).first().click()
  assert.equal(await percent(o), '50%')
  /* A run of it is at its workflow's, and zooming there is zooming it. */
  await openRun(o)
  assert.equal(await percent(o), '50%')
  assert.equal(await o.card('Implementer').evaluate(c => c.getBoundingClientRect().width), 98)
  await zoomButton(o, 'Zoom In').click()
  assert.equal(await percent(o), '67%')
  assert.equal(await keptZoom(o), 0.67, 'kept as soon as it is changed')
  await mode(o, 'Editor').click()
  await o.card('Implementer').waitFor()
  assert.equal(await percent(o), '67%')
  /* Kept in the browser: it comes back after a reload, and nothing was sent to the service or put in a workflow. */
  await o.page.reload()
  await o.card('Implementer').waitFor()
  assert.equal(await percent(o), '67%')
  assert.deepEqual(await o.page.evaluate(() => JSON.parse(localStorage.getItem('slorp.proto.v1')).wfZoom), { w1: 0.67, w2: 1.25 })
  assert.equal(o.asked.length, 0)
  assert.equal(o.runAsked.length, 0)
  assert.equal(JSON.stringify(o.saved('w1')).includes('zoom'), false)
})

test('Fit shows every card and chip with a margin at no more than 100%, and leaves a small workflow at 100%', async t => {
  const spread = { ...LOOP, nodes: [node('n1', 'Implementer', 'p1', 500, 400), node('n2', 'Reviewer', 'p2', 2300, 1300)],
    edges: [...LOOP.edges, edge('e3', 'n1', 'n1', 'h2', { when: 'ph1', limit: 2 })] }
  const o = await world(t, { workflows: [spread] })
  const inView = async () => {
    const box = await o.page.locator('.wscroll').boundingBox(), size = await o.page.locator('.wscroll').evaluate(el => [el.clientWidth, el.clientHeight])
    const view = { x: box.x, y: box.y, width: size[0], height: size[1] }
    const all = await o.page.locator('#wfcanvas .wnode, #wfcanvas .wchip').evaluateAll(els => els.map(el => el.getBoundingClientRect().toJSON()))
    const inset = Math.min(...all.flatMap(r => [r.left - view.x, r.top - view.y, view.x + view.width - r.right, view.y + view.height - r.bottom]))
    return { count: all.length, inset }
  }
  assert.ok((await inView()).inset < 0, 'at 100% the workflow does not fit')
  await zoomButton(o, 'Fit').click()
  const fit = await zoomOf(o), shown = await inView()
  assert.ok(fit < 1 && fit >= 0.2, `fits at ${fit}`)
  assert.equal(shown.count, 5, 'three chips and two cards')
  assert.ok(shown.inset >= 50, `a margin of ${shown.inset}px`)
  const barBox = await bar(o).boundingBox(), cards = await o.page.locator('#wfcanvas .wnode, #wfcanvas .wchip').evaluateAll(els => els.map(el => el.getBoundingClientRect().toJSON()))
  cards.forEach(r => assert.ok(!overlap(r, barBox), 'nothing is under the buttons'))
  assert.equal(o.asked.length, 0)

  /* Pressed again, it changes nothing; and a workflow that fits at 100% is shown at 100%, not larger. */
  await zoomButton(o, 'Fit').click()
  assert.equal(await zoomOf(o), fit)
  await o.page.getByRole('button', { name: 'New Workflow' }).click()
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-name'))
  await o.page.keyboard.press('Enter')
  await zoomTo(o, 50)
  await zoomButton(o, 'Fit').click()
  assert.equal(await percent(o), '100%', 'an empty workflow')
  assert.deepEqual(await scrolled(o), [0, 0])
})

test('Fit on a small workflow does not zoom in past 100%', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await zoomTo(o, 50)
  await zoomButton(o, 'Fit').click()
  assert.equal(await percent(o), '100%')
  const shown = await o.page.locator('#wfcanvas .wnode, #wfcanvas .wchip').evaluateAll(els => els.map(el => el.getBoundingClientRect().toJSON()))
  const view = await o.page.locator('.wscroll').boundingBox()
  shown.forEach(r => assert.ok(r.left >= view.x && r.right <= view.x + view.width && r.top >= view.y && r.bottom <= view.y + view.height))
})

test('a pinch, and a scroll with ⌘ or Ctrl held, zoom about the pointer, and a plain scroll scrolls', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const pane = o.page.locator('.wscroll')
  await pane.evaluate(el => { el.scrollLeft = 300; el.scrollTop = 200 })
  const at = { x: 760, y: 470 }
  const under = await canvasAt(o, at)
  await wheelWith(o, 'Control', at, -100)
  const grown = await zoomOf(o)
  assert.equal(grown, 1.35, 'one step of a scroll, heard once however often the page has been drawn')
  near(await canvasAt(o, at), under, 1, 'in with Ctrl')
  await wheelWith(o, 'Meta', at, 100)
  const shrunk = await zoomOf(o)
  assert.ok(shrunk < grown, `zoomed out to ${shrunk}`)
  near(await canvasAt(o, at), under, 1, 'out with ⌘')
  assert.equal(await percent(o), `${Math.round(shrunk * 100)}%`)
  assert.equal(await keptZoom(o), shrunk, 'kept as soon as it is changed')
  /* Past the ends of the range it stops there, and the point still holds. */
  for (let i = 0; i < 4; i++) await wheelWith(o, 'Control', at, -100)
  assert.equal(await zoomOf(o), 1.5)
  near(await canvasAt(o, at), under, 1, 'at the most')

  /* The page's own zoom is stopped for a scroll with the key held, and a scroll without it is left alone. */
  const prevented = init => o.page.locator('#wfcanvas').evaluate((el, init) => el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, cancelable: true, clientX: 700, clientY: 400, deltaY: -1, ...init })), init)
  assert.equal(await prevented({ ctrlKey: true }), false, 'Ctrl: default prevented')
  assert.equal(await prevented({ metaKey: true }), false, 'Meta: default prevented')
  assert.equal(await prevented({}), true, 'a plain scroll is not')
  assert.equal(await o.page.locator('.wpanel').evaluate(el => el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, cancelable: true, ctrlKey: true, deltaY: -1 }))), true, 'nor one outside the pane')

  /* Without the key it scrolls, as it did. */
  await zoomTo(o, 100)
  const was = await scrolled(o)
  await o.page.mouse.move(at.x, at.y)
  await o.page.mouse.wheel(0, 120)
  await o.page.waitForFunction(top => document.querySelector('.wscroll').scrollTop > top, was[1])
  assert.equal(await zoomOf(o), 1)
  assert.equal(o.asked.length, 0)

  /* The pane drawn afresh on coming back to the view is heard too. */
  await o.page.locator('#nav').getByRole('button', { name: 'Sessions' }).click()
  await o.page.locator('#nav').getByRole('button', { name: 'Workflows' }).click()
  await o.card('Implementer').waitFor()
  await wheelWith(o, 'Control', at, -100)
  assert.equal(await zoomOf(o), 1.35)
})

test('a pinch that Safari sends as a gesture zooms about the pointer too', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 300; el.scrollTop = 200 })
  const at = { x: 760, y: 470 }, under = await canvasAt(o, at)
  const gesture = (type, scale) => o.page.locator('#wfcanvas').evaluate((el, [type, scale, at]) => {
    const e = new Event(type, { bubbles: true, cancelable: true })
    Object.assign(e, { scale, clientX: at.x, clientY: at.y })
    el.dispatchEvent(e)
    return e.defaultPrevented
  }, [type, scale, at])
  assert.equal(await gesture('gesturestart', 1), true)
  await gesture('gesturechange', 1.25)
  assert.equal(await percent(o), '125%')
  near(await canvasAt(o, at), under, 1, 'gesture in')
  await gesture('gesturechange', 0.8)
  assert.equal(await percent(o), '80%')
  near(await canvasAt(o, at), under, 1, 'gesture out')
  await gesture('gesturestart', 1)
  await gesture('gesturechange', 1.25)
  assert.equal(await percent(o), '100%', 'a gesture begins at the zoom the canvas has')
})

/* Sends n wheel events of deltaY with Ctrl held to whatever is at a point, as a slow pinch does. */
const pinchBy = (o, at, deltaY, n) => o.page.evaluate(([at, deltaY, n]) => {
  for (let i = 0; i < n; i++) document.elementFromPoint(at.x, at.y).dispatchEvent(new WheelEvent('wheel', { bubbles: true, cancelable: true, ctrlKey: true, clientX: at.x, clientY: at.y, deltaY }))
}, [at, deltaY, n])

test('a slow pinch adds up: a hundred steps too small to show zoom as far as four large ones, about the same point', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await zoomTo(o, 25)
  const at = { x: 760, y: 470 }, under = await canvasAt(o, at)
  await pinchBy(o, at, -2, 100)
  const slow = await zoomOf(o)
  assert.ok(slow > 0.25, `a hundred steps of 2 left the canvas at ${slow}`)
  near(await canvasAt(o, at), under, 1, 'a slow pinch')
  assert.equal(await keptZoom(o), slow, 'what is kept is a whole percent, as it was')
  assert.equal(await percent(o), `${Math.round(slow * 100)}%`)

  await zoomTo(o, 25)
  await pinchBy(o, at, -50, 4)
  const fast = await zoomOf(o)
  assert.ok(Math.abs(slow - fast) <= 0.01, `slow ended at ${slow} and fast at ${fast}`)
  assert.equal(slow, 0.68, 'e to the first, of 25%')

  /* A button, or a pinch going back, starts from what the canvas shows, not from what the pinch had added up to. */
  await zoomTo(o, 25)
  await pinchBy(o, at, -2, 10)
  await zoomButton(o, 'Zoom In').click()
  const stepped = await zoomOf(o)
  await pinchBy(o, at, -2, 1)
  assert.equal(await zoomOf(o), stepped, 'one small step from the button\'s zoom shows nothing')
  await zoomTo(o, 25)
  await pinchBy(o, at, -2, 10)
  await bar(o).getByRole('button', { name: 'Fit' }).click()
  assert.equal(await zoomOf(o), 1)
  await pinchBy(o, at, -2, 1)
  assert.equal(await zoomOf(o), 1.01, 'after Fit, from what Fit left')
  await pinchBy(o, at, -60, 10)
  assert.equal(await zoomOf(o), 1.5)
  await pinchBy(o, at, 60, 1)
  assert.equal(await zoomOf(o), 1.11, 'past the most, a pinch back is heard at once')

  /* The point held is the one under the pointer once the pointer moves, or the pane is scrolled, between steps. */
  await zoomTo(o, 50)
  await pinchBy(o, at, -10, 1)
  const other = { x: 500, y: 300 }, there = await canvasAt(o, other)
  await pinchBy(o, other, -20, 1)
  near(await canvasAt(o, other), there, 1, 'the pointer moved')
  for (const [by, what] of [[[120, 0], 'across'], [[0, 90], 'down']]) {
    await o.page.locator('.wscroll').evaluate((el, [x, y]) => { el.scrollLeft += x; el.scrollTop += y }, by)
    const scrolledTo = await canvasAt(o, other)
    await pinchBy(o, other, -20, 1)
    near(await canvasAt(o, other), scrolledTo, 1, `the pane scrolled ${what}`)
  }
})

test('the point a pinch holds in one workflow is not held in another that is at the same zoom', async t => {
  const other = { ...LOOP, id: 'w2', name: 'Other', entry: 'n1', nodes: LOOP.nodes.map(n => ({ ...n })), edges: LOOP.edges.map(e => ({ ...e })) }
  const o = await world(t, { workflows: [LOOP, other] })
  const at = { x: 760, y: 470 }
  /* The pane cannot scroll down at 25%, so the point held is not the one the pane shows. */
  await zoomTo(o, 25)
  await pinchBy(o, at, -2, 10)
  const left = (await scrolled(o))[0]
  await o.page.getByRole('button', { name: /^Other/ }).click()
  await o.panel.getByLabel('Name', { exact: true }).waitFor()
  await o.page.evaluate(() => { state.wfZoom.w2 = state.wfZoom.w1; render() })
  await o.page.locator('.wscroll').evaluate((el, left) => { el.scrollLeft = left; el.scrollTop = 0 }, left)
  const under = () => o.page.evaluate(at => { const c = document.querySelector('#wfcanvas').getBoundingClientRect(), z = state.wfZoom.w2; return { x: (at.x - c.x) / z, y: (at.y - c.y) / z } }, at)
  const was = await under()
  await pinchBy(o, at, -60, 2)
  near(await under(), was, 1, 'in the other workflow')
})

test('a pinch Safari sends as a hundred small gestures zooms as far as one large one, about the same point', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await zoomTo(o, 25)
  const at = { x: 760, y: 470 }, under = await canvasAt(o, at)
  const gesture = (type, scales) => o.page.evaluate(([type, scales, at]) => {
    for (const scale of scales) document.elementFromPoint(at.x, at.y).dispatchEvent(Object.assign(new Event(type, { bubbles: true, cancelable: true }), { scale, clientX: at.x, clientY: at.y }))
  }, [type, scales, at])
  await gesture('gesturestart', [1])
  await gesture('gesturechange', Array.from({ length: 100 }, (_, i) => Math.exp((i + 1) / 100)))
  const slow = await zoomOf(o)
  assert.equal(slow, 0.68)
  near(await canvasAt(o, at), under, 1, 'a slow gesture')
  await zoomTo(o, 25)
  await gesture('gesturestart', [1])
  await gesture('gesturechange', [Math.E])
  assert.equal(await zoomOf(o), slow)
})

test('each press of a zoom button zooms about the middle of the pane as it is then, and not about where an earlier press began', async t => {
  const o = await world(t, { workflows: [LOOP] })
  /* Out to 25% from 100% at the scroll origin, and in once: the pane has room across to hold the point, if not down. */
  await zoomTo(o, 25)
  const middle = await middleOf(o), under = await canvasAt(o, middle)
  await zoomButton(o, 'Zoom In').click()
  assert.equal(await percent(o), '33%')
  assert.ok(Math.abs((await canvasAt(o, middle)).x - under.x) <= 2, `the middle was at ${under.x} across and is at ${(await canvasAt(o, middle)).x}`)
  /* Where the pane has room both ways, out and in again keep the point, and so do two presses the same way. */
  await zoomTo(o, 100)
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 600; el.scrollTop = 400 })
  const held = await canvasAt(o, middle)
  await zoomButton(o, 'Zoom Out').click()
  const out = await canvasAt(o, middle)
  near(out, held, 2, 'out once')
  await zoomButton(o, 'Zoom Out').click()
  await zoomButton(o, 'Zoom In').click()
  near(await canvasAt(o, middle), out, 3, 'out, and in from there')
})

test('a button pressed right after a pinch, and a pinch right after a button, each begin about the point that is under them then', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const middle = await middleOf(o), at = { x: 760, y: 470 }
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 300; el.scrollTop = 200 })
  /* A pinch, then a button, with the pane scrolled between so the pinch's point is not the middle's. */
  await pinchBy(o, at, -20, 3)
  const was = await canvasAt(o, middle)
  await zoomButton(o, 'Zoom In').click()
  near(await canvasAt(o, middle), was, 2, 'in with the button after a pinch')
  /* A pinch at the middle that the pane could not scroll down to hold, then a button: it zooms about what is under the middle now. */
  await zoomTo(o, 25)
  await pinchBy(o, middle, -2, 30)
  const then = await canvasAt(o, middle)
  await zoomButton(o, 'Zoom In').click()
  near(await canvasAt(o, middle), then, 2, 'in with the button after a pinch at the middle')
  /* A button that lost the point to the edge of the pane, then a pinch at the middle: it holds what is under the middle now. */
  await zoomTo(o, 25)
  const now = await canvasAt(o, middle)
  await pinchBy(o, middle, -60, 1)
  assert.ok(Math.abs((await canvasAt(o, middle)).x - now.x) <= 2, 'a pinch at the middle after the buttons')
})

test('a pause between steps of a scroll with the key held, and Fit, each end a pinch, which a new one begins afresh', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const at = { x: 760, y: 470 }
  await zoomTo(o, 25)
  await pinchBy(o, at, -2, 10)
  /* The pane could not scroll down to hold the point, so what is under the pointer is not what the pinch began on. */
  const now = await canvasAt(o, at)
  await o.page.waitForTimeout(400)
  await pinchBy(o, at, -60, 2)
  near(await canvasAt(o, at), now, 1, 'after a pause')
  await zoomTo(o, 25)
  await pinchBy(o, at, -2, 10)
  await bar(o).getByRole('button', { name: 'Fit' }).click()
  await zoomTo(o, 50)
  const there = await canvasAt(o, at)
  await pinchBy(o, at, -20, 1)
  near(await canvasAt(o, at), there, 1, 'a pinch after Fit and a button')
})

test('a pinch Safari sends, begun just after another, holds the point under the pointer at its start', async t => {
  const o = await world(t, { workflows: [LOOP] })
  const at = { x: 760, y: 470 }
  const gesture = (type, scale) => o.page.evaluate(([type, scale, at]) => document.elementFromPoint(at.x, at.y).dispatchEvent(Object.assign(new Event(type, { bubbles: true, cancelable: true }), { scale, clientX: at.x, clientY: at.y })), [type, scale, at])
  await zoomTo(o, 25)
  await gesture('gesturestart', 1)
  await gesture('gesturechange', 1.1)
  /* The pane could not scroll down to hold the first's point, so it is not what is under the pointer now. */
  const now = await canvasAt(o, at)
  await gesture('gesturestart', 1)
  await gesture('gesturechange', 1.8)
  near(await canvasAt(o, at), now, 1, 'the second gesture')
})

test('the buttons zoom about the middle of the pane', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 500; el.scrollTop = 300 })
  const view = await o.page.locator('.wscroll').evaluate(el => el.getBoundingClientRect().toJSON().x + el.clientWidth / 2), top = await o.page.locator('.wscroll').evaluate(el => el.getBoundingClientRect().y + el.clientHeight / 2)
  const middle = { x: view, y: top }, under = await canvasAt(o, middle)
  await zoomButton(o, 'Zoom In').click()
  near(await canvasAt(o, middle), under, 1, 'in')
  await zoomButton(o, 'Zoom Out').click()
  await zoomButton(o, 'Zoom Out').click()
  near(await canvasAt(o, middle), under, 1, 'out')
})

test('dragging empty canvas pans it after four pixels and leaves what is selected, and a click there still clears it', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.card('Implementer').click()
  await o.panel.getByLabel('Label', { exact: true }).waitFor()
  const canvas = o.page.locator('#wfcanvas'), c = await canvas.boundingBox(), from = { x: c.x + 300, y: c.y + 600 }
  await o.page.mouse.move(from.x, from.y)
  await o.page.mouse.down()
  await o.page.mouse.move(from.x - 3, from.y - 2)
  assert.deepEqual(await scrolled(o), [0, 0], 'not before it has moved past four pixels')
  assert.equal(await canvas.evaluate(el => el.classList.contains('panning')), false)
  await o.page.mouse.move(from.x - 150, from.y - 90, { steps: 6 })
  assert.deepEqual(await scrolled(o), [150, 90])
  assert.equal(await canvas.evaluate(el => el.classList.contains('panning')), true)
  await o.page.mouse.up()
  assert.equal(await canvas.evaluate(el => el.classList.contains('panning')), false)
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).count(), 1, 'a pan leaves the selection')
  assert.equal(await o.page.locator('#wfcanvas .wnode.sel b').textContent(), 'Implementer')
  /* Up the other way, and past what there is to scroll to, it stops at the edge. */
  await o.page.mouse.move(from.x, from.y)
  await o.page.mouse.down()
  await o.page.mouse.move(from.x + 400, from.y + 400, { steps: 4 })
  await o.page.mouse.up()
  assert.deepEqual(await scrolled(o), [0, 0])
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).count(), 1)

  /* A click that does not move clears it, as it did. */
  await o.page.mouse.click(from.x, from.y)
  await o.panel.getByRole('button', { name: 'Add Node' }).waitFor()
  assert.equal(await o.page.locator('#wfcanvas .wnode.sel').count(), 0)
  assert.equal(o.asked.length, 0, 'a pan saves nothing')
})

test('a press on a card or a chip moves or selects it and does not pan', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 200; el.scrollTop = 100 })
  const chip = await centre(o.chip('Request review'))
  await o.drag(chip, { x: chip.x - 100, y: chip.y - 50 })
  assert.deepEqual(await scrolled(o), [200, 100])
  const card = await centre(o.card('Reviewer'))
  await o.drag(card, { x: card.x + 40, y: card.y + 120 })
  await o.settled()
  assert.deepEqual(await scrolled(o), [200, 100])
  assert.deepEqual([o.sent().nodes[1].x, o.sent().nodes[1].y], [620, 320])
})

test('Escape ends a pan, which leaves the selection, and the pane stays where it was left', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.card('Reviewer').click()
  const c = await o.page.locator('#wfcanvas').boundingBox(), from = { x: c.x + 300, y: c.y + 600 }
  await o.page.mouse.move(from.x, from.y)
  await o.page.mouse.down()
  await o.page.mouse.move(from.x - 100, from.y - 60, { steps: 4 })
  assert.deepEqual(await scrolled(o), [100, 60])
  await o.page.keyboard.press('Escape')
  assert.equal(await o.page.locator('#wfcanvas.panning').count(), 0)
  await o.page.mouse.move(from.x - 250, from.y - 160, { steps: 4 })
  assert.deepEqual(await scrolled(o), [100, 60], 'no longer following the pointer')
  await o.page.mouse.up()
  assert.equal(await o.page.locator('#wfcanvas .wnode.sel b').textContent(), 'Reviewer', 'Escape ended the pan, not the selection')
  assert.equal(await o.panel.getByLabel('Label', { exact: true }).inputValue(), 'Reviewer')
  /* With no pan, it clears the selection as it did. */
  await o.page.keyboard.press('Escape')
  await o.panel.getByRole('button', { name: 'Add Node' }).waitFor()
})

test('a node added is put where the pane shows, at any zoom and scroll', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await zoomTo(o, 50)
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 900; el.scrollTop = 300 })
  const [left, top] = await scrolled(o)
  await o.panel.getByRole('button', { name: 'Add Node' }).click()
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-label'))
  await o.settled()
  const made = o.sent().nodes[2], view = await o.page.locator('.wscroll').boundingBox(), b = await o.card('Node 3').boundingBox()
  assert.ok(Number.isInteger(made.x) && Number.isInteger(made.y))
  assert.deepEqual([left, top], [900, 300])
  assert.ok(made.x >= 1800 && made.y >= 600, `at ${made.x}, ${made.y}, in sight of a pane scrolled to 1800, 600`)
  assert.ok(b.x >= view.x && b.y >= view.y && b.x + b.width <= view.x + view.width && b.y + b.height <= view.y + view.height, 'the card is in the pane')
})

test('the scroll of the pane across and down survives the page being drawn again and a change of zoom\'s anchor', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 640; el.scrollTop = 420 })
  o.saved('w1').nodes[0].label = 'Builder'
  await o.publish()
  await o.card('Builder').waitFor()
  assert.deepEqual(await scrolled(o), [640, 420])
  await o.page.evaluate(() => { toast('Hello'); render() })
  assert.deepEqual(await scrolled(o), [640, 420])
})

test('zoom and pan work on a run\'s canvas, which is otherwise as it was, and save nothing', async t => {
  const o = await runWorld(t, [RUN('r1')])
  await openRun(o)
  assert.equal(await o.page.locator('#wfcanvas .whandle').count(), 0)
  await zoomButton(o, 'Zoom Out').click()
  await zoomButton(o, 'Zoom Out').click()
  assert.equal(await percent(o), '67%')
  assert.ok(Math.abs((await o.card('Reviewer').boundingBox()).width - 196 * 0.67) < 0.01)
  const at = { x: 700, y: 400 }
  await o.page.locator('.wscroll').evaluate(el => { el.scrollLeft = 200; el.scrollTop = 300 })
  const under = await canvasAt(o, at)
  await wheelWith(o, 'Control', at, -100)
  assert.ok(await zoomOf(o) > 0.67)
  near(await canvasAt(o, at), under, 1, 'a run')
  const c = await o.page.locator('#wfcanvas').boundingBox(), from = { x: c.x + 600, y: c.y + 700 }, was = await scrolled(o)
  await o.drag(from, { x: from.x - 80, y: from.y - 50 })
  const now = await scrolled(o)
  assert.deepEqual([now[0] - was[0], now[1] - was[1]], [80, 50])
  assert.equal(await o.page.locator('#wfcanvas.run').count(), 1)
  assert.equal(o.asked.length, 0)
  assert.equal(o.runAsked.length, 0)
  assert.equal(await o.panel.locator('input, select').count(), 0)
  await zoomButton(o, 'Fit').click()
  assert.equal(await o.page.locator('#wfcanvas .wnode').count(), 2)
  assert.equal(o.asked.length, 0)
  assert.equal(o.runAsked.length, 0)
})

/* Arrange. */
const flow = (nodes, edges, entry = nodes[0].id) => ({ id: 'w1', name: 'Arranged', about: '', entry, opening: '', ceiling: 0, nodes, edges })
const arrangeButton = o => bar(o).getByRole('button', { name: 'Arrange' })
/* Every card and chip as the canvas has it, in the canvas's own units whatever the zoom, by the card's id or the chip's edge. */
const placed = o => o.page.evaluate(() => {
  const c = document.querySelector('#wfcanvas').getBoundingClientRect(), z = state.wfZoom[state.wfSel] || 1, out = { cards: {}, chips: {} }
  const box = el => { const r = el.getBoundingClientRect(); return { x: (r.left - c.left) / z, y: (r.top - c.top) / z, width: r.width / z, height: r.height / z } }
  for (const el of document.querySelectorAll('#wfcanvas .wnode')) out.cards[el.id.slice(4)] = box(el)
  for (const el of document.querySelectorAll('#wfcanvas .wchip')) out.chips[el.id.slice(4)] = box(el)
  return out
})
/* Presses Arrange and waits for what it saved to be in. */
async function arrange(o) {
  await arrangeButton(o).click()
  await o.toast.getByRole('button', { name: 'Undo' }).waitFor()
  await o.settled()
}
/* No card over another, no chip over a card or another chip, and all inside the canvas. */
function assertClear(p, what = '') {
  const cards = Object.entries(p.cards), chips = Object.entries(p.chips)
  cards.forEach(([a, ra], i) => {
    cards.slice(i + 1).forEach(([b, rb]) => assert.ok(!overlap(ra, rb), `${what} the cards ${a} and ${b} are apart`))
    chips.forEach(([e, rc]) => assert.ok(!overlap(ra, rc), `${what} the chip of ${e} is clear of the card ${a}`))
  })
  chips.forEach(([a, ra], i) => chips.slice(i + 1).forEach(([b, rb]) => assert.ok(!overlap(ra, rb), `${what} the chips of ${a} and ${b} are apart`)))
  for (const [id, r] of [...cards, ...chips]) assert.ok(r.x >= 0 && r.y >= 0 && r.x + r.width <= 4000 && r.y + r.height <= 2400, `${what} ${id} is on the canvas`)
}
const leftmost = (p, id) => Math.min(...Object.values(p.cards).map(r => r.x)) === p.cards[id].x
const DEEP = flow([node('s', 'Splitter', 'p1', 100, 500), node('c', 'Correctness', 'p1', 600, 700), node('x', 'Security', 'p2', 600, 100), node('t', 'Tests', 'p1', 600, 400), node('a', 'Aggregator', 'p1', 200, 900, true)],
  ['c', 'x', 't'].flatMap(r => [edge(`s${r}`, 's', r, 'h3'), edge(`${r}a`, r, 'a', 'h4')]))
const positions = o => o.page.evaluate(() => Object.fromEntries(workflows()[0].nodes.map(n => [n.id, [n.x, n.y]])))

test('Arrange puts the implement and review loop left to right from the entry with room for its labels, in one save, and shows it', async t => {
  const o = await world(t, { workflows: [LOOP] })
  await arrange(o)
  const p = await placed(o), now = await positions(o)
  assertClear(p)
  assert.ok(leftmost(p, 'n1'), 'the entry is leftmost')
  assert.equal(p.cards.n1.y, p.cards.n2.y, 'in one row')
  const apart = p.cards.n2.x - (p.cards.n1.x + p.cards.n1.width), widest = Math.max(p.chips.e1.width, p.chips.e2.width)
  assert.ok(apart >= widest + 24, 'a column is as far from the last as its widest label needs')
  assert.ok(apart >= widest + 60, 'and as much further as there is room for')
  assert.equal(o.asked.length, 1, 'one change, one save')
  assert.deepEqual(shape(o.sent()), shape(LOOP))
  assert.deepEqual(o.sent().nodes.map(n => [n.x, n.y]), [now.n1, now.n2])
  assert.ok(o.sent().nodes.every(n => Number.isInteger(n.x) && Number.isInteger(n.y)))
  /* The canvas then shows the result, at no more than 100%. */
  const view = await o.page.locator('.wscroll').evaluate(el => ({ ...el.getBoundingClientRect().toJSON(), width: el.clientWidth, height: el.clientHeight }))
  for (const r of await o.page.locator('#wfcanvas .wnode, #wfcanvas .wchip').evaluateAll(all => all.map(el => el.getBoundingClientRect().toJSON()))) {
    assert.ok(r.left >= view.x && r.right <= view.x + view.width && r.top >= view.y && r.bottom <= view.y + view.height, 'in the pane')
  }
  assert.ok(await zoomOf(o) <= 1)
})

test('Arrange puts the deep review with a separate aggregator in three columns, the reviewers in the order they had, and no label over a card', async t => {
  const o = await world(t, { workflows: [DEEP] })
  await arrange(o)
  const p = await placed(o)
  assertClear(p)
  assert.ok(leftmost(p, 's'), 'the entry is leftmost')
  const c = p.cards
  assert.equal(c.x.x, c.t.x); assert.equal(c.t.x, c.c.x)
  assert.ok(c.s.x + c.s.width < c.x.x && c.x.x + c.x.width < c.a.x, 'splitter, reviewers, aggregator')
  assert.ok(c.x.y < c.t.y && c.t.y < c.c.y, 'the reviewers keep the order they had, top to bottom')
  assert.ok(Math.abs((c.s.y + 36) - (c.t.y + 36)) <= 1 && Math.abs(c.a.y - c.s.y) <= 1, 'the one at each end is level with the middle one')
  assert.equal(o.asked.length, 1)
  assert.deepEqual(shape(o.sent()), shape(DEEP))
})

test('Arrange on the deep review built from nothing with the pointer leaves no card over another or label over a card', async t => {
  const o = await world(t)
  await newWorkflow(o, 'Deep Review')
  for (const label of ['Splitter', ...REVIEWERS, 'Aggregator']) await addNodeByPointer(o, label, label === 'Security' ? 'p2' : 'p1')
  for (const r of REVIEWERS) {
    await linkByPointer(o, 'Splitter', r)
    await setEdgeByPointer(o, { handoff: 'h3' })
    await linkByPointer(o, r, 'Aggregator')
    await setEdgeByPointer(o, { handoff: 'h4' })
  }
  await o.card('Aggregator').click()
  await o.panel.getByRole('group', { name: 'Gathers' }).getByRole('button', { name: 'On' }).click()
  await o.settled()
  const before = shape(o.sent())
  await arrange(o)
  const p = await placed(o)
  assertClear(p)
  assert.ok(leftmost(p, o.sent().entry), 'the entry is leftmost')
  assert.deepEqual(shape(o.sent()), before)
  const x = label => o.card(label).evaluate(c => c.offsetLeft)
  assert.ok(await x('Splitter') < await x('Correctness') && await x('Correctness') === await x('Tests') && await x('Tests') < await x('Aggregator'))
})

test('a node is in the column of the longest way to it from the entry, and an edge that closes a loop is set aside', async t => {
  /* a to b to c to b again, and c on to d; and a longer way to d from a than the short one. */
  const o = await world(t, { workflows: [flow([node('d', 'D', 'p1', 100, 100), node('c', 'C', 'p1', 300, 700), node('b', 'B', 'p1', 900, 300), node('a', 'A', 'p1', 1500, 900)],
    [edge('ab', 'a', 'b', 'h1'), edge('bc', 'b', 'c', 'h1'), edge('cb', 'c', 'b', 'h2'), edge('cd', 'c', 'd', 'h1'), edge('ad', 'a', 'd', 'h2')], 'a')] })
  await arrange(o)
  const p = await placed(o), x = id => p.cards[id].x
  assert.ok(x('a') < x('b') && x('b') < x('c') && x('c') < x('d'), 'by the longest way, a to b to c to d, and not by the short one a to d')
  assertClear(p)
  assert.ok(leftmost(p, 'a'))
  /* An edge back to the entry from further on does not make the entry a later column, and its label, which is in the
     middle of the way back, is not over a card in between: the card is moved off the line. */
  for (const names of ['abc', 'abcd']) {
    const ids = [...names], loop = ids.slice(1).map((id, i) => edge(`${ids[i]}${id}`, ids[i], id, 'h1')).concat(ids.slice(2).map(id => edge(`${id}a`, id, 'a', 'h2')))
    const back = await world(t, { workflows: [flow(ids.map((id, i) => node(id, id.toUpperCase(), 'p1', 100 * (ids.length - i), 100 * i)), loop, 'a')] })
    await arrange(back)
    const q = await placed(back)
    assertClear(q, names)
    ids.slice(1).forEach((id, i) => assert.ok(q.cards[ids[i]].x < q.cards[id].x, `${ids[i]} before ${id}`))
    assert.ok(leftmost(q, 'a'))
  }
})

test('the nodes of a column are ordered to cross fewer edges, and keep their order top to bottom, and then by id, where that crosses no more', async t => {
  /* x above y, but q above p while x leads to p and y to q: crossed. */
  const o = await world(t, { workflows: [flow([node('e', 'Entry', 'p1', 100, 400), node('x', 'X', 'p1', 600, 100), node('y', 'Y', 'p1', 600, 600), node('q', 'Q', 'p1', 1200, 100), node('p', 'P', 'p1', 1200, 600),
    node('b2', 'B2', 'p1', 1800, 300), node('a2', 'A2', 'p1', 1800, 300), node('b1', 'B1', 'p1', 1800, 900)],
  [edge('ex', 'e', 'x', 'h1'), edge('ey', 'e', 'y', 'h1'), edge('xp', 'x', 'p', 'h1'), edge('yq', 'y', 'q', 'h1'),
    edge('pb', 'p', 'b1', 'h1'), edge('pa', 'p', 'a2', 'h1'), edge('pc', 'p', 'b2', 'h1')], 'e')] })
  await arrange(o)
  const p = await placed(o), y = id => p.cards[id].y
  assert.ok(y('x') < y('y') && y('p') < y('q'), 'p follows x, and q follows y')
  /* a2 and b2 were at the same height, and go in order of id; b1 was below them. */
  assert.ok(y('a2') < y('b2') && y('b2') < y('b1'), 'by where they were, then by id')
  assertClear(p)
})

/* The ids of each column, left to right, each top to bottom. */
const columnsOf = p => {
  const cols = {}
  for (const [id, r] of Object.entries(p.cards)) (cols[Math.round(r.x)] ||= []).push([r.y, id])
  return Object.keys(cols).sort((a, b) => a - b).map(x => cols[x].sort((a, b) => a[0] - b[0]).map(([, id]) => id))
}
/* A workflow of nodes n0 and on, at the heights given, with an edge for each pair of ids. */
const web = (heights, pairs) => flow(heights.map((y, i) => node(`n${i}`, `N${i}`, 'p1', 100 + i * 40, y)), pairs.map(([a, b]) => edge(`e${a}_${b}`, `n${a}`, `n${b}`, 'h1')), 'n0')

test('a column is ordered by what it leads to as well as by what leads to it, and by the order of fewest crossings the sweeps found', async t => {
  /* n1 and n2 are level and both follow n0, and n2 leads to n4 as well, which n0 leads to over the head of both. */
  const little = await world(t, { workflows: [web([0, 900, 900, 300, 400], [[0, 1], [0, 2], [0, 4], [1, 3], [2, 3], [2, 4]])] })
  await arrange(little)
  assert.deepEqual(columnsOf(await placed(little)), [['n0'], ['n2', 'n1'], ['n4', 'n3']])

  /* Ten nodes and eighteen edges, of which n3 is led to by none. */
  const many = await world(t, { workflows: [web([900, 700, 500, 700, 300, 500, 500, 500, 100, 900],
    [[0, 1], [0, 2], [0, 6], [0, 7], [0, 9], [1, 4], [1, 5], [1, 7], [2, 4], [2, 6], [2, 7], [2, 8], [3, 5], [3, 8], [4, 6], [4, 7], [5, 6], [5, 7]])] })
  await arrange(many)
  assert.deepEqual(columnsOf(await placed(many)), [['n0', 'n3'], ['n9', 'n2', 'n1'], ['n8', 'n4', 'n5'], ['n6', 'n7']])

  /* Crossing nothing takes the place held for the edge from n0 to n4 being level with where it ends, and one crossing is left with it at the top or the bottom. */
  const level = await world(t, { workflows: [web([800, 100, 700, 300, 400, 400], [[0, 4], [3, 4], [4, 1], [0, 2], [3, 2], [3, 1], [0, 3]])] })
  await arrange(level)
  assert.deepEqual(columnsOf(await placed(level)), [['n0', 'n5'], ['n3'], ['n4', 'n2'], ['n1']])
})

/* Small workflows from a seed: a spine of nodes from the entry with edges that skip ahead, go back and return, loops on a
   node, ends, and nodes the entry does not lead to. */
function smallFlows(seed, count) {
  let s = seed
  const next = n => { s = (Math.imul(s, 1664525) + 1013904223) >>> 0; return Math.floor((s / 2 ** 32) * n) }
  return Array.from({ length: count }, (_, g) => {
    const size = 4 + next(4), ends = next(3) === 0 ? 1 + next(2) : 0, live = size - ends, spine = Math.max(2, live - next(2))
    const nodes = Array.from({ length: size }, (_, i) => ({ id: `n${i}`, label: `N${i}`, profile: i < live ? 'p1' : '', gather: false, ...(i >= live ? { end: i % 2 ? 'failure' : 'success' } : {}), x: 100 + i * 40, y: 100 + 50 * next(17) }))
    const edges = [], seen = new Set()
    const link = (a, b) => {
      if (a >= live || seen.has(`${a}>${b}`)) return
      seen.add(`${a}>${b}`)
      edges.push({ id: `e${edges.length + 1}`, from: `n${a}`, to: `n${b}`, handoff: 'h1', when: '', limit: 1, then: 'ask' })
    }
    for (let i = 0; i + 1 < spine; i++) link(i, i + 1)
    for (let i = 0; i + 2 < spine; i++) if (next(2)) link(i, i + 2 + next(Math.min(2, spine - i - 2)))
    for (let k = next(3); k > 0; k--) { const b = next(spine - 1); link(b + 1 + next(spine - b - 1), b) }
    for (let k = next(3); k > 0; k--) { const e = edges[next(edges.length)]; if (e) link(+e.to.slice(1), +e.from.slice(1)) }
    if (next(3) === 0) { const a = next(live); link(a, a) }
    for (let e = live; e < size; e++) for (let a = 0; a < live; a++) if (next(3) === 0) link(a, e)
    for (let k = next(3); k > 0; k--) link(next(live), next(size))
    return { id: `g${g}`, name: `Graph ${String(g).padStart(2, '0')}`, about: '', entry: 'n0', opening: '', ceiling: 0, nodes, edges }
  })
}

test('Arrange on what it has arranged moves nothing and sends nothing however often it is pressed, where edges skip columns and go back', async t => {
  /* Pressed again, the layout of the first was another, and a third time the first. The sweeps on the others go round a ring
     of orders, of which the one with fewest crossings is taken, and the lower where they cross as few. */
  for (const [flow, columns] of [
    [web([800, 100, 800, 700, 200], [[4, 2], [3, 0], [3, 4], [0, 1], [2, 3], [3, 1], [0, 2], [2, 1]])],
    [web([600, 600, 300, 800, 700, 500], [[4, 0], [2, 0], [2, 4], [0, 1], [0, 3], [4, 2], [3, 2], [1, 4], [1, 5]]), [['n0'], ['n1', 'n3'], ['n5', 'n4'], ['n2']]],
    [web([900, 200, 800, 900, 700, 700, 800], [[2, 1], [5, 1], [3, 2], [2, 5], [3, 4], [1, 5], [5, 3], [3, 0], [0, 5]]), [['n0', 'n6'], ['n5'], ['n3'], ['n2', 'n4'], ['n1']]],
    [web([200, 200, 700, 700, 800, 800, 700, 100], [[3, 5], [6, 1], [0, 5], [4, 6], [5, 7], [1, 4], [4, 0], [1, 3], [7, 6], [7, 2]]), [['n0'], ['n5'], ['n7'], ['n6', 'n2'], ['n1'], ['n4', 'n3']]]]) {
    const o = await world(t, { workflows: [flow] })
    await arrange(o)
    const arranged = await positions(o)
    if (columns) assert.deepEqual(columnsOf(await placed(o)), columns)
    for (let i = 0; i < 3; i++) {
      await arrangeButton(o).click()
      await o.toast.getByText('The nodes are arranged already').waitFor()
      await o.settled()
      assert.equal(o.asked.length, 1, `press ${i + 2} sent nothing`)
      assert.deepEqual(await positions(o), arranged, `press ${i + 2} moved nothing`)
    }
  }
})

test('Arrange, pressed twice, moves nothing the second time and sends nothing, and leaves no label over a card, on forty small workflows from a seed', async t => {
  const flows = smallFlows(1, 40)
  const o = await world(t, { workflows: flows })
  const at = id => o.page.evaluate(id => Object.fromEntries(workflowOf(id).nodes.map(n => [n.id, [n.x, n.y]])), id)
  const unstable = []
  for (const w of flows) {
    await o.page.locator('.kbnav button', { hasText: w.name }).click()
    await o.page.waitForFunction(id => state.wfSel === id, w.id)
    await arrangeButton(o).click()
    await o.settled()
    if (await o.toast.getByText(/do not fit|could not find/).count()) { unstable.push(`${w.name} (not arranged)`); continue }
    clearOfLabels(await placed(o), w.name)
    const arranged = await at(w.id), sent = o.asked.length
    await arrangeButton(o).click()
    const said = await o.toast.getByText('The nodes are arranged already').count()
    await o.settled()
    if (!said || o.asked.length !== sent || JSON.stringify(await at(w.id)) !== JSON.stringify(arranged)) unstable.push(w.name)
  }
  assert.deepEqual(unstable, [])
})

test('a row leaves room for the loops of the node below it, and the top row for its own', async t => {
  const o = await world(t, { workflows: [flow([node('a', 'A', 'p1', 100, 40), node('b1', 'B1', 'p1', 700, 100), node('b2', 'B2', 'p1', 700, 160), node('c', 'C', 'p1', 1300, 100)],
    [edge('ab1', 'a', 'b1', 'h1'), edge('ab2', 'a', 'b2', 'h1'), edge('b1c', 'b1', 'c', 'h1'), edge('b2c', 'b2', 'c', 'h1'),
      edge('al1', 'a', 'a', 'h1'), edge('al2', 'a', 'a', 'h2', { limit: 4 }), edge('bl1', 'b2', 'b2', 'h1'), edge('bl2', 'b2', 'b2', 'h2'), edge('bl3', 'b2', 'b2', 'h1', { limit: 5 })], 'a')] })
  await arrange(o)
  const p = await placed(o)
  assertClear(p)
  assert.ok(p.cards.b2.y - (p.cards.b1.y + p.cards.b1.height) >= 21 + 30 * 3, 'room above b2 for its three loops')
  assert.ok(Math.min(...['al1', 'al2'].map(e => p.chips[e].y)) >= 0, 'the first node\'s loops are on the canvas')
  assert.ok(p.cards.a.y - Math.min(...['al1', 'al2'].map(e => p.chips[e].y)) >= 40, 'and above it')

  /* Where it is alone in the row at the top, the row is moved down for them. */
  const top = await world(t, { workflows: [flow([node('a', 'A', 'p1', 100, 40), node('b', 'B', 'p1', 700, 40)], [edge('ab', 'a', 'b', 'h1'), edge('l1', 'a', 'a', 'h1'), edge('l2', 'a', 'a', 'h2'), edge('l3', 'a', 'a', 'h1', { limit: 4 })], 'a')] })
  await arrange(top)
  const q = await placed(top)
  assertClear(q, 'top')
  assert.ok(q.cards.a.y >= 21 + 30 * 3, `at ${q.cards.a.y}, with room above for three loops`)
})

test('nodes the entry does not lead to go in a row below, in the order of where they were', async t => {
  const o = await world(t, { workflows: [{ ...LOOP, nodes: [...LOOP.nodes, node('n3', 'Orphan Two', 'p1', 1500, 100), node('n4', 'Orphan One', 'p1', 200, 900)], edges: [...LOOP.edges, edge('e3', 'n4', 'n2', 'h1'), edge('e4', 'n4', 'n4', 'h2'), edge('e5', 'n4', 'n4', 'h1'), edge('e6', 'n4', 'n4', 'h2', { limit: 4 })] }] })
  await arrange(o)
  const p = await placed(o), c = p.cards
  assertClear(p)
  assert.equal(c.n3.y, c.n4.y, 'in one row')
  assert.ok(c.n3.y > c.n1.y + c.n1.height + 40, 'below the rest')
  assert.ok(c.n4.x < c.n3.x, 'in the order they were in, left to right')
  assert.ok(leftmost(p, 'n1') || c.n1.x === c.n4.x, 'the entry is leftmost')
  assert.equal(c.n4.x, c.n1.x)
})

/* No label over any card, and no card over another. */
const clearOfLabels = (p, what = '') => {
  const cards = Object.entries(p.cards)
  for (const [e, rc] of Object.entries(p.chips)) for (const [id, rd] of cards) assert.ok(!overlap(rc, rd), `${what} the label of ${e} is over the card ${id}`)
  cards.forEach(([a, ra], i) => cards.slice(i + 1).forEach(([b, rb]) => assert.ok(!overlap(ra, rb), `${what} the cards ${a} and ${b} are apart`)))
}
/* An entry and the node it leads to, and nodes the entry does not lead to, with the edges among them. */
const unreached = (names, pairs, heights = names.map(() => 800)) => flow([node('e', 'Entry', 'p1', 100, 100), node('f', 'Next', 'p1', 500, 100), ...names.map((id, i) => node(id, id.toUpperCase(), 'p1', 100 + 400 * i, heights[i]))],
  [edge('ef', 'e', 'f', 'h1'), ...pairs.map(([a, b, more], i) => edge(`${a}${b}${i}`, a, b, 'h2', more))], 'e')

test('in the row of nodes the entry does not lead to, nodes joined are beside each other where they can be, and a label is never over a card between', async t => {
  /* a to c, with b between them where they were. */
  const o = await world(t, { workflows: [unreached(['a', 'b', 'c'], [['a', 'c']])] })
  await arrange(o)
  const p = await placed(o)
  clearOfLabels(p)
  assertClear(p)
  const row = ['a', 'b', 'c'].sort((x, y) => p.cards[x].x - p.cards[y].x)
  assert.deepEqual(row, ['a', 'c', 'b'], 'c moved beside a, and b, joined to none, stays after them')
  assert.equal(new Set(row.map(id => p.cards[id].y)).size, 1, 'in one row')

  /* Where they cannot all be beside each other, the one that is not is set lower, so that its label is clear of the cards between. */
  for (const [names, pairs] of [[['a', 'b', 'c'], [['a', 'b'], ['b', 'c'], ['a', 'c']]], [['a', 'b', 'c', 'd'], [['b', 'a'], ['b', 'c'], ['b', 'd']]], [['a', 'b', 'c', 'd', 'g'], [['a', 'c'], ['b', 'd'], ['c', 'g'], ['a', 'g'], ['b', 'g']]],
    /* Four labels between a and c, which fan apart, with b between. */
    [['a', 'b', 'c'], [['a', 'b', { handoff: 'h1', when: 'ph1', limit: 3 }], ['c', 'a', { handoff: 'h3', when: 'ph2' }], ['c', 'a', { handoff: '', when: 'ph1', limit: 3 }], ['c', 'a', { handoff: 'h1', limit: 3 }], ['a', 'c', { handoff: 'h3', when: 'ph1', limit: 3 }]]],
    [['l4', 'l2', 'l3', 'l0', 'l1'], [['l4', 'l1'], ['l3', 'l1'], ['l3', 'l0'], ['l0', 'l3'], ['l4', 'l2'], ['l2', 'l3'], ['l3', 'l4']]]]) {
    const w = await world(t, { workflows: [unreached(names, pairs)] })
    await arrange(w)
    const q = await placed(w)
    clearOfLabels(q, names.join(''))
    assertClear(q, names.join(''))
    assert.ok(new Set(names.map(id => q.cards[id].y)).size > 1, `${names.join('')}: some are lower`)
  }
})

test('the wide labels of loops on a card set lower rise into the gap above it, clear of the cards there', async t => {
  const o = await world(t, { workflows: [unreached(['a', 'b', 'c'], [['a', 'b'], ['a', 'c'], ['c', 'c', { handoff: 'hw' }], ['c', 'c', { handoff: 'hw', limit: 2 }], ['c', 'c', { handoff: 'hw', limit: 3 }]])] })
  o.data.knowledge.handoffs.push({ id: 'hw', name: 'A handoff with a name as long as a label can be and then some', text: '{{response}}' })
  await o.publish()
  await arrange(o)
  const p = await placed(o)
  assert.ok(Math.max(...Object.values(p.chips).map(r => r.width)) > 300, 'wide labels')
  assert.ok(p.cards.c.y > p.cards.b.y + p.cards.b.height, 'c is set lower')
  clearOfLabels(p)
})

test('nine nodes the entry does not lead to, all joined to each other, are set lower than the canvas has room for, and so none is moved', async t => {
  const names = ['a', 'b', 'c', 'd', 'g', 'h', 'i', 'j', 'k'], o = await world(t, { workflows: [unreached(names, names.flatMap((a, i) => names.slice(i + 1).map(b => [a, b])))] })
  const before = await positions(o)
  await arrangeButton(o).click()
  await o.toast.getByText('The nodes do not fit the canvas, so none was moved').waitFor()
  assert.deepEqual(await positions(o), before)
  assert.equal(o.asked.length, 0)
})

test('the label of an edge from a node the entry does not lead to, back to the entry, is not over a card in the row', async t => {
  const o = await world(t, { workflows: [unreached(['a', 'b', 'c'], [['b', 'a'], ['a', 'c'], ['c', 'e']])] })
  await arrange(o)
  const p = await placed(o)
  clearOfLabels(p)
  assertClear(p)
  /* A chain of edges among eight cards, the last of them to the entry, whose labels are partly over cards and not by their middles. */
  const chain = await world(t, { workflows: [flow([60, 228, 228, 361, 228, 228, 228, 388].map((y, i) => node(`n${i}`, `N${i}`, 'p1', 100 + i * 40, y)), [edge('e70', 'n7', 'n0', 'h1'), edge('e27', 'n2', 'n7', 'h2'), edge('e52', 'n5', 'n2', 'h2')], 'n0')] })
  await arrange(chain)
  clearOfLabels(await placed(chain), 'chain')
  /* Four cards with loops and edges back to the first, where a card moved down has nowhere to go, and is moved up. */
  const back = await world(t, { workflows: [flow([450, 900, 400, 200].map((y, i) => node(`n${i}`, `N${i}`, 'p1', 100 + i * 40, y)),
    [[3, 0], [1, 2], [0, 0], [1, 1], [1, 0], [3, 0], [0, 2], [0, 0], [3, 0]].map(([a, b], i) => edge(`e${a}${b}${i}`, `n${a}`, `n${b}`, 'h1')), 'n0')] })
  await arrange(back)
  clearOfLabels(await placed(back), 'back')
})

test('a card a label is over is moved clear of it, down where the canvas has room and else up, and the row below is put down for it', async t => {
  const o = await world(t, { workflows: [LOOP] })
  /* The label of the edge from u to v is over m, which is between them, in columns of their own. The row below is r, where there is one. */
  const clear = (y, { row, column = [], slope = 0 } = {}) => o.page.evaluate(([y, row, column, slope]) => {
    const card = (id, x, y) => ({ id, label: id, profile: 'p1', gather: false, x, y })
    const w = { id: 'wx', entry: 'u', nodes: [card('u', 100, y), card('m', 500, y), card('v', 900, y + slope), ...column.map(([id, at]) => card(id, 500, at)), ...(row ? [card('r', 100, row)] : [])], edges: [{ id: 'uv', from: 'u', to: 'v', handoff: 'h1', when: '', limit: 1, then: 'ask' }] }
    wfFont()
    const out = wfClear(w, { uv: wfChipWide(w.edges[0], w, null, []) }, Object.fromEntries(w.nodes.map(n => [n.id, { x: n.x, y: n.y }])), [['u'], ['m', ...column.map(c => c[0])].sort((a, b) => w.nodes.find(n => n.id === a).y - w.nodes.find(n => n.id === b).y), ['v']], () => 0)
    return out && Object.fromEntries(Object.entries(out).map(([id, p]) => [id, p.y]))
  }, [y, row, column, slope])
  /* The label is 22 high and centred on the middle of the cards, 36 down, and 6 is left clear. */
  assert.equal((await clear(1000)).m, 1053, 'down')
  assert.equal((await clear(2300)).m, 2247, 'up where down is past the bottom of the canvas')
  assert.equal((await clear(20)).m, 73, 'down where up is past the top')
  /* With the card the label's edge ends at lower, the label is half a unit off a whole number. */
  assert.equal((await clear(1000, { slope: 57 })).m, 1082, 'down to a whole number past the label')
  assert.equal((await clear(2260, { slope: 47 })).m, 2230, 'and up to one clear of it')
  const pushed = await clear(1000, { row: 1100 })
  assert.deepEqual([pushed.m, pushed.r], [1053, 1149], 'the row below is put down to be 24 clear')
  const held = await clear(2200, { row: 2320 })
  assert.deepEqual([held.m, held.r], [2147, 2320], 'and up where that puts it past the bottom of the canvas')
  /* A column of twenty-five cards, apart by the least, from the top of the canvas to the bottom, where none can be moved. */
  assert.equal(await clear(968, { column: Array.from({ length: 24 }, (_, i) => [`c${i}`, 8 + 96 * (i < 10 ? i : i + 1)]) }), null, 'a column with no room')
})

/* A workflow from the heights of its nodes n0 and on, which are in a row a little apart, and its edges, each from one to
   another by which of the handoffs h1 to h4. */
const tangle = (heights, edges) => flow(heights.map((y, i) => node(`n${i}`, `N${i}`, 'p1', 100 + i * 40, y)), edges.map(([a, b, h], i) => edge(`e${i}`, `n${a}`, `n${b}`, `h${h}`)), 'n0')

/* Tangles of twenty-two to twenty-four nodes, from two workflows that Arrange refused, in which
   a label is over a card unless some cards are moved up and others down: moving each down where it can and else up fails. */
const TANGLES = [
  [[800,1050,950,850,1600,200,500,200,1900,450,1650,1550,1500,850,300,1550,850,550,150,450,1950,1000],
    [[0,1,1],[1,2,4],[0,3,1],[0,5,1],[5,6,2],[1,7,2],[7,9,3],[2,10,3],[3,11,3],[8,14,2],[7,7,2],[5,13,2],[3,12,3],[6,12,4],[10,1,1],[2,8,1],[12,3,3],[17,19,1],[19,15,2],[19,21,2],[20,17,2],[16,19,3],[19,20,2],[15,21,4],[17,15,1],[15,17,3],[16,18,1],[17,4,2]]],
  [[800,1050,950,850,1600,200,1000,200,1900,400,1650,1550,1500,850,300,1550,850,550,150,450,1950,1000],
    [[0,1,1],[1,2,4],[0,3,1],[2,4,1],[0,5,1],[5,6,2],[1,7,2],[2,8,3],[7,9,3],[2,10,3],[3,11,3],[8,14,2],[5,13,2],[3,12,3],[6,12,4],[2,8,1],[8,2,2],[17,19,1],[19,15,2],[19,21,2],[20,17,2],[16,19,3],[19,20,2],[15,21,4],[17,15,1],[15,17,3],[16,18,1],[19,6,1],[17,4,2]]],
  [[800,1050,950,850,750,1600,200,500,700,200,1900,450,1650,1550,1500,850,300,1550,850,550,150,450,1950,1000],
    [[0,1,1],[1,2,4],[0,3,1],[0,4,4],[2,5,1],[0,6,1],[6,7,2],[0,7,3],[1,9,2],[2,10,4],[9,11,3],[2,12,3],[3,13,3],[10,16,2],[6,15,2],[3,14,3],[7,14,4],[2,10,1],[10,2,2],[14,3,3],[19,21,1],[21,17,2],[21,23,2],[22,19,2],[18,21,3],[21,22,2],[17,23,4],[17,19,3],[18,20,1],[19,5,2]]],
  [[650,1150,450,1850,1800,200,1150,2050,850,750,600,1950,300,350,1700,1100,1900,1600,1350,1450,1650,850],
    [[0,1,3],[0,2,4],[2,3,2],[1,4,4],[4,5,1],[0,6,1],[1,7,3],[0,8,1],[2,9,2],[1,10,1],[0,11,1],[3,12,1],[8,13,2],[2,14,2],[11,15,4],[11,7,1],[14,15,2],[17,19,3],[18,21,1],[16,20,1],[18,16,1],[17,18,3],[18,20,3],[21,16,1],[17,19,3],[16,17,4],[16,18,2],[20,15,1],[20,13,3],[17,12,4],[17,0,2],[20,2,4]]],
  /* One that needs a long search, and whose cards are where the search leaves them. */
  [[800,1050,950,850,1300,1600,200,500,700,200,1900,450,1650,1550,1500,850,300,1550,850,550,150,450,1950,1000],
    [[0,1,1],[1,2,4],[0,3,1],[0,4,4],[2,5,1],[0,6,1],[6,7,2],[0,8,3],[1,9,2],[2,10,3],[9,11,3],[2,12,3],[3,13,3],[10,16,2],[9,9,2],[6,15,2],[3,14,3],[7,14,4],[12,12,1],[2,10,1],[10,2,2],[14,3,3],[19,21,1],[21,17,2],[21,23,2],[22,19,2],[18,21,3],[21,22,2],[17,23,4],[19,17,1],[17,19,3],[18,20,1],[21,7,1],[19,5,2],[19,17,1]], { n2: 634, n5: 348, n9: 530, n12: 649 }],
  /* Two that Arrange refused, one a workflow from a random search and one a variation of it, which are cleared by moving a card that no label is over. */
  [[650,1150,450,1850,1800,200,1150,2050,850,750,600,1950,300,350,1700,1100,1900,1600,1350,1450,1650,850],
    [[0,1,3],[0,2,4],[2,3,2],[1,4,4],[4,5,1],[0,6,1],[1,7,3],[0,8,1],[2,9,2],[1,10,1],[0,11,1],[3,12,1],[8,13,2],[2,14,2],[11,15,4],[11,7,1],[14,15,2],[17,19,3],[18,21,1],[16,20,1],[18,16,1],[17,18,3],[18,20,3],[21,16,1],[17,19,3],[19,19,3],[16,17,4],[16,18,2],[20,15,1],[20,13,3],[17,12,4],[17,0,2],[20,2,4]]],
  [[650,1150,450,1850,1800,200,1150,2050,850,750,600,1950,300,350,1700,1100,1900,1600,1350,1450,1650,850],
    [[0,1,3],[0,2,4],[2,3,2],[1,4,4],[4,5,1],[0,6,1],[1,7,3],[0,8,1],[2,9,2],[1,10,1],[0,11,1],[3,12,1],[8,13,2],[2,14,2],[11,15,4],[11,7,1],[14,15,2],[17,19,3],[18,21,1],[16,20,1],[18,16,1],[17,18,3],[18,20,3],[21,16,1],[17,19,3],[19,19,3],[16,17,4],[16,18,2],[17,12,4],[17,0,2],[20,2,4]]],
  /* Three more cleared by moving cards that no label is over: one that needs a card moved down, and two whose cards are where that puts them. */
  [[650,1150,450,1850,1800,200,1150,2050,850,750,600,1950,300,350,1700,1100,1900,1600,1350,1450,1650,850],
    [[0,1,3],[0,2,4],[2,3,2],[1,4,4],[4,5,1],[0,6,1],[1,7,3],[0,8,1],[2,9,2],[1,10,1],[0,11,1],[3,12,1],[8,13,2],[2,14,2],[11,15,4],[11,9,1],[14,15,2],[17,19,3],[18,21,1],[16,20,1],[18,16,3],[17,18,3],[18,20,3],[21,16,1],[17,19,3],[19,19,3],[16,17,4],[16,18,2],[20,15,1],[20,13,3],[17,12,4],[17,6,2],[20,2,4],[3,3,2],[19,11,1]]],
  [[650,1150,450,1850,1800,200,1150,2050,850,750,600,1950,300,350,1700,1100,1900,1100,1350,1450,1650,850],
    [[0,1,3],[0,2,4],[2,3,2],[1,4,4],[4,5,1],[0,6,1],[1,7,3],[0,8,1],[2,9,2],[1,10,1],[0,11,1],[3,12,1],[8,13,2],[2,14,2],[11,15,4],[11,7,1],[14,15,2],[17,19,3],[18,21,1],[16,20,1],[18,16,1],[17,18,2],[18,20,3],[21,16,1],[17,19,1],[19,19,3],[16,17,4],[16,18,4],[20,15,1],[20,13,3],[17,12,4],[20,2,4],[9,0,3],[6,15,3]], { n1: 437, n2: 245, n3: 143 }],
  [[650,1150,450,1850,1800,200,1150,2050,850,750,600,1950,300,350,1700,1100,1900,1600,1350,1450,1650,850],
    [[0,1,3],[0,2,4],[2,3,2],[1,4,4],[4,5,1],[0,6,1],[1,7,3],[0,8,1],[2,9,2],[1,10,1],[0,11,1],[3,12,1],[8,13,2],[2,14,2],[11,15,4],[11,7,1],[14,15,2],[17,19,3],[18,21,1],[16,20,1],[18,16,1],[17,18,3],[18,20,3],[21,16,1],[17,19,3],[19,19,3],[16,17,4],[16,18,2],[20,15,1],[20,13,3],[17,12,4],[17,0,2],[20,2,4],[18,3,2]], { n20: 1413 }]]

test('a tangle of twenty-odd nodes that moving each card down where it can does not clear of its labels is arranged, with none over a card, and arranging again moves nothing', async t => {
  for (const [heights, edges, where = {}] of TANGLES) {
    const o = await world(t, { workflows: [tangle(heights, edges)] })
    await arrange(o)
    const p = await placed(o), what = `${heights.length} nodes and ${edges.length} edges`
    clearOfLabels(p, what)
    for (const [id, y] of Object.entries(where)) assert.equal(Math.round(p.cards[id].y), y, `${what}: ${id} is where the search put it`)
    assert.ok(Object.values(await positions(o)).flat().every(Number.isInteger), `${what}: every position saved is a whole number`)
    for (const column of columnsOf(p)) column.slice(1).forEach((id, i) => assert.ok(p.cards[id].y - (p.cards[column[i]].y + p.cards[column[i]].height) >= 23.9, `${what}: ${column[i]} and ${id} are 24 apart`))
    const arranged = await positions(o)
    await arrangeButton(o).click()
    await o.toast.getByText('The nodes are arranged already').waitFor()
    await o.settled()
    assert.equal(o.asked.length, 1, `${what}: the second press sent nothing`)
    assert.deepEqual(await positions(o), arranged, `${what}: and moved nothing`)
  }
})

test('a tangle that moving each card down where it can does not clear, and that moving them up did, is still arranged', async t => {
  const o = await world(t, { workflows: [tangle([400, 1000, 1750, 250, 750, 400, 1000, 400, 1850, 2000, 1800, 1900, 600, 1050, 800, 1700, 1050],
    [[0, 1, 2], [1, 2, 4], [1, 3, 1], [3, 4, 4], [2, 5, 4], [1, 6, 1], [1, 7, 1], [0, 8, 3], [1, 11, 1], [8, 10, 1], [6, 9, 1], [16, 15, 4], [14, 16, 4], [13, 16, 1], [13, 16, 1], [16, 13, 1], [16, 15, 4], [12, 14, 1], [12, 16, 2], [15, 12, 1], [15, 16, 4], [12, 13, 1], [13, 9, 2], [13, 4, 3]])] })
  await arrange(o)
  clearOfLabels(await placed(o))
})

const NOT_FOUND = 'Slorp could not find an arrangement that keeps every label clear of the cards, and left the nodes where they were'

test('where no arrangement is found that keeps every label clear of the cards, Arrange says so and moves nothing, and does not say the nodes do not fit', async t => {
  /* A tangle of twenty-four nodes that fits the canvas, which none of the ways Arrange tries to move cards clears. */
  const o = await world(t, { workflows: [tangle([800,1050,950,850,750,1600,200,500,700,200,1900,450,1650,1550,1500,850,300,1550,850,550,150,450,1950,1000],
    [[0,1,1],[1,2,4],[0,3,1],[0,4,4],[2,5,1],[0,6,1],[6,7,2],[0,8,3],[1,9,2],[2,10,3],[9,11,3],[2,12,3],[3,13,3],[10,4,2],[9,9,2],[6,15,2],[3,14,3],[12,12,1],[2,10,1],[10,2,2],[14,3,3],[19,21,1],[21,17,2],[21,23,2],[22,19,2],[18,21,3],[21,22,2],[17,23,4],[19,17,1],[17,19,3],[18,20,1],[21,7,1],[19,5,2],[19,21,4]])] })
  const before = await positions(o)
  await arrangeButton(o).click()
  await o.toast.getByText(NOT_FOUND, { exact: true }).waitFor()
  assert.equal(await o.toast.getByText('do not fit').count(), 0)
  assert.equal(await o.toast.getByRole('button', { name: 'Undo' }).count(), 0)
  await o.settled()
  assert.deepEqual(await positions(o), before)
  assert.equal(o.asked.length, 0)
})

/* Workflows of an entry, a few cards it leads to and an end, and three to six nodes it does not lead to, with random edges
   among them and from them to the cards it does lead to: loops, edges twice over, and back. */
function unreachedFlows(seed, count) {
  let s = seed
  const next = n => { s = (Math.imul(s, 1664525) + 1013904223) >>> 0; return Math.floor((s / 2 ** 32) * n) }
  return Array.from({ length: count }, (_, g) => {
    const names = Array.from({ length: 3 + next(4) }, (_, i) => `u${i}`), seen = new Set(), pairs = []
    for (let k = 1 + next(names.length + 2); k > 0; k--) {
      const a = next(names.length), b = next(names.length), key = `${a}>${b}`
      if ((a === b && next(3)) || (seen.has(key) && next(2))) continue
      seen.add(key)
      pairs.push([names[a], names[b]])
    }
    const reached = ['e', 'f', 'g1', 'g2', 'g3', 'z']
    for (let k = 1 + next(3); k > 0; k--) pairs.push([names[next(names.length)], reached[next(reached.length)]])
    const w = unreached(names, pairs, names.map(() => 700 + 40 * next(5)))
    w.nodes.slice(2).forEach(n => { n.x = 100 + 300 * next(8) })
    w.edges.slice(1).forEach(e => { e.handoff = ['h1', 'h2', 'h3', 'h4'][next(4)]; e.limit = 1 + next(3) })
    w.nodes.push(...['g1', 'g2', 'g3'].map((id, i) => node(id, id.toUpperCase(), 'p1', 900 + 300 * i, 100 + 120 * next(4))), end('z', 'Done', 'success', 500, 300))
    w.edges.push(...['g1', 'g2', 'g3'].map(id => edge(`e${id}`, 'e', id, 'h1')), edge('fz', 'f', 'z', 'h4'))
    return { ...w, id: `u${g}`, name: `Row ${String(g).padStart(2, '0')}` }
  })
}

test('on thirty rows of nodes the entry does not lead to, from a seed, with edges among them and to the cards it leads to, no label is over a card, and arranging again moves nothing', async t => {
  const flows = unreachedFlows(3, 30)
  const o = await world(t, { workflows: flows })
  const at = id => o.page.evaluate(id => Object.fromEntries(workflowOf(id).nodes.map(n => [n.id, [n.x, n.y]])), id)
  const unstable = []
  for (const w of flows) {
    await o.page.locator('.kbnav button', { hasText: w.name }).click()
    await o.page.waitForFunction(id => state.wfSel === id, w.id)
    await arrangeButton(o).click()
    await o.settled()
    clearOfLabels(await placed(o), w.name)
    const arranged = await at(w.id), sent = o.asked.length
    await arrangeButton(o).click()
    const said = await o.toast.getByText('The nodes are arranged already').count()
    await o.settled()
    if (!said || o.asked.length !== sent || JSON.stringify(await at(w.id)) !== JSON.stringify(arranged)) unstable.push(w.name)
  }
  assert.deepEqual(unstable, [])
})

test('Arrange puts ends beside the nodes that lead to them, smaller, and keeps a long edge\'s label off the cards between', async t => {
  const long = { ...ENDED, nodes: [...ENDED.nodes, node('n5', 'Fixer', 'p1', 1400, 100)], edges: [...ENDED.edges, edge('e5', 'n1', 'n3', 'h4'), edge('e6', 'n2', 'n5', 'h1')] }
  const o = await world(t, { workflows: [long] })
  await arrange(o)
  const p = await placed(o), c = p.cards
  assertClear(p)
  assert.ok(leftmost(p, 'n1'))
  assert.equal(c.n3.x, c.n4.x, 'both ends in one column')
  assert.ok(c.n3.x > c.n2.x + c.n2.width, 'to the right of the reviewer')
  assert.deepEqual([Math.round(c.n3.width), Math.round(c.n3.height)], [168, 52])
  assert.ok(Math.abs((c.n3.x + c.n3.width / 2) - (c.n5.x + c.n5.width / 2)) <= 1, 'an end is centred on the column with a node')
  assert.equal(o.asked.length, 1)
})

test('where the columns do not fit, their gaps tighten, and where they still do not nothing moves and a toast says so', async t => {
  const chain = n => flow(Array.from({ length: n }, (_, i) => node(`n${i}`, `Step ${i}`, 'p1', 80 + i * 20, 200 + i * 50)), Array.from({ length: n - 1 }, (_, i) => edge(`e${i}`, `n${i}`, `n${i + 1}`, 'h3')))
  const tight = await world(t, { workflows: [chain(10)] })
  await arrange(tight)
  const p = await placed(tight), cards = Object.values(p.cards).sort((a, b) => a.x - b.x), widest = Math.max(...Object.values(p.chips).map(r => r.width))
  assertClear(p)
  const gaps = cards.slice(1).map((r, i) => r.x - (cards[i].x + cards[i].width))
  assert.ok(gaps.every(g => g >= widest + 24 && g < widest + 64), `gaps of ${gaps} are tightened but hold their labels`)
  assert.ok(cards.at(-1).x + cards.at(-1).width <= 4000 - 60)
  assert.ok(await zoomOf(tight) < 1, 'and the canvas is zoomed out to show it')
  assert.deepEqual(await tight.page.evaluate(() => [innerWidth, innerHeight]), [1500, 900], 'in the suite\'s own window')
  const view = await tight.page.locator('.wscroll').evaluate(el => ({ ...el.getBoundingClientRect().toJSON(), width: el.clientWidth }))
  for (const r of await tight.page.locator('#wfcanvas .wnode').evaluateAll(all => all.map(el => el.getBoundingClientRect().toJSON()))) assert.ok(r.left >= view.x && r.right <= view.x + view.width, 'every card is in the pane')

  const o = await world(t, { workflows: [chain(11)] })
  const before = await positions(o)
  await arrangeButton(o).click()
  await o.toast.getByText('The nodes do not fit the canvas, so none was moved').waitFor()
  assert.equal(await o.toast.getByRole('button', { name: 'Undo' }).count(), 0)
  assert.deepEqual(await positions(o), before)
  assert.equal(o.asked.length, 0)
})

test('where the rows do not fit, they tighten, and where they still do not nothing moves', async t => {
  const fan = n => flow([node('r', 'Root', 'p1', 80, 200), ...Array.from({ length: n }, (_, i) => node(`k${i}`, `Kid ${i}`, 'p1', 700, 100 + i * 80))], Array.from({ length: n }, (_, i) => edge(`e${i}`, 'r', `k${i}`, 'h3')))
  const tight = await world(t, { workflows: [fan(20)] })
  await arrange(tight)
  const p = await placed(tight), kids = Object.entries(p.cards).filter(([id]) => id !== 'r').map(([, r]) => r).sort((a, b) => a.y - b.y)
  assert.deepEqual(kids.map(r => r.x).filter((x, i, all) => x !== all[0]), [])
  const gaps = kids.slice(1).map((r, i) => r.y - (kids[i].y + kids[i].height))
  assert.ok(gaps.every(g => g >= 24 && g < 56), `gaps of ${gaps} are tightened`)
  assert.ok(kids.at(-1).y + 72 <= 2400 - 60)
  const o = await world(t, { workflows: [fan(26)] })
  const before = await positions(o)
  await arrangeButton(o).click()
  await o.toast.getByText('do not fit the canvas').waitFor()
  assert.deepEqual(await positions(o), before)
  assert.equal(o.asked.length, 0)
})

test('Undo puts every node back where it was and only that, with one more save, and arranging what is arranged does nothing', async t => {
  const o = await world(t, { workflows: [{ ...ENDED, nodes: [...ENDED.nodes, node('n5', 'Loose', 'p1', 1700, 1500)] }] })
  const before = await positions(o)
  await arrange(o)
  const arranged = await positions(o)
  assert.notDeepEqual(arranged, before)
  assert.equal(o.asked.length, 1)
  /* Something else is changed before Undo is pressed: Undo is not the whole workflow put back. */
  await o.card('Loose').click()
  const label = o.panel.getByLabel('Label', { exact: true })
  await label.fill('Renamed')
  await label.press('Enter')
  await o.toast.getByRole('button', { name: 'Undo' }).click()
  await o.settled()
  assert.deepEqual(await positions(o), before)
  assert.equal(o.asked.length, 3, 'one for the name and one for the undo')
  assert.equal(o.sent().nodes.find(n => n.id === 'n5').label, 'Renamed')
  assert.deepEqual(Object.fromEntries(o.sent().nodes.map(n => [n.id, [n.x, n.y]])), before)
  assert.deepEqual(Object.keys(o.sent().nodes.find(n => n.id === 'n3')).sort(), ['end', 'id', 'label', 'x', 'y'])

  /* Arranged, and arranged again: nothing moves, nothing is sent. */
  await arrange(o)
  assert.equal(o.asked.length, 4)
  await arrangeButton(o).click()
  await o.toast.getByText('The nodes are arranged already').waitFor()
  await o.settled()
  assert.equal(o.asked.length, 4)
  assert.deepEqual(await positions(o), arranged)
})

test('Arrange is for a workflow with two nodes, and is not on a run', async t => {
  const o = await world(t, { workflows: [{ ...LOOP, id: 'w1', nodes: [LOOP.nodes[0]], edges: [] }, { ...LOOP, id: 'w2', name: 'Empty', nodes: [], edges: [], entry: '' }] })
  assert.equal(await arrangeButton(o).isDisabled(), true, 'one node')
  await o.page.getByRole('button', { name: /^Empty/ }).click()
  assert.equal(await arrangeButton(o).isDisabled(), true, 'none')
  await o.panel.getByRole('button', { name: 'Add Node' }).click()
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-label'))
  await o.page.keyboard.press('Escape')
  assert.equal(await arrangeButton(o).isDisabled(), true, 'one node')
  await o.panel.getByRole('button', { name: 'Add Node' }).click()
  await o.page.waitForFunction(() => document.activeElement?.dataset?.keep?.endsWith('-label'))
  await o.page.keyboard.press('Escape')
  assert.equal(await arrangeButton(o).isDisabled(), false, 'two nodes')
  await o.settled()

  const r = await runWorld(t, [RUN('r1')])
  await openRun(r)
  assert.equal(await arrangeButton(r).count(), 0)
  assert.deepEqual(await bar(r).getByRole('button').evaluateAll(all => all.map(b => b.getAttribute('aria-label') || b.textContent)), ['Zoom Out', '100%, Back to 100%', 'Zoom In', 'Fit'])
})

const unasked = o => o.page.locator('#wfcanvas .wmark.unasked')
const cardsMarked = o => o.page.locator('#wfcanvas .wnode').evaluateAll(els => els.map(el => [el.querySelector('.wl b').textContent, el.querySelector('.wmark.unasked')?.title ?? '']))

test('a node whose profile goes on without asking carries a mark, in the editor from the profiles kept and in a run from the run\'s own copies, and an end or a node with no such profile carries none', async t => {
  const kept = [{ ...PROFILES[0], permissionMode: 'auto' }, PROFILES[1]]
  const copies = [PROFILES[0], { id: 'p2', name: 'Critic', engine: 'codex', codexSandbox: 'workspace-write', codexApprovals: 'never' }]
  const o = await endWorld(t, [ENDED_RUN('r1', { profiles: copies })], { profiles: kept })
  await o.card('Implementer').waitFor()
  assert.deepEqual(await cardsMarked(o), [['Implementer', 'Goes on without asking you: Auto Mode'], ['Reviewer', ''], ['Approved', ''], ['Rejected', '']])
  const mark = o.card('Implementer').getByRole('img', { name: 'Goes on without asking' })
  assert.deepEqual([await mark.count(), await mark.getAttribute('title')], [1, 'Goes on without asking you: Auto Mode'])

  await openRun(o)
  assert.deepEqual(await cardsMarked(o), [['Implementer', ''], ['Reviewer', 'Goes on without asking you: Never Ask'], ['Approved', ''], ['Rejected', '']])
  await o.panel.getByRole('button', { name: /^‹ / }).click()
  await o.card('Implementer').waitFor()
  assert.deepEqual(await cardsMarked(o), [['Implementer', 'Goes on without asking you: Auto Mode'], ['Reviewer', ''], ['Approved', ''], ['Rejected', '']])
})

test('the editor previews native workflow defaults while older runs show their recorded permissions', async t => {
  const profiles = [PROFILES[0], { ...CODEX, id: 'p2' }]
  const o = await runWorld(t, [RUN('r1', { profiles })], { profiles })
  o.data.capabilities.claude.workflowAutoPermissions = true
  o.data.capabilities.codex.workflowAutoPermissions = true
  await o.publish()
  await o.card('Reviewer').getByTitle('Goes on without asking you: Auto-review').waitFor()
  assert.deepEqual(await cardsMarked(o), [['Implementer', 'Goes on without asking you: Auto Mode'], ['Reviewer', 'Goes on without asking you: Auto-review']])
  await openRun(o)
  assert.equal(await unasked(o).count(), 0)
})

test('a node of a workflow whose profiles ask, whatever they set, carries no mark, in the editor or in a run', async t => {
  const asking = [{ ...PROFILES[0], permissionMode: 'acceptEdits' }, { id: 'p2', name: 'Critic', engine: 'codex', codexSandbox: 'read-only', codexApprovals: 'ask' }]
  const o = await runWorld(t, [RUN('r1', { profiles: structuredClone(asking) })], { profiles: asking })
  await o.card('Implementer').waitFor()
  assert.equal(await unasked(o).count(), 0)
  await openRun(o)
  assert.equal(await unasked(o).count(), 0)
})

/* A session the user has been working with by hand, with something to send on, beside the workflows it may be sent to. */
const YOURS = () => session('ses_you', 'Cache work', { lastPrompt: 'Add a cache', lastReply: 'I added the cache.\n\nDone.', cwd: '/work/mine', effort: 'e1' })
const fromWorld = (t, more = {}) => world(t, { workflows: [LOOP, { ...ENDED, id: 'w2', name: 'Loop With Ends' }], runs: [], efforts: [{ id: 'e1', name: 'Cache', dirs: ['/work/mine'] }],
  sessions: [YOURS(), session('ses_other', 'Reviewer elsewhere', { effort: '' })], ...more })
const DRAFT = 'Review this:\nI added the cache.\n\nDone.\n\nEnd with CHANGES REQUIRED or WORK APPROVED.'
/* Opens a session's Send To dialog, and what is in it. */
async function sendTo(o, id = 'ses_you') {
  await o.page.evaluate(id => { showSession(id); render() }, id)
  await o.page.getByRole('button', { name: 'Send To…', exact: true }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Send To Another Session' })
  await dialog.waitFor()
  return { dialog, to: dialog.getByLabel('Send to', { exact: true }), how: dialog.getByLabel('Send it', { exact: true }), handoff: dialog.getByLabel('Handoff', { exact: true }), message: dialog.locator('textarea[name=text]'),
    go: dialog.locator('button.go') }
}
const runDialog = (o, name) => o.page.getByRole('dialog', { name: `Run ${name}` })
const texts = locator => locator.locator('option').allInnerTexts()

test('Send To lists each workflow in a group, and a second choice of the workflow\'s input or each node that has a session and not an end', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  assert.deepEqual(await d.to.locator('optgroup').evaluateAll(els => els.map(el => [el.label, [...el.querySelectorAll('option')].map(x => x.textContent)])), [
    ['Open Sessions', ['Reviewer elsewhere · Claude Code · idle']], ['Workflows', ['Implement and Review', 'Loop With Ends']]])
  assert.equal(await d.how.count(), 0)

  await d.to.selectOption('workflow:w1')
  assert.deepEqual(await texts(d.how), ['As Its Input', 'As the Node Implementer', 'As the Node Reviewer'])
  assert.deepEqual([await d.how.inputValue(), await d.message.inputValue(), await d.handoff.count()], ['input', DRAFT, 1])
  assert.equal(await d.go.innerText(), 'Continue…')
  await d.message.fill('My own words')
  await d.how.selectOption('node:n1')
  await d.how.selectOption('input')
  assert.equal(await d.message.inputValue(), 'My own words', 'what was written is kept while the session is a node')
  await d.to.selectOption('workflow:w2')
  assert.deepEqual(await texts(d.how), ['As Its Input', 'As the Node Implementer', 'As the Node Reviewer'], 'the ends Approved and Rejected are not nodes a session can be')
  await d.how.selectOption({ label: 'As the Node Reviewer' })
  assert.deepEqual([await d.handoff.count(), await d.message.count(), await d.how.inputValue()], [0, 0, 'node:n2'])
  assert.match(await d.dialog.getByRole('status').textContent(), /Cache work becomes the node Reviewer for the run\. Its latest response goes along that node's edges/)
  assert.match(await d.dialog.locator('.mfoot span').first().textContent(), /Opens the dialog to run Loop With Ends, with this session as Reviewer\./)
  await d.to.selectOption('workflow:w1')
  assert.deepEqual([await d.how.inputValue(), await d.handoff.count(), await d.message.count()], ['input', 1, 1], 'choosing another workflow starts again with its input')
  await d.to.selectOption('ses_other')
  assert.deepEqual([await d.how.count(), await d.message.inputValue(), await d.go.innerText()], [0, 'My own words', 'Send'])
})

test('Send To offers no workflow where there are none, and neither the group nor the choice in the dialog answering a run\'s held message', async t => {
  const none = await fromWorld(t, { workflows: [] })
  const d = await sendTo(none)
  assert.equal(await d.to.locator('optgroup[label="Workflows"]').count(), 0)

  const held = { id: 'h1', kind: 'limit', node: 'n2', edge: 'e2', text: 'The reviewer found:\nCache keys collide.\n\nCHANGES REQUIRED' }
  const o = await fromWorld(t, { runs: [RUN('r1', { held: [held], nodes: { n1: { state: 'working', session: 'ses_a', entered: 2 }, n2: { state: 'resting', session: 'ses_b', entered: 2 } } })] })
  await openRun(o)
  await o.panel.locator('.wheld').getByRole('button', { name: 'Send…' }).click()
  const dialog = o.page.getByRole('dialog', { name: 'Held at Its Limit' })
  await dialog.getByLabel(/^Message/).waitFor()
  assert.deepEqual([await dialog.getByLabel('Send to', { exact: true }).count(), await dialog.getByLabel('Send it', { exact: true }).count(), await dialog.locator('optgroup, option[value^="workflow:"]').count()], [0, 0, 0])
})

test('sent as its input, the drafted message, the session\'s directory and its effort fill the run dialog, and the run starts as an ordinary one', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.handoff.selectOption('h2')
  assert.equal(await d.message.inputValue(), 'The reviewer found:\nI added the cache.\n\nDone.')
  await d.message.fill('The reviewer found:\nI added the cache.\n\nDone. Check the keys.')
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  assert.deepEqual([await dialog.getByLabel(/^Input/).inputValue(), await dialog.getByLabel('Directory').inputValue(), await dialog.getByLabel(/^File Under/).inputValue(), await dialog.locator('#run-from').count()],
    ['The reviewer found:\nI added the cache.\n\nDone. Check the keys.', '/work/mine', 'e1', 0])
  assert.equal(await dialog.getByLabel(/^Input/).getAttribute('required'), '')
  assert.equal(o.runAsked.length, 0)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs', body: { workflow: 'w1', dir: '/work/mine', effort: 'e1', input: 'The reviewer found:\nI added the cache.\n\nDone. Check the keys.', startRuntime: false } })
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.equal(await o.status('Implementer').textContent(), 'starting')
  assert.deepEqual(o.replied, [])

  const again = await sendTo(o)
  assert.deepEqual([await again.handoff.inputValue(), await again.to.inputValue()], ['h2', ''], 'the handoff is remembered, and the workflow is not a session that is')
})

test('sent as a node, the run dialog names the session and the node with an optional input, and starts with the session and the node', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.handoff.selectOption('h2')
  await d.how.selectOption('node:n2')
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  const input = dialog.getByLabel(/^Input/)
  assert.equal(await dialog.locator('#run-from').textContent(), "Cache work will be the node Reviewer. Its latest response goes along that node's edges, and the entry is sent nothing. Slorp did not start it.")
  assert.deepEqual([await dialog.locator('label:has(textarea[name=input]) > span').textContent(), await input.inputValue(), await input.getAttribute('required'), await dialog.getByLabel('Directory').inputValue(), await dialog.getByLabel(/^File Under/).inputValue()],
    ['Input optional; what {{input}} will be', '', null, '/work/mine', 'e1'])
  assert.match(await dialog.locator('.mfoot span').first().textContent(), /^Each other node starts a session/)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs/from', body: { workflow: 'w1', dir: '/work/mine', effort: 'e1', input: '', startRuntime: false, from: { node: 'n2', session: 'ses_you', label: 'Reviewer' } } })
  await o.page.locator('#wfcanvas.run').waitFor()
  assert.equal(await o.card('Reviewer').locator('.wm').textContent(), 'Your session · Cache work')

  const next = await sendTo(o)
  assert.equal(await next.handoff.inputValue(), 'h1', 'a session sent as a node remembers no handoff')
  await next.to.selectOption('workflow:w1')
  await next.how.selectOption('node:n1')
  await next.go.click()
  await runDialog(o, 'Implement and Review').getByLabel(/^Input/).fill('Use the strict rules')
  await o.page.getByRole('button', { name: 'Start Run' }).click()
  await runDialog(o, 'Implement and Review').waitFor({ state: 'detached' })
  assert.deepEqual(posted(o).body, { workflow: 'w1', dir: '/work/mine', effort: 'e1', input: 'Use the strict rules', startRuntime: false, from: { node: 'n1', session: 'ses_you', label: 'Implementer' } })
  assert.equal(posted(o).url, '/api/runs/from')
})

test('a refusal of a run begun from a session is listed in the run dialog, which stays open', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n1')
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  const problems = ['The session is at work.', 'Claude Code does not have the Slorp plugin, which tells Slorp how each turn ends.']
  o.refuseNext(400, problems)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.getByRole('alert').waitFor()
  assert.deepEqual(await dialog.locator('.wwhy li').allTextContents(), problems)
  assert.deepEqual([posted(o).url, posted(o).body.from], ['/api/runs/from', { node: 'n1', session: 'ses_you', label: 'Implementer' }])
  assert.equal(await dialog.locator('#run-from').count(), 1)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.equal(o.runAsked.length, 2)
})

test('a run dialog opened from the workflow after one begun from a session was cancelled is an ordinary one', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n2')
  await d.go.click()
  await runDialog(o, 'Implement and Review').getByRole('button', { name: 'Cancel' }).click()
  await o.page.evaluate(() => { state.wfMode = 'editor'; state.wfRun = null; state.wfSel = 'w1'; go('workflows'); render() })
  await o.panel.getByRole('button', { name: 'Run…' }).click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  assert.deepEqual([await dialog.locator('#run-from').count(), await dialog.getByLabel(/^Input/).getAttribute('required'), await dialog.getByLabel(/^Input/).inputValue()], [0, '', ''])
  await dialog.getByLabel(/^Input/).fill('Add a cache')
  await dialog.getByLabel('Directory').fill('/work/app')
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.equal('from' in posted(o).body, false)
})

test('the Send To choices remembered for sessions still hold, and a workflow sent to is not remembered in their place', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('ses_other')
  await d.go.click()
  await d.dialog.waitFor({ state: 'detached' })
  assert.deepEqual(o.replied, [{ to: 'ses_other', text: DRAFT }])
  const again = await sendTo(o)
  assert.equal(await again.to.inputValue(), 'ses_other')
  await again.to.selectOption('workflow:w1')
  await again.how.selectOption('node:n1')
  await again.go.click()
  await runDialog(o, 'Implement and Review').getByRole('button', { name: 'Cancel' }).click()
  const last = await sendTo(o)
  assert.equal(await last.to.inputValue(), 'ses_other')
  assert.deepEqual(await o.page.evaluate(() => state.handoffTo), { ses_you: 'ses_other', ses_other: 'ses_you' })
  assert.equal(o.replied.length, 1)
})

test('a node that is bound to your session says so on its card and in its panel, which says when the stopped run left it at work', async t => {
  const nodes = { n1: { state: 'fresh', entered: 0 }, n2: { state: 'resting', session: 'ses_you', entered: 1, bound: true } }
  const o = await fromWorld(t, { runs: [RUN('r1', { nodes })] })
  await openRun(o)
  assert.deepEqual([await o.card('Reviewer').locator('.wm').textContent(), await o.card('Implementer').locator('.wm').textContent()], ['Your session · Cache work', 'Claude Code · Opus'])
  assert.match(await o.card('Reviewer').getAttribute('title'), /Your session, not started by the run\. Entered one time\./)
  assert.equal(await o.card('Implementer').getAttribute('title').then(x => x.includes('Your session')), false)
  const yours = o.panel.locator('#wfb-n2')
  assert.equal(await o.panel.locator('.label', { hasText: 'Your Session' }).count(), 1)
  assert.deepEqual([await yours.locator('.wht').textContent(), await yours.locator('p').textContent(), await o.panel.locator('#wfb-n1').count()],
    ['ReviewerCache work', 'This session was yours before the run began, and the run did not start it.', 0])
  await yours.getByRole('button', { name: 'Open Session' }).click()
  await o.page.getByRole('heading', { name: 'Cache work' }).waitFor()

  /* At work while the run runs, it is no concern of the run's; stopped while it is, it is said to be still at work. */
  await o.page.evaluate(() => { selectRun('r1'); render() })
  o.data.sessions.find(s => s.id === 'ses_you').status = 'working'
  await o.publish()
  assert.equal(await o.panel.locator('#wfb-n2 p').textContent(), 'This session was yours before the run began, and the run did not start it.')
  o.run('r1').state = 'stopped'; o.run('r1').endedAt = ago(0)
  await o.publish()
  assert.equal(await o.panel.locator('#wfb-n2 p').textContent(), 'This session was yours before the run began, and the run did not start it. It is still at work: the run is stopped, but Slorp did not stop the session.')
  o.data.sessions.find(s => s.id === 'ses_you').status = 'idle'
  await o.publish()
  assert.equal(await o.panel.locator('#wfb-n2 p').textContent(), 'This session was yours before the run began, and the run did not start it.')
})

test('a node bound to a session carries no mark for the profile it was never started from, and the node it is not bound to still does', async t => {
  const kept = [{ ...PROFILES[0], permissionMode: 'auto' }, { id: 'p2', name: 'Critic', engine: 'codex', codexApprovals: 'never' }]
  const nodes = { n1: { state: 'resting', session: 'ses_you', entered: 1, bound: true }, n2: { state: 'fresh', entered: 0 } }
  const o = await fromWorld(t, { runs: [RUN('r1', { nodes, profiles: structuredClone(kept) })], profiles: kept })
  await openRun(o)
  assert.deepEqual(await cardsMarked(o), [['Implementer', ''], ['Reviewer', 'Goes on without asking you: Never Ask']])
})

test('Codex\'s app server is not asked for by a workflow whose only Codex node is the one the session is', async t => {
  const codex = { id: 'p3', name: 'Codex Critic', engine: 'codex', codexModel: 'gpt-5-codex' }
  const flow = { ...LOOP, id: 'w3', name: 'Codex Review', nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p3', 580, 200)] }
  const o = await fromWorld(t, { workflows: [flow], profiles: [...PROFILES, codex] })
  const ask = dialog => dialog.getByText(/Start Codex's app server/)
  for (const [how, shown] of [['input', true], ['node:n2', false], ['node:n1', true]]) {
    const d = await sendTo(o)
    await d.to.selectOption('workflow:w3')
    await d.how.selectOption(how)
    await d.go.click()
    const dialog = runDialog(o, 'Codex Review')
    await dialog.waitFor()
    assert.equal(await ask(dialog).count(), shown ? 1 : 0, how)
    await dialog.getByRole('button', { name: 'Cancel' }).click()
  }
})

test('with no runs from a session in the service, Send To offers a workflow As Its Input and not As the Node, and the run it begins carries no from', async t => {
  const o = await fromWorld(t, { off: ['runsFrom'] })
  const d = await sendTo(o)
  assert.equal(await d.to.locator('optgroup[label="Workflows"] option').count(), 2)
  await d.to.selectOption('workflow:w1')
  assert.deepEqual([await texts(d.how), await d.how.inputValue(), await d.handoff.count(), await d.message.inputValue()], [['As Its Input'], 'input', 1, DRAFT])
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  assert.equal(await dialog.locator('#run-from').count(), 0)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.waitFor({ state: 'detached' })
  assert.deepEqual(posted(o), { url: '/api/runs', body: { workflow: 'w1', dir: '/work/mine', effort: 'e1', input: DRAFT, startRuntime: false } })
})

/* A run dialog open with the session as a node, which the service then stops taking. */
async function openAsNode(o) {
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n2')
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  assert.equal(await dialog.locator('#run-from').count(), 1)
  return dialog
}
const OLDER_RUN = /older than its page and needs restarting to begin a run from a session/
/* Starts the run in a dialog, and waits for it either to go, because it began, or to say why it did not. */
const startAndSettle = async dialog => {
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await Promise.race([dialog.waitFor({ state: 'detached' }), dialog.getByRole('alert').waitFor()])
}

test('a run dialog open with a session as a node when the service stops taking from says so, and begins nothing, not even an ordinary run', async t => {
  const o = await fromWorld(t)
  const dialog = await openAsNode(o)
  delete o.data.runsFrom
  await o.publish()
  assert.match(await dialog.getByRole('alert').textContent(), OLDER_RUN)
  await startAndSettle(dialog)
  assert.deepEqual([o.runAsked.length, await dialog.count()], [0, 1])
  assert.match(await dialog.getByRole('alert').textContent(), OLDER_RUN)
})

test('a Send To dialog with the session as a node keeps that choice when the service stops taking from, says so, sends nothing, and goes ahead as the workflow\'s input once that is chosen', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n2')
  delete o.data.runsFrom
  await o.publish()
  assert.match(await d.dialog.getByRole('alert').textContent(), OLDER_RUN)
  assert.deepEqual([await texts(d.how), await d.how.inputValue(), await d.go.isDisabled(), await d.message.count(), await d.handoff.count()], [['As Its Input', 'As the Node Reviewer (unavailable)'], 'node:n2', true, 0, 0])
  assert.deepEqual([o.runAsked.length, await d.dialog.locator('.mfoot span').first().textContent()], [0, ''])
  await d.how.selectOption('input')
  assert.deepEqual([await d.dialog.getByRole('alert').count(), await d.go.isDisabled(), await d.message.inputValue(), await d.handoff.count(), await texts(d.how)], [0, false, DRAFT, 1, ['As Its Input']])
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  assert.equal(await dialog.locator('#run-from').count(), 0)
  await startAndSettle(dialog)
  assert.deepEqual(posted(o), { url: '/api/runs', body: { workflow: 'w1', dir: '/work/mine', effort: 'e1', input: DRAFT, startRuntime: false } })
})

test('a Send To dialog with the session as a node begins nothing when the service stops taking from after the dialog was drawn, and says so', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n2')
  await o.page.evaluate(() => { runsFrom = false })
  await d.go.click()
  await d.dialog.getByRole('alert').waitFor()
  assert.match(await d.dialog.getByRole('alert').textContent(), OLDER_RUN)
  assert.deepEqual([await runDialog(o, 'Implement and Review').count(), await d.dialog.count(), o.runAsked.length], [0, 1, 0])
})

test('a run dialog open with a session as a node begins nothing when the service stops taking from after the dialog was drawn', async t => {
  const o = await fromWorld(t)
  const dialog = await openAsNode(o)
  await o.page.evaluate(() => { runsFrom = false })
  await startAndSettle(dialog)
  assert.deepEqual([o.runAsked.length, await dialog.count()], [0, 1])
  assert.match(await dialog.getByRole('alert').textContent(), OLDER_RUN)
})

test('with no Claude Code or Codex permissions in the service, a node carries no mark for what its profile sets, in the editor or in a run, and each service\'s own still does', async t => {
  const kept = [{ ...PROFILES[0], permissionMode: 'auto' }, PROFILES[1]]
  const copies = [PROFILES[0], { id: 'p2', name: 'Critic', engine: 'codex', codexSandbox: 'workspace-write', codexApprovals: 'never' }]
  const auto = 'Goes on without asking you: Auto Mode', never = 'Goes on without asking you: Never Ask'
  for (const [off, editor, run] of [[['claude'], '', never], [['codex'], auto, ''], [['claude', 'codex'], '', '']]) {
    const o = await endWorld(t, [ENDED_RUN('r1', { profiles: copies })], { profiles: kept, off })
    await o.card('Implementer').waitFor()
    assert.deepEqual(await cardsMarked(o), [['Implementer', editor], ['Reviewer', ''], ['Approved', ''], ['Rejected', '']], `editor, off ${off}`)
    await openRun(o)
    assert.deepEqual(await cardsMarked(o), [['Implementer', ''], ['Reviewer', run], ['Approved', ''], ['Rejected', '']], `run, off ${off}`)
  }
})

/* What Send To and the run dialog it opens are held to when the service takes away what was chosen: the node, the workflow, or runs from a session, singly or together. */
const OLDER_RUN_TEXT = 'This Slorp is older than its page and needs restarting to begin a run from a session.'
const NODE_GONE = 'That node is no longer one a session can be in this workflow.'
const NODE_CHANGED = 'That node has changed since it was chosen.'
const FLOW_GONE = 'That workflow is no longer there.'
const flowOf = o => o.data.knowledge.workflows.find(w => w.id === 'w1')
const withoutNode = o => { const w = flowOf(o); w.nodes = w.nodes.filter(n => n.id !== 'n2'); w.edges = w.edges.filter(e => e.from !== 'n2' && e.to !== 'n2') }
const endNode = o => { const w = flowOf(o); w.nodes = w.nodes.map(n => n.id === 'n2' ? { ...n, end: 'success', profile: '', gather: false } : n); w.edges = w.edges.filter(e => e.from !== 'n2') }
const withoutFlow = o => { o.data.knowledge.workflows = o.data.knowledge.workflows.filter(w => w.id !== 'w1') }
const withoutRunsFrom = o => { delete o.data.runsFrom }
const replaceNode = o => { const w = flowOf(o); w.nodes = w.nodes.map(n => n.id === 'n2' ? { ...n, label: 'Tester' } : n) }
const TAKEN_AWAY = [['the node and runs from a session are taken away', o => { withoutNode(o); withoutRunsFrom(o) }, NODE_GONE], ['the node is removed', withoutNode, NODE_GONE],
  ['the node becomes an end', endNode, NODE_GONE], ['the node is replaced by another with its id', replaceNode, NODE_CHANGED], ['the node is replaced and runs from a session are taken away', o => { replaceNode(o); withoutRunsFrom(o) }, NODE_CHANGED],
  ['the workflow is removed', withoutFlow, FLOW_GONE],
  ['runs from a session are taken away', withoutRunsFrom, OLDER_RUN_TEXT], ['the workflow and runs from a session are taken away', o => { withoutFlow(o); withoutRunsFrom(o) }, FLOW_GONE]]
/* Presses Continue where it can be pressed, and Start Run in the dialog it opens, and waits for a run to be asked for or for the dialog to say it was not. */
async function carryOn(o, d) {
  if (await d.go.isDisabled()) return
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  await startAndSettle(dialog)
}

test('Send To holds the node chosen when the service takes away the node, the workflow or runs from a session, in any combination, says why, sends nothing, and goes ahead only on a new choice', async t => {
  for (const [what, change, why] of TAKEN_AWAY) {
    const o = await fromWorld(t)
    const d = await sendTo(o)
    await d.to.selectOption('workflow:w1')
    await d.how.selectOption('node:n2')
    change(o)
    await o.publish()
    await carryOn(o, d)
    assert.equal(o.runAsked.length, 0, what)
    assert.equal(await d.dialog.getByRole('alert').textContent(), why, what)
    assert.deepEqual([await d.to.inputValue(), await d.how.inputValue(), await d.go.isDisabled(), await d.message.count()], ['workflow:w1', 'node:n2', true, 0], what)
    assert.deepEqual(await d.how.locator('option:checked').allInnerTexts(), ['As the Node Reviewer (unavailable)'], what)
    if (why === FLOW_GONE) {
      await d.to.selectOption('ses_other')
      assert.deepEqual([await d.dialog.getByRole('alert').count(), await d.go.isDisabled(), await d.go.innerText()], [0, false, 'Send'], what)
    } else {
      await d.how.selectOption('input')
      assert.deepEqual([await d.dialog.getByRole('alert').count(), await d.go.isDisabled()], [0, false], what)
      await carryOn(o, d)
      assert.deepEqual([o.runAsked.length, 'from' in posted(o).body], [1, false], what)
    }
  }
})

test('Send To holds the workflow chosen as its input when the service takes it away, says so, keeps what was written, and sends nothing', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.message.fill('My own words')
  withoutFlow(o)
  await o.publish()
  await carryOn(o, d)
  assert.equal(o.runAsked.length, 0)
  assert.equal(await d.dialog.getByRole('alert').textContent(), FLOW_GONE)
  assert.deepEqual([await d.to.inputValue(), await d.to.locator('option:checked').allInnerTexts(), await d.message.inputValue(), await d.go.isDisabled(), await d.go.innerText()],
    ['workflow:w1', ['Implement and Review (unavailable)'], 'My own words', true, 'Continue…'])
  await d.to.selectOption('ses_other')
  assert.deepEqual([await d.dialog.getByRole('alert').count(), await d.message.inputValue(), await d.go.isDisabled()], [0, 'My own words', false])
})

test('what Send To holds comes back when the service gives back what was taken away, and a stale Continue says so and sends nothing', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n2')
  const whole = structuredClone(flowOf(o))
  withoutNode(o); withoutRunsFrom(o)
  await o.publish()
  assert.equal(await d.go.isDisabled(), true)
  o.data.knowledge.workflows = [whole, ...o.data.knowledge.workflows.filter(w => w.id !== 'w1')]
  o.data.runsFrom = true
  await o.publish()
  assert.deepEqual([await d.dialog.getByRole('alert').count(), await d.how.inputValue(), await d.go.isDisabled()], [0, 'node:n2', false])
  assert.match(await d.dialog.getByRole('status').first().textContent(), /becomes the node Reviewer/)
  await o.page.evaluate(() => { knowledge.workflows = knowledge.workflows.filter(w => w.id !== 'w1') })
  await d.go.click()
  await d.dialog.getByRole('alert').waitFor()
  assert.deepEqual([await d.dialog.getByRole('alert').textContent(), await runDialog(o, 'Implement and Review').count(), o.runAsked.length], [FLOW_GONE, 0, 0])
})

test('Send To holds a session chosen to send to when it is no longer open, says so, and sends nothing to another', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('ses_other')
  o.data.sessions = o.data.sessions.filter(s => s.id !== 'ses_other')
  await o.publish()
  assert.equal(await d.dialog.getByRole('alert').textContent(), 'That session is no longer open.')
  assert.deepEqual([await d.to.inputValue(), await d.to.locator('option:checked').allInnerTexts(), await d.go.isDisabled(), o.replied], ['ses_other', ['Reviewer elsewhere · Claude Code · idle (unavailable)'], true, []])
  await d.to.selectOption('workflow:w1')
  assert.deepEqual([await d.dialog.getByRole('alert').count(), await d.go.isDisabled()], [0, false])
})

test('Send To holds a handoff chosen when it is removed, shows it as unavailable, and sends the message as written and not one wrapped in another', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.handoff.selectOption('h2')
  const written = await d.message.inputValue()
  o.data.knowledge.handoffs = o.data.knowledge.handoffs.filter(h => h.id !== 'h2')
  await o.publish()
  assert.deepEqual([await d.handoff.inputValue(), await d.handoff.locator('option:checked').allInnerTexts(), await d.message.inputValue()], ['h2', ['Return findings (unavailable)'], written])
  await d.to.selectOption('ses_other')
  await d.go.click()
  await d.dialog.waitFor({ state: 'detached' })
  assert.deepEqual(o.replied, [{ to: 'ses_other', text: written }])
})

test('a target remembered for a session that is no longer open is not sent to in its place, and Send To opens with nothing sent', async t => {
  const o = await fromWorld(t, { sessions: [YOURS(), session('ses_other', 'Reviewer elsewhere', { effort: '' }), session('ses_third', 'Third', { effort: '' })] })
  const first = await sendTo(o)
  await first.to.selectOption('ses_other')
  await first.go.click()
  await first.dialog.waitFor({ state: 'detached' })
  o.data.sessions = o.data.sessions.filter(s => s.id !== 'ses_other')
  await o.publish()
  const again = await sendTo(o)
  assert.deepEqual([await again.to.inputValue(), await again.go.isDisabled(), o.replied.length], ['', true, 1])
})

test('a run dialog begun from a session and node holds them when the service takes away the node, the workflow or runs from a session, says why, and begins nothing', async t => {
  for (const [what, change, why] of TAKEN_AWAY) {
    const o = await fromWorld(t)
    const dialog = await openAsNode(o)
    change(o)
    await o.publish()
    if (why !== FLOW_GONE) await startAndSettle(dialog)
    assert.equal(o.runAsked.length, 0, what)
    assert.equal(await dialog.getByRole('alert').textContent(), why, what)
    assert.deepEqual([await dialog.count(), await dialog.getByRole('heading').textContent(), await dialog.locator('#run-from').count(), await dialog.getByRole('button', { name: 'Start Run' }).count()],
      [1, 'Run Implement and Review', 0, why === FLOW_GONE ? 0 : 1], what)
  }
})

test('a run dialog begun from a session and node begins nothing when the node or the workflow is taken away after the dialog was drawn, and says why', async t => {
  for (const [what, change, why] of [['the node is removed', () => { knowledge.workflows = knowledge.workflows.map(w => w.id === 'w1' ? { ...w, nodes: w.nodes.filter(n => n.id !== 'n2') } : w) }, NODE_GONE],
    ['the node becomes an end', () => { knowledge.workflows = knowledge.workflows.map(w => w.id === 'w1' ? { ...w, nodes: w.nodes.map(n => n.id === 'n2' ? { ...n, end: 'success' } : n) } : w) }, NODE_GONE],
    ['the node is replaced by another with its id', () => { knowledge.workflows = knowledge.workflows.map(w => w.id === 'w1' ? { ...w, nodes: w.nodes.map(n => n.id === 'n2' ? { ...n, label: 'Tester' } : n) } : w) }, NODE_CHANGED],
    ['the workflow is removed', () => { knowledge.workflows = knowledge.workflows.filter(w => w.id !== 'w1') }, FLOW_GONE]]) {
    const o = await fromWorld(t)
    const dialog = await openAsNode(o)
    await o.page.evaluate(change)
    await startAndSettle(dialog)
    assert.equal(o.runAsked.length, 0, what)
    assert.equal(await dialog.getByRole('alert').textContent(), why, what)
  }
})

test('an ordinary run dialog whose workflow is taken away says so and begins nothing, and one opened from Send To is not a run from the node a session was after Escape', async t => {
  const o = await fromWorld(t)
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.go.click()
  const dialog = runDialog(o, 'Implement and Review')
  await dialog.waitFor()
  withoutFlow(o)
  await o.publish()
  assert.deepEqual([await dialog.getByRole('alert').textContent(), await dialog.getByRole('button', { name: 'Start Run' }).count(), o.runAsked.length], [FLOW_GONE, 0, 0])
  await o.page.keyboard.press('Escape')
  await dialog.waitFor({ state: 'detached' })
  const next = await sendTo(o)
  assert.deepEqual([await next.to.inputValue(), await next.go.isDisabled(), o.runAsked.length], ['', true, 0])
})

test('a handoff remembered for a session that has since been removed is shown as unavailable, with the response alone as the message, and what was last used as None is kept', async t => {
  const o = await fromWorld(t)
  const first = await sendTo(o)
  await first.handoff.selectOption('h2')
  await first.to.selectOption('ses_other')
  await first.go.click()
  await first.dialog.waitFor({ state: 'detached' })
  o.data.knowledge.handoffs = o.data.knowledge.handoffs.filter(h => h.id !== 'h2')
  await o.publish()
  const again = await sendTo(o)
  assert.deepEqual([await again.handoff.inputValue(), await again.handoff.locator('option:checked').allInnerTexts(), await again.message.inputValue()],
    ['h2', ['The handoff last used (unavailable)'], 'I added the cache.\n\nDone.'])
  await again.handoff.selectOption('')
  await again.to.selectOption('ses_other')
  await again.go.click()
  await again.dialog.waitFor({ state: 'detached' })
  const none = await sendTo(o)
  assert.deepEqual([await none.handoff.inputValue(), await none.message.inputValue()], ['', 'I added the cache.\n\nDone.'])
})

/* A run begun from a session is asked for at /api/runs/from, with the label the node had when it was chosen, and never at /api/runs. */
const runsAsked = o => o.runAsked.map(a => a.url)

test('a run begun from a session whose node was renamed after the page last looked is refused by the service, the refusal is the dialog\'s own, and nothing else is posted', async t => {
  const o = await fromWorld(t)
  const dialog = await openAsNode(o)
  flowOf(o).nodes = flowOf(o).nodes.map(n => n.id === 'n2' ? { ...n, label: 'Code Reviewer' } : n)
  await dialog.getByRole('button', { name: 'Start Run' }).click()
  await dialog.getByRole('alert').waitFor()
  assert.deepEqual(runsAsked(o), ['/api/runs/from'])
  assert.deepEqual(o.runAsked[0].body.from, { node: 'n2', session: 'ses_you', label: 'Reviewer' })
  assert.deepEqual([await dialog.getByRole('alert').textContent(), await dialog.count(), await dialog.locator('#run-from').count()], [NODE_CHANGED, 1, 0])
  await o.publish()
  assert.deepEqual([await dialog.getByRole('alert').textContent(), runsAsked(o)], [NODE_CHANGED, ['/api/runs/from']])

  const bare = await fromWorld(t)
  const again = await openAsNode(bare)
  bare.refuseNext(409, '')
  await again.getByRole('button', { name: 'Start Run' }).click()
  await again.getByRole('alert').waitFor()
  assert.deepEqual([await again.getByRole('alert').textContent(), runsAsked(bare)], [NODE_CHANGED, ['/api/runs/from']])
})

test('a run begun from a session on a server that does not have /api/runs/from says so, starts no ordinary run even with the input filled, and posts nothing more', async t => {
  for (const status of [404, 405]) {
    const o = await fromWorld(t)
    const dialog = await openAsNode(o)
    await dialog.getByLabel(/^Input/).fill('Use the strict rules')
    for (const press of [1, 2]) {
      o.refuseNext(status, 'Not Here')
      await dialog.getByRole('button', { name: 'Start Run' }).click()
      await dialog.getByRole('alert').waitFor()
      assert.deepEqual([runsAsked(o), await dialog.getByRole('alert').textContent(), await dialog.count()], [Array(press).fill('/api/runs/from'), OLDER_RUN_TEXT, 1], `${status} press ${press}`)
    }
    o.refuseNext(400, ['The session is at work.'])
    await dialog.getByRole('button', { name: 'Start Run' }).click()
    await dialog.locator('.wwhy').waitFor()
    assert.deepEqual([await dialog.locator('#run-from').count(), await dialog.locator('.wwhy li').allTextContents(), await dialog.getByRole('alert').count()], [1, ['The session is at work.'], 1], `${status} then a refusal of its own`)
    assert.equal(o.runs.length, 0, String(status))
  }
})

/* Another tab of the page, on the workflows view, where the same workflow can be changed. */
async function anotherTab(o) {
  const tab = await o.page.context().browser().newPage()
  tab.setDefaultTimeout(5000)
  tab.on('pageerror', error => o.errors.push(error.message))
  await tab.goto(new URL('/#workflows', o.page.url()).href)
  await tab.waitForFunction(() => typeof live !== 'undefined' && live !== null)
  return tab
}
const TWO_NODES = { ...LOOP, nodes: [node('n1', 'Node 1', 'p1', 80, 200), node('n2', 'Node 2', 'p2', 580, 200)] }

test('a node deleted and made again with the same label in another tab is not the node an open Send To or run dialog was told to use', async t => {
  const o = await fromWorld(t, { workflows: [TWO_NODES] })
  const d = await sendTo(o)
  await d.to.selectOption('workflow:w1')
  await d.how.selectOption('node:n2')
  const tab = await anotherTab(o)
  await tab.evaluate(() => { state.wfSel = 'w1'; wfTakeOut('node', 'n2'); addNode() })
  await until(() => o.asked.filter(a => a.method === 'POST').length >= 2)
  assert.deepEqual(flowOf(o).nodes.map(n => n.label), ['Node 1', 'Node 2'])
  await o.publish()
  assert.equal(await d.dialog.getByRole('alert').textContent(), NODE_GONE)
  assert.deepEqual([await d.go.isDisabled(), o.runAsked.length], [true, 0])

  const second = await fromWorld(t, { workflows: [TWO_NODES] })
  const dialog = await openAsNode(second)
  const other = await anotherTab(second)
  await other.evaluate(() => { state.wfSel = 'w1'; wfTakeOut('node', 'n2'); addNode() })
  await until(() => second.asked.filter(a => a.method === 'POST').length >= 2)
  await second.publish()
  await startAndSettle(dialog)
  assert.deepEqual([await dialog.getByRole('alert').textContent(), second.runAsked.length], [NODE_GONE, 0])
})

test('a node the page makes has an id the workflow has not had, none of the existing ids is changed, and one made after a delete is not the one deleted', async t => {
  const o = await fromWorld(t, { workflows: [TWO_NODES] })
  const tab = await anotherTab(o)
  const ids = await tab.evaluate(() => { state.wfSel = 'w1'; const was = workflowOf('w1').nodes.map(n => n.id); wfTakeOut('node', 'n2'); addNode(); addNode(); return [was, workflowOf('w1').nodes.map(n => n.id)] })
  assert.deepEqual(ids[0], ['n1', 'n2'])
  assert.equal(ids[1][0], 'n1')
  assert.equal(ids[1].length, 3)
  for (const id of ids[1].slice(1)) assert.match(id, /^n[0-9a-f]{16}$/)
  assert.equal(new Set([...ids[0], ...ids[1]]).size, 4)
})
