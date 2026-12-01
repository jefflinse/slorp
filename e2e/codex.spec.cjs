const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { join } = require('node:path')
const { test } = require('node:test')
const { setTimeout: delay } = require('node:timers/promises')
const { chromium } = require('playwright')
const { advertise } = require('./advertised.cjs')

const at = new Date().toISOString()
const session = (id, extra = {}) => ({ id, agent: 'codex', kind: 'interactive', label: id, cwd: '/work/project', status: 'idle',
  startedAt: at, activeAt: at, lastPrompt: 'fix it', lastReply: 'fixed', used: {}, canReply: true, canStop: false, timeline: [], ...extra })
const json = (res, data, status = 200) => res.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(data))
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

async function waitUntil(check) {
  const deadline = Date.now() + 5000
  while (!check() && Date.now() < deadline) await delay(10)
  assert.ok(check(), 'Expected server request did not arrive')
}

/* A service with Codex sessions as Slorp's adapter reports them: one a terminal has, one Slorp runs, and one
   closed, with Codex's app server not running unless a test says it is. */
async function world(t, sessions = [], off = []) {
  const data = { sessions: [session('watched'), session('owned', { kind: 'background', job: 'job-owned', canStop: true }), ...sessions],
    efforts: [{ id: 'project', name: 'Project', about: '', dirs: ['/work/project'] }], items: [],
    archive: [{ ...session('closed'), endedAt: at }], summarizer: { model: 'fixture' },
    knowledge: { questions: [], context: [], routing: [], roles: [], workspaces: [], profiles: [] },
    plugins: { claude: { installed: true, enabled: true }, opencode: { installed: true, enabled: true }, codex: { installed: true, enabled: true } },
    settings: { answerPermissions: true, model: {}, prompts: { global: '', tasks: {} } },
    capabilities: { claude: { history: true, start: true, resume: true, resumeCommand: true },
      codex: { history: true, start: true, resume: true, resumeCommand: true, launchOptions: true, attach: true } } }
  advertise(data, off)
  const calls = [], events = new Set()
  const o = { data, calls }
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost')
    if (url.pathname === '/api/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream' }); res.write(': connected\n\n'); events.add(res)
      req.on('close', () => events.delete(res))
    } else if (req.method === 'GET' && url.pathname === '/api/sessions') json(res, data)
    else if (url.pathname === '/api/agents/codex/launch-options') {
      calls.push({ path: url.pathname, dir: url.searchParams.get('dir') })
      json(res, { agents: [], models: [{ id: 'gpt-x', name: 'GPT X', provider: 'openai', variants: ['low', 'high'] }], defaults: { model: 'gpt-x', variant: 'low' } })
    } else if (req.method === 'POST') {
      let text = ''; for await (const chunk of req) text += chunk
      const body = text ? JSON.parse(text) : {}
      calls.push({ path: url.pathname, body })
      if (o.post) { await o.post(url, res, body); return }
      res.writeHead(204).end()
    } else if (url.pathname.startsWith('/api/archive/')) json(res, { ...data.archive[0], timeline: [] })
    else if (url.pathname.endsWith('/past')) json(res, { days: [], closed: [], closedCount: 0 })
    else if (url.pathname === '/') { res.writeHead(200, { 'content-type': 'text/html' }); res.end(readFileSync(join(__dirname, '..', 'index.html'))) }
    else res.writeHead(404).end('Not found')
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => { server.closeAllConnections(); server.close() })
  const browser = await chromium.launch({ headless: true })
  t.after(() => browser.close())
  const page = await browser.newPage({ viewport: { width: 1500, height: 1000 } })
  page.setDefaultTimeout(5000)
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  t.after(() => assert.deepEqual(errors, []))
  await page.goto(`http://127.0.0.1:${server.address().port}/#sessions`)
  await page.waitForFunction(() => document.querySelector('#tools').textContent.includes('live · fixture'))
  o.page = page
  o.tick = async () => {
    const response = page.waitForResponse(r => r.url().endsWith('/api/sessions'))
    for (const res of events) res.write('data: changed\n\n')
    await response
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  }
  o.select = id => page.locator(`[data-act="actSel"][data-id="${id}"]`).click()
  o.toast = page.locator('#toast')
  return o
}

test('the reply box says a Codex reply is sent at once and joins a turn under way', async t => {
  const o = await world(t)
  await o.select('watched')
  await o.page.locator('.pane.detail').getByText('Sent as soon as you press Send; if the session is working, it joins what it is doing.').waitFor()
})

