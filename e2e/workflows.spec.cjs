const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { join } = require('node:path')
const { test } = require('node:test')
const { pathToFileURL } = require('node:url')
const { chromium } = require('playwright')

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

/* A service that keeps workflows as Slorp's does, refuses one for what Slorp refuses one for, and records every
   request made of them. A test can set the check's problems for a workflow, have the next save refused with a
   reason or held until it is let go, hold each read of the sessions with what it had when it was asked for until
   it is let go, and publish a snapshot. The page fails the test on any page or console error. */
async function world(t, { workflows = [], problems = {}, bare = false, demo = false } = {}) {
  const data = { sessions: [], items: [], efforts: [], journal: [], summarizer: { model: 'lab/fixture-model' }, capabilities: {}, actions: [], settings: {},
    knowledge: { questions: [], context: [], routing: [], roles: [], workspaces: [], profiles: structuredClone(PROFILES), handoffs: structuredClone(HANDOFFS), phrases: structuredClone(PHRASES), workflows: structuredClone(workflows) },
    problems: structuredClone(problems) }
  if (bare) { delete data.knowledge.workflows; delete data.problems }
  const o = { data, asked: [], seq: workflows.length, refuse: '', hold: false, release: null, holdReads: false, heldReads: [], events: [], errors: [], allowed: [] }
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
    return ''
  }
  const keep = (w, id) => ({ ...w, id, name: w.name.trim(), about: (w.about || '').trim(), nodes: w.nodes.map(n => ({ ...n, label: n.label.trim() })) })
  const server = createServer(async (req, res) => {
    const json = (code, v) => { res.writeHead(code, { 'content-type': 'application/json' }); res.end(JSON.stringify(v)) }
    const refuse = why => { res.writeHead(400, { 'content-type': 'text/plain' }); res.end(why) }
    const one = /^\/api\/workflows\/([^/]+)$/.exec(req.url)
    if (req.url === '/api/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream' }); res.write(': connected\n\n'); o.events.push(res)
    } else if (req.url === '/api/sessions' && req.method === 'GET') {
      const body = JSON.stringify(data)
      if (o.holdReads) await new Promise(resolve => { o.heldReads.push(resolve) })
      res.writeHead(200, { 'content-type': 'application/json' }); res.end(body)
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
  const o = await world(t, { workflows: [{ ...LOOP, nodes: [node('n1', 'Implementer', 'p1', 80, 200), node('n2', 'Reviewer', 'p2', 1500, 960)] }] })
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
  assert.deepEqual(await dragBy('Reviewer', 400, 100), { drawn: [1800 - 196, 1100 - 72], sent: [1800 - 196, 1100 - 72] })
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