test('a Codex prompt offers only what Codex can be told', async t => {
  const question = { id: 'q1', tool: 'Question', summary: 'Which?', question: true, ordered: true, answerable: true, noDismiss: true, noDenyNote: true, noDeny: true,
    input: JSON.stringify({ questions: [{ question: 'Which fixture option?', options: [{ label: 'Alpha' }, { label: 'Beta' }] }] }), at }
  const command = { id: 'p1', tool: 'Bash', summary: 'ls', input: 'ls\n\nin /work', answerable: true, noDismiss: true, noDenyNote: true, denyLabel: 'Deny and stop the turn', at }
  const o = await world(t, [session('asking', { status: 'waiting', waitingFor: 'question', pending: question }),
    session('commanding', { status: 'waiting', waitingFor: 'permission prompt', pending: command })])
  await o.select('asking')
  const pane = o.page.locator('.pane.detail')
  await pane.getByText('Which fixture option?').waitFor()
  assert.equal(await pane.getByRole('button', { name: 'Dismiss', exact: true }).count(), 0)
  await o.select('commanding')
  await pane.getByRole('button', { name: 'Allow Once', exact: true }).waitFor()
  assert.equal(await pane.getByRole('button', { name: 'Deny and stop the turn', exact: true }).count(), 1)
  assert.equal(await pane.getByPlaceholder('If you deny, you can tell it why…').count(), 0)
  await pane.getByRole('button', { name: 'Deny and stop the turn', exact: true }).click()
  await waitUntil(() => o.calls.some(c => c.path === '/api/permissions/p1'))
  assert.deepEqual(o.calls.find(c => c.path === '/api/permissions/p1').body, { behavior: 'deny', message: '' })
  o.data.sessions.find(s => s.id === 'commanding').pending = { ...command, id: 'p2', denyLabel: undefined, noDeny: true }
  await o.tick()
  await pane.getByText('To deny it, answer in the terminal.').waitFor()
  assert.equal(await pane.getByRole('button', { name: /^Deny/ }).count(), 0)
})

test('starting Codex while its app server is down needs the choice to start it', async t => {
  const o = await world(t)
  await o.page.locator('#tools').getByRole('button', { name: 'New Session', exact: true }).click()
  const dialog = o.page.getByRole('dialog', { name: 'New Session' })
  await dialog.locator('[name="dir"]').fill('/work/project')
  await dialog.locator('[name="prompt"]').fill('Do the work')
  await dialog.getByRole('button', { name: 'Codex', exact: true }).click()
  await dialog.locator('select[name="model"] option[value="gpt-x"]').waitFor({ state: 'attached' })
  const start = dialog.getByRole('button', { name: 'Start Session', exact: true })
  assert.equal(await start.isDisabled(), true)
  await dialog.getByText('Codex is not running. Choose to start it').waitFor()
  await dialog.locator('[name="variant"]').selectOption('high')
  await dialog.locator('[name="startRuntime"]').check()
  await start.click()
  await waitUntil(() => o.calls.some(c => c.path === '/api/sessions'))
  const { requestId, ...body } = o.calls.find(c => c.path === '/api/sessions').body
  assert.match(requestId, uuid)
  assert.equal(body.agent, 'codex')
  assert.equal(body.startRuntime, true)
  assert.equal(body.variant, 'high')
  assert.equal(body.model, '')
})

test('with its app server up, a Codex start asks no consent', async t => {
  const o = await world(t)
  o.data.plugins.codex.running = true
  await o.tick()
  await o.page.locator('#tools').getByRole('button', { name: 'New Session', exact: true }).click()
  const dialog = o.page.getByRole('dialog', { name: 'New Session' })
  await dialog.locator('[name="dir"]').fill('/work/project')
  await dialog.locator('[name="prompt"]').fill('Do the work')
  await dialog.getByRole('button', { name: 'Codex', exact: true }).click()
  await dialog.locator('select[name="model"] option[value="gpt-x"]').waitFor({ state: 'attached' })
  assert.equal(await dialog.locator('[name="startRuntime"]').count(), 0)
  await dialog.getByRole('button', { name: 'Start Session', exact: true }).click()
  await waitUntil(() => o.calls.some(c => c.path === '/api/sessions'))
  assert.equal(o.calls.find(c => c.path === '/api/sessions').body.startRuntime, undefined)
})

test('reopening while Codex is down is refused until consented to, under a new request id', async t => {
  const o = await world(t)
  o.post = async (url, res, body) => {
    if (!url.pathname.endsWith('/resume')) { res.writeHead(204).end(); return }
    if (!body.startRuntime) { json(res, { sessionId: 'closed', error: 'Codex is not running', code: 'runtime_absent' }, 409); return }
    json(res, { sessionId: 'closed' }, 202)
  }
  if (!await o.page.locator('[data-act="actSel"][data-id="closed"]').count()) await o.page.locator('[data-act="collapse"][data-key="act:closed"]').click()
  await o.select('closed')
  await o.page.getByRole('textbox', { name: 'Reopen prompt' }).fill('carry on')
  await o.page.getByRole('button', { name: 'Reopen in the Background' }).click()
  await o.toast.getByRole('button', { name: 'Start Codex and Reopen' }).click()
  await waitUntil(() => o.calls.filter(c => c.path.endsWith('/resume')).length === 2)
  const [first, second] = o.calls.filter(c => c.path.endsWith('/resume')).map(c => c.body)
  assert.equal(first.startRuntime, undefined)
  assert.equal(second.startRuntime, true)
  assert.equal(second.prompt, 'carry on')
  assert.notEqual(first.requestId, second.requestId)
})

test('a Stop whose interrupt Codex did not confirm says so', async t => {
  const o = await world(t)
  o.post = async (url, res) => {
    if (url.pathname.endsWith('/stop')) json(res, { outcome: 'released', interrupted: false })
    else res.writeHead(204).end()
  }
  await o.select('owned')
  await o.page.locator('#acts > summary').click()
  const stop = o.page.getByRole('button', { name: 'Stop Session', exact: true })
  assert.match(await stop.getAttribute('title'), /Interrupts its turn and lets go of it/)
  await stop.click()
  await o.toast.getByText('a terminal attached to it keeps it open').waitFor()
  await o.toast.getByRole('button', { name: 'Stop', exact: true }).click()
  await o.toast.getByText('could not confirm Codex stopped its turn').waitFor()
})

test('Settings shows how Codex stands and turns it off', async t => {
  const o = await world(t)
  o.data.plugins.codex = { installed: true, enabled: true, running: true, version: '0.172.0', daemon: 'slorp' }
  await o.tick()
  await o.page.getByRole('button', { name: 'Settings', exact: true }).click()
  await o.page.locator('#main .kbnav').getByRole('button', { name: /^Integrations|^Agents/ }).first().click()
  const card = o.page.locator('#main .card[data-plugin="codex"]')
  await card.getByText('connected').waitFor()
  await card.getByText('carries Slorp\'s name').waitFor()
  await card.getByText('codex exec').waitFor()
  await card.getByRole('button', { name: 'Turn Off', exact: true }).click()
  await waitUntil(() => o.calls.some(c => c.path === '/api/settings'))
  assert.deepEqual(o.calls.find(c => c.path === '/api/settings').body, { codexOff: true })
})

test('a Codex start is filled with a profile\'s sandbox and approvals, keeps a sandbox from going without approvals, sends what is set, and shows the service\'s refusal', async t => {
  const o = await world(t)
  o.data.plugins.codex.running = true
  o.data.knowledge.profiles = [{ id: 'p1', name: 'Builds', engine: 'codex', default: true, dir: '/work/project', codexSandbox: 'workspace-write', codexApprovals: 'never' },
    { id: 'p2', name: 'Plain', engine: 'codex', dir: '/work/project' }]
  await o.tick()
  await o.page.locator('#tools').getByRole('button', { name: 'New Session', exact: true }).click()
  const dialog = o.page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  const choices = name => field(name).locator('option').allInnerTexts()
  const off = name => field(name).locator('option:disabled').allInnerTexts()
  await dialog.locator('select[name="model"] option[value="gpt-x"]').waitFor({ state: 'attached' })
  assert.deepEqual([await field('sandbox').inputValue(), await field('approvals').inputValue(), await choices('sandbox'), await choices('approvals'), await off('approvals')],
    ['workspace-write', 'never', ['As Configured', 'Read Only', 'Workspace Write'], ['As Configured', 'Ask You', 'Auto-review', 'Never Ask'], ['As Configured']])
  assert.equal(await field('permissionMode').count(), 0)
  await field('prompt').fill('Do the work')
  const start = dialog.getByRole('button', { name: 'Start Session', exact: true })
  await start.click()
  await waitUntil(() => o.calls.some(c => c.path === '/api/sessions'))
  const { requestId, ...body } = o.calls.find(c => c.path === '/api/sessions').body
  assert.match(requestId, uuid)
  assert.deepEqual(body, { agent: 'codex', dir: '/work/project', name: '', prompt: 'Do the work', role: '', effort: '', model: '', variant: '', codexSandbox: 'workspace-write', codexApprovals: 'never' })

  await o.page.locator('#tools').getByRole('button', { name: 'New Session', exact: true }).click()
  await field('profile').selectOption('p2')
  assert.deepEqual([await field('sandbox').inputValue(), await field('approvals').inputValue(), await off('approvals')], ['', '', []])
  await field('sandbox').selectOption('read-only')
  assert.deepEqual([await field('approvals').inputValue(), await off('approvals')], ['ask', ['As Configured']])
  await field('approvals').selectOption('auto-review')
  await field('sandbox').selectOption('')
  assert.deepEqual([await field('approvals').inputValue(), await off('approvals')], ['auto-review', []])
  await field('sandbox').selectOption('workspace-write')
  assert.equal(await field('approvals').inputValue(), 'auto-review')

  o.post = async (url, res) => { res.writeHead(400, { 'content-type': 'text/plain' }).end('codexSandbox needs codexApprovals') }
  await field('prompt').fill('Do more')
  await start.click()
  await o.toast.getByText('Could not start session: Request failed (400): codexSandbox needs codexApprovals. Try again.').waitFor()
  assert.equal(await dialog.count(), 1)
  const sent = o.calls.filter(c => c.path === '/api/sessions').at(-1).body
  assert.deepEqual([sent.codexSandbox, sent.codexApprovals], ['workspace-write', 'auto-review'])
  await field('sandbox').selectOption('')
  await field('approvals').selectOption('')
  o.post = null
  await start.click()
  await waitUntil(() => o.calls.filter(c => c.path === '/api/sessions').length === 3)
  const plain = o.calls.filter(c => c.path === '/api/sessions').at(-1).body
  assert.deepEqual([Object.hasOwn(plain, 'codexSandbox'), Object.hasOwn(plain, 'codexApprovals')], [false, false])
})

/* A profile whose Codex sandbox and approvals a service that does not take them would ignore, and the dialog
   opened from it. */
async function startFromBuilds(o) {
  o.data.plugins.codex.running = true
  o.data.knowledge.profiles = [{ id: 'p1', name: 'Builds', engine: 'codex', default: true, dir: '/work/project', codexSandbox: 'read-only', codexApprovals: 'ask' }]
  await o.tick()
  await o.page.locator('#tools').getByRole('button', { name: 'New Session', exact: true }).click()
  const dialog = o.page.getByRole('dialog', { name: 'New Session' })
  await dialog.locator('select[name="model"] option[value="gpt-x"]').waitFor({ state: 'attached' })
  return { dialog, field: name => dialog.locator(`[name="${name}"]`), start: dialog.getByRole('button', { name: 'Start Session', exact: true }) }
}
const startsSent = o => o.calls.filter(c => c.path === '/api/sessions').map(c => { const { requestId, ...body } = c.body; return body })

test('with no Codex permissions in the service, the New Session dialog has no Sandbox or Approvals, and a profile that sets them sends neither', async t => {
  const o = await world(t, [], ['codex'])
  const { field, start } = await startFromBuilds(o)
  assert.deepEqual([await field('model').count(), await field('sandbox').count(), await field('approvals').count(), await field('permissionMode').count()], [1, 0, 0, 0])
  await field('prompt').fill('Do the work')
  await start.click()
  await waitUntil(() => startsSent(o).length === 1)
  assert.deepEqual(startsSent(o), [{ agent: 'codex', dir: '/work/project', name: '', prompt: 'Do the work', role: '', effort: '', model: '', variant: '' }])
})

test('a Codex sandbox and approvals are not sent when the service stops taking them between the dialog being drawn and the request', async t => {
  const o = await world(t)
  const { field, start } = await startFromBuilds(o)
  assert.deepEqual([await field('sandbox').inputValue(), await field('approvals').inputValue()], ['read-only', 'ask'])
  await field('prompt').fill('Do the work')
  await o.page.evaluate(() => { capabilities.codex.permissions = undefined })
  await start.click()
  await waitUntil(() => startsSent(o).length === 1)
  assert.deepEqual(startsSent(o), [{ agent: 'codex', dir: '/work/project', name: '', prompt: 'Do the work', role: '', effort: '', model: '', variant: '' }])
})
