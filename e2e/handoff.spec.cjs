const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { join } = require('node:path')
const { test } = require('node:test')
const { chromium } = require('playwright')

const REVIEW = 'The builder has finished. Please review this and report:\n\n---\n{{response}}\n---'
const wrapped = said => REVIEW.replace('{{response}}', () => said)
const CHANGES = { id: 'ph1', name: 'changes_required', text: 'CHANGES REQUIRED' }, APPROVED = { id: 'ph2', name: 'work_approved', text: 'WORK APPROVED' }
const ASKS = 'Review this:\n{{response}}\n\nIf changes are needed, end with {{phrases.changes_required}}; if not, with {{ phrases.work_approved }}.'
const asking = said => `Review this:\n${said}\n\nIf changes are needed, end with CHANGES REQUIRED; if not, with WORK APPROVED.`

/* A service with a builder that has said something, a reviewer in the same effort, a session elsewhere and one
   that cannot be replied to. It keeps handoffs and phrases as Slorp's does, refuses a phrase for what Slorp's
   refuses one for, and records what is sent to each session and each request made of a phrase. */
async function world(t, { handoffs = [], phrases = [], skills = [], profiles = [] } = {}) {
  const at = new Date().toISOString()
  const session = (id, label, more) => ({ id, agent: 'claude', kind: 'background', label, cwd: '/work/app', branch: 'feature', status: 'idle', startedAt: at, activeAt: at,
    lastPrompt: '', lastReply: '', used: {}, canReply: true, timeline: [], effort: 'e1', ...more })
  const builder = session('ses_builder', 'Builder', { lastPrompt: 'Build the cache', lastReply: 'Done. I added the cache.\n\nIt costs $& and renders {{prompt}} as written.' })
  const reviewer = session('ses_reviewer', 'Reviewer', { agent: 'opencode', lastReply: 'Two problems found.' })
  const data = { sessions: [builder, reviewer, session('ses_other', 'Elsewhere', { effort: '' }), session('ses_mute', 'Unanswerable', { canReply: false })], items: [],
    efforts: [{ id: 'e1', name: 'Cache', dirs: ['/work/app'] }], knowledge: { questions: [], context: [], routing: [], roles: [], workspaces: [], profiles: structuredClone(profiles), handoffs: structuredClone(handoffs), phrases: structuredClone(phrases), skills: structuredClone(skills) },
    journal: [], plugins: { claude: { installed: true, enabled: true }, opencode: { installed: true, enabled: true } }, summarizer: { model: 'lab/fixture-model' }, capabilities: { opencode: { start: true, launchOptions: true } }, actions: [], settings: {} }
  /* whole is all of what the builder last said, as its record has it, and why what keeps the record from being read. */
  const world = { data, builder, reviewer, sent: [], started: [], asked: [], seq: 0, whole: '', why: '', reads: 0, release: null }
  const read = async req => { let body = ''; for await (const chunk of req) body += chunk; return JSON.parse(body || '{}') }
  /* The handoff whose text names a phrase of this name, if any. */
  const usedBy = name => data.knowledge.handoffs.find(h => [...h.text.matchAll(/\{\{\s*phrases\.(\w+)\s*\}\}/g)].some(m => m[1] === name))
  /* Why a phrase, or a new one when p is null, could not be given what said holds. */
  const refusal = (p, said) => {
    const others = data.knowledge.phrases.filter(o => o !== p)
    if ('name' in said) {
      if (!/^[a-z][a-z0-9_]{0,39}$/.test(said.name)) return 'a phrase name is up to 40 lower-case letters, digits and underscores, starting with a letter'
      if (others.some(o => o.name === said.name)) return 'a phrase already has that name'
      const user = p && said.name !== p.name && usedBy(p.name)
      if (user) return `the handoff "${user.name}" uses that phrase`
    }
    if ('text' in said) {
      if (!said.text.trim()) return 'a phrase needs some text'
      if (/[\r\n]/.test(said.text)) return 'a phrase is one line'
      if ([...said.text].length > 200) return 'a phrase is at most 200 characters'
      if (others.some(o => o.text.toLowerCase() === said.text.toLowerCase())) return 'another phrase already says that'
    }
    return ''
  }
  const server = createServer(async (req, res) => {
    const json = (code, v) => { res.writeHead(code, { 'content-type': 'application/json' }); res.end(JSON.stringify(v)) }
    const kept = data.knowledge.handoffs, one = /^\/api\/handoffs\/([^/]+)$/.exec(req.url), reply = /^\/api\/sessions\/([^/]+)\/reply$/.exec(req.url)
    const phrase = /^\/api\/phrases\/([^/]+)$/.exec(req.url), refuse = why => { res.writeHead(400, { 'content-type': 'text/plain' }); res.end(why) }
    if (req.url === '/api/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream' }); res.write(': connected\n\n')
    } else if (req.url.startsWith('/api/agents/opencode/launch-options')) {
      json(200, { agents: [], models: [], defaults: { agentName: '', model: '', variant: '' } })
    } else if (req.url === '/api/sessions' && req.method === 'GET') {
      json(200, data)
    } else if (req.url === '/api/sessions' && req.method === 'POST') {
      world.started.push(await read(req)); json(200, { sessionId: 'ses_new' })
    } else if (req.url === '/api/sessions/ses_builder/response') {
      world.reads++
      await new Promise(resolve => { if (world.hold) world.release = resolve; else resolve() })
      json(200, world.why ? { text: builder.lastReply, whole: false, why: world.why } : { text: world.whole, whole: true })
    } else if (reply && req.method === 'POST') {
      world.sent.push({ to: reply[1], ...(await read(req)) }); json(202, {})
    } else if (req.url === '/api/handoffs' && req.method === 'POST') {
      const said = await read(req)
      if (kept.some(h => h.name.toLowerCase() === said.name.trim().toLowerCase())) { res.writeHead(400); res.end('a handoff already has that name'); return }
      const made = { id: `h${++world.seq}`, name: said.name.trim(), text: said.text.trim() }
      kept.push(made); json(200, { id: made.id })
    } else if (one && req.method === 'POST') {
      Object.assign(kept.find(h => h.id === one[1]), await read(req)); res.writeHead(204); res.end()
    } else if (one && req.method === 'DELETE') {
      kept.splice(kept.findIndex(h => h.id === one[1]), 1); res.writeHead(204); res.end()
    } else if (req.url === '/api/phrases' && req.method === 'POST') {
      const said = await read(req)
      world.asked.push({ method: 'POST', url: req.url, body: said })
      const why = refusal(null, { name: said.name ?? '', text: said.text ?? '' })
      if (why) { refuse(why); return }
      const made = { id: `ph${++world.seq}`, name: said.name, text: said.text }
      data.knowledge.phrases.push(made); json(200, { id: made.id })
    } else if (phrase && req.method === 'POST') {
      const said = await read(req), p = data.knowledge.phrases.find(x => x.id === phrase[1])
      world.asked.push({ method: 'POST', url: req.url, body: said })
      const why = p ? refusal(p, said) : 'there is no such phrase'
      if (why) { refuse(why); return }
      Object.assign(p, said); res.writeHead(204); res.end()
    } else if (phrase && req.method === 'DELETE') {
      const p = data.knowledge.phrases.find(x => x.id === phrase[1]), user = p && usedBy(p.name)
      world.asked.push({ method: 'DELETE', url: req.url, body: null })
      if (!p) { refuse('there is no such phrase'); return }
      if (user) { refuse(`the handoff "${user.name}" uses that phrase`); return }
      data.knowledge.phrases.splice(data.knowledge.phrases.indexOf(p), 1); res.writeHead(204); res.end()
    } else {
      res.setHeader('content-type', 'text/html'); res.end(readFileSync(join(__dirname, '..', 'index.html')))
    }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => { server.closeAllConnections(); server.close() })
  const browser = await chromium.launch({ headless: true })
  t.after(() => browser.close())
  const page = await browser.newPage({ viewport: { width: 1500, height: 900 } })
  await page.addInitScript(() => {
    window.copied = []
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: async text => { window.copied.push(text) } } })
  })
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  t.after(() => assert.deepEqual(errors, []))
  await page.goto(`http://127.0.0.1:${server.address().port}/#sessions`)
  await page.waitForFunction(() => typeof live !== 'undefined' && live !== null)
  const dialog = page.locator('#modal .modal')
  /* Opens a session's page and then its Send To dialog. */
  const sendFrom = async id => {
    await page.evaluate(id => { state.actSel = id; render() }, id)
    await page.getByRole('button', { name: 'Send To…', exact: true }).click()
    await dialog.getByRole('heading', { name: 'Send To Another Session' }).waitFor()
  }
  /* Opens Settings at its Handoffs section. */
  const settings = async () => {
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page.locator('#main .kbnav').getByRole('button', { name: /^Handoffs/ }).click()
  }
  return Object.assign(world, { page, dialog, sendFrom, settings, toast: page.locator('#toast'), message: dialog.locator('textarea'),
    handoff: dialog.getByLabel('Handoff', { exact: true }), to: dialog.getByLabel('Send to', { exact: true }), send: dialog.locator('button.go') })
}

test('a handoff is added with a message to start from, changed, and removed under Settings', async t => {
  const o = await world(t)
  await o.page.getByRole('button', { name: 'Settings', exact: true }).click()
  await o.page.locator('#main .kbnav').getByRole('button', { name: /^Handoffs/ }).click()
  await o.page.locator('#main').getByText('No handoffs yet.').waitFor()
  await o.page.getByLabel('Name', { exact: true }).fill('Review Request')
  await o.page.getByRole('button', { name: 'Add Handoff' }).click()
  const form = o.page.locator('#main form[data-form="handoff"]')
  await form.waitFor()
  assert.match(await form.locator('textarea').inputValue(), /\{\{response\}\}/)
  await form.getByLabel('Handoff name').fill('Review')
  await form.locator('textarea').fill(REVIEW)
  await form.getByRole('button', { name: 'Save' }).click()
  await o.toast.getByText('Saved').waitFor()
  assert.deepEqual(o.data.knowledge.handoffs, [{ id: 'h1', name: 'Review', text: REVIEW }])
  await o.page.locator('#main .card[data-handoff="h1"] .nm').getByText('Review', { exact: true }).waitFor()
  assert.equal(await form.locator('textarea').inputValue(), REVIEW)
  await o.page.locator('#main .card[data-handoff="h1"]').getByRole('button', { name: 'Remove' }).click()
  await o.page.locator('#main').getByText('No handoffs yet.').waitFor()
  assert.deepEqual(o.data.knowledge.handoffs, [])
})

test('a phrase is added, has its text changed, is renamed, and is removed under Settings, the service told only what changed', async t => {
  const o = await world(t)
  await o.settings()
  const main = o.page.locator('#main'), adding = main.locator('form[data-form="phrases"]')
  await main.getByText('No phrases yet.').waitFor()
  await adding.getByLabel('New phrase name').fill('changes_required')
  await adding.getByLabel('New phrase text').fill('CHANGES REQUIRED')
  await adding.getByRole('button', { name: 'Add Phrase' }).click()
  const card = main.locator('.card[data-phrase="ph1"]'), nm = card.locator('.nm'), says = card.locator('.why')
  await card.waitFor()
  assert.deepEqual([await nm.textContent(), await says.textContent()], ['{{phrases.changes_required}}', 'CHANGES REQUIRED'])
  assert.deepEqual([await adding.getByLabel('New phrase name').inputValue(), await adding.getByLabel('New phrase text').inputValue()], ['', ''])

  await card.getByRole('button', { name: 'Edit' }).click()
  const form = main.locator('form[data-form="phrase"]'), name = form.getByLabel('Phrase name', { exact: true }), text = form.getByLabel('Phrase text', { exact: true })
  const save = () => form.getByRole('button', { name: 'Save' }).click()
  await text.fill('CHANGES ARE REQUIRED')
  await save()
  await says.getByText('CHANGES ARE REQUIRED', { exact: true }).waitFor()
  await name.fill('needs_changes')
  await save()
  await nm.getByText('{{phrases.needs_changes}}', { exact: true }).waitFor()
  await name.fill('changes_required')
  await text.fill('CHANGES REQUIRED')
  await save()
  await nm.getByText('{{phrases.changes_required}}', { exact: true }).waitFor()
  assert.equal(await says.textContent(), 'CHANGES REQUIRED')
  assert.deepEqual(o.data.knowledge.phrases, [CHANGES])
  await save()
  await card.getByRole('button', { name: 'Remove' }).click()
  await main.getByText('No phrases yet.').waitFor()
  assert.deepEqual(o.data.knowledge.phrases, [])
  assert.deepEqual(o.asked, [
    { method: 'POST', url: '/api/phrases', body: { name: 'changes_required', text: 'CHANGES REQUIRED' } },
    { method: 'POST', url: '/api/phrases/ph1', body: { text: 'CHANGES ARE REQUIRED' } },
    { method: 'POST', url: '/api/phrases/ph1', body: { name: 'needs_changes' } },
    { method: 'POST', url: '/api/phrases/ph1', body: { name: 'changes_required', text: 'CHANGES REQUIRED' } },
    { method: 'DELETE', url: '/api/phrases/ph1', body: null },
  ])
})

test('a phrase a handoff names is not renamed or removed: the service\'s reason is shown and the phrase stays as it was', async t => {
  const o = await world(t, { phrases: [CHANGES, APPROVED], handoffs: [{ id: 'h1', name: 'Review Request', text: ASKS }] })
  await o.settings()
  const main = o.page.locator('#main'), card = main.locator('.card[data-phrase="ph1"]')
  const shown = async () => [await card.locator('.nm').textContent(), await card.locator('.why').textContent()]
  await card.getByRole('button', { name: 'Remove' }).click()
  await o.toast.getByText('That did not work: the handoff "Review Request" uses that phrase', { exact: true }).waitFor()
  assert.deepEqual(await shown(), ['{{phrases.changes_required}}', 'CHANGES REQUIRED'])

  /* Its text may still be changed. */
  await card.getByRole('button', { name: 'Edit' }).click()
  const form = main.locator('form[data-form="phrase"]'), name = form.getByLabel('Phrase name', { exact: true })
  await form.getByLabel('Phrase text', { exact: true }).fill('NEEDS CHANGES')
  await form.getByRole('button', { name: 'Save' }).click()
  await o.toast.getByText('Saved', { exact: true }).waitFor()
  await card.locator('.why').getByText('NEEDS CHANGES', { exact: true }).waitFor()
  await name.fill('needs_changes')
  await form.getByRole('button', { name: 'Save' }).click()
  await o.toast.getByText('That did not work: the handoff "Review Request" uses that phrase', { exact: true }).waitFor()
  assert.deepEqual(await shown(), ['{{phrases.changes_required}}', 'NEEDS CHANGES'])
  assert.equal(await name.inputValue(), 'needs_changes')
  assert.deepEqual(o.data.knowledge.phrases, [{ ...CHANGES, text: 'NEEDS CHANGES' }, APPROVED])
  assert.deepEqual(o.asked, [
    { method: 'DELETE', url: '/api/phrases/ph1', body: null },
    { method: 'POST', url: '/api/phrases/ph1', body: { text: 'NEEDS CHANGES' } },
    { method: 'POST', url: '/api/phrases/ph1', body: { name: 'needs_changes' } },
  ])

  /* The line under the handoff's box names the phrases. */
  await main.locator('.card[data-handoff="h1"]').getByRole('button', { name: 'Edit' }).click()
  const line = main.locator('form[data-form="handoff"] .send > span').first()
  await line.waitFor()
  assert.match(await line.textContent(), /\{\{branch\}\} is the branch it is on\. In a workflow, \{\{input\}\} is what its run was started with, as is \{\{prompt\}\} in its opening handoff\. \{\{phrases\.changes_required\}\} and \{\{phrases\.work_approved\}\} are the phrases above\.$/)
})

test('a handoff that names a phrase sends the phrase\'s text through Send To', async t => {
  const o = await world(t, { phrases: [CHANGES, APPROVED], handoffs: [{ id: 'h1', name: 'Review Request', text: ASKS }, { id: 'h2', name: 'Review', text: REVIEW }] })
  await o.sendFrom('ses_builder')
  assert.equal(await o.message.inputValue(), asking(o.builder.lastReply))
  await o.handoff.selectOption('h2')
  assert.equal(await o.message.inputValue(), wrapped(o.builder.lastReply))
  await o.handoff.selectOption('h1')
  assert.equal(await o.message.inputValue(), asking(o.builder.lastReply))
  await o.to.selectOption('ses_reviewer')
  await o.send.click()
  await o.toast.getByText('Sent to Reviewer').waitFor()
  assert.deepEqual(o.sent, [{ to: 'ses_reviewer', text: asking(o.builder.lastReply) }])
})

test('from a service that sends no phrases, handoffs are still listed and drawn in Send To', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Review Request', text: ASKS }] })
  delete o.data.knowledge.phrases
  await o.page.evaluate(() => refresh(true))
  await o.sendFrom('ses_builder')
  assert.equal(await o.message.inputValue(), ASKS.replace('{{response}}', () => o.builder.lastReply))
  await o.dialog.getByRole('button', { name: 'Cancel' }).click()
  await o.settings()
  await o.page.locator('#main').getByText('No phrases yet.').waitFor()
  await o.page.locator('#main .card[data-handoff="h1"]').waitFor()
})

test('the page fills in every case of testdata/handoff-cases.json as it says', async t => {
  const cases = JSON.parse(readFileSync(join(__dirname, '..', 'testdata', 'handoff-cases.json'), 'utf8')).fill
  assert.ok(Array.isArray(cases) && cases.length > 0, 'testdata/handoff-cases.json has no cases')
  const o = await world(t)
  const got = await o.page.evaluate(cases => {
    const had = [knowledge.phrases, knowledge.skills]
    try {
      return cases.map(({ text, vars: v, phrases, skills, agent }) => {
        knowledge.phrases = phrases || []
        knowledge.skills = (skills || []).map(name => ({ name, description: '', body: '' }))
        return handoffText(text, { lastReply: v.response, lastPrompt: v.prompt, label: v.session, cwd: v.directory, branch: v.branch }, agent || 'claude')
      })
    } finally { [knowledge.phrases, knowledge.skills] = had }
  }, cases)
  assert.deepEqual(cases.map((c, i) => ({ name: c.name, want: c.want, got: got[i] })).filter(c => c.got !== c.want), [])
})

test('a response is sent to another session wrapped in the handoff chosen, once it has somewhere to go', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Review', text: REVIEW }, { id: 'h2', name: 'Fix', text: 'From {{session}} on {{branch}} in {{directory}}, asked "{{prompt}}":\n{{response}}\n{{unknown}}' }] })
  await o.sendFrom('ses_builder')
  assert.equal(await o.message.inputValue(), wrapped(o.builder.lastReply))
  assert.equal(await o.to.inputValue(), '')
  assert.ok(await o.send.isDisabled())
  assert.deepEqual(await o.to.locator('option').allTextContents().then(all => all.map(x => x.split(' · ')[0])), ['Choose a Session…', 'Reviewer', 'Elsewhere', 'A New Session…'])
  assert.deepEqual(await o.to.locator('optgroup').evaluateAll(all => all.map(g => g.label)), ['In Cache', 'Elsewhere'])

  await o.handoff.selectOption('h2')
  assert.equal(await o.message.inputValue(), `From Builder on feature in /work/app, asked "Build the cache":\n${o.builder.lastReply}\n{{unknown}}`)
  await o.handoff.selectOption('')
  assert.equal(await o.message.inputValue(), o.builder.lastReply)
  await o.handoff.selectOption('h1')
  await o.message.fill(`${await o.message.inputValue()}\n\nBe strict.`)
  await o.to.selectOption('ses_reviewer')
  assert.equal(await o.message.inputValue(), `${wrapped(o.builder.lastReply)}\n\nBe strict.`)
  await o.send.click()
  await o.toast.getByText('Sent to Reviewer').waitFor()
  assert.deepEqual(o.sent, [{ to: 'ses_reviewer', text: `${wrapped(o.builder.lastReply)}\n\nBe strict.` }])
  assert.equal(await o.dialog.count(), 0)

  /* From the builder again, the same handoff and session are offered; from the reviewer, the builder is. */
  await o.sendFrom('ses_builder')
  assert.deepEqual([await o.handoff.inputValue(), await o.to.inputValue()], ['h1', 'ses_reviewer'])
  await o.dialog.getByRole('button', { name: 'Cancel' }).click()
  await o.sendFrom('ses_reviewer')
  assert.equal(await o.to.inputValue(), 'ses_builder')
  await o.handoff.selectOption('')
  await o.message.press('ControlOrMeta+Enter')
  await o.toast.getByText('Sent to Builder').waitFor()
  assert.deepEqual(o.sent[1], { to: 'ses_builder', text: 'Two problems found.' })
})

test('with no handoffs a response goes as it was written, and to a new session as its prompt', async t => {
  const o = await world(t)
  o.data.sessions = [o.builder]
  await o.page.evaluate(() => refresh(true))
  await o.sendFrom('ses_builder')
  await o.dialog.getByText('You have no handoffs yet.').waitFor()
  assert.equal(await o.message.inputValue(), o.builder.lastReply)
  assert.equal(await o.to.inputValue(), '__new')
  await o.dialog.getByRole('button', { name: 'Continue…' }).click()
  await o.dialog.getByRole('heading', { name: 'New Session' }).waitFor()
  assert.equal(await o.dialog.locator('textarea[name="prompt"]').inputValue(), o.builder.lastReply)
  assert.equal(await o.dialog.locator('[name="dir"]').inputValue(), '/work/app')
  await o.dialog.getByRole('button', { name: 'Start Session' }).click()
  await o.toast.getByText('Started.').waitFor()
  assert.equal(o.started.length, 1)
  assert.deepEqual([o.started[0].prompt, o.started[0].dir, o.started[0].effort], [o.builder.lastReply, '/work/app', 'e1'])
  assert.deepEqual(o.sent, [])
  assert.equal(await o.page.evaluate(() => state.handoffTo.ses_new), 'ses_builder')
})

test('a response longer than Slorp keeps is read whole from the session\'s record before it is sent', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Review', text: REVIEW }] })
  o.whole = `It starts here. ${'y'.repeat(30000)}`
  o.builder.lastReply = `…${'y'.repeat(30000)}`
  o.hold = true
  await o.page.evaluate(() => refresh(true))
  await o.sendFrom('ses_builder')
  await o.dialog.getByText('Reading the whole response').waitFor()
  assert.equal(await o.message.count(), 0)
  await o.to.selectOption('ses_reviewer')
  assert.ok(await o.send.isDisabled())
  while (!o.release) await new Promise(resolve => setTimeout(resolve, 10))
  o.release()
  await o.message.waitFor()
  assert.equal(await o.message.inputValue(), wrapped(o.whole))
  assert.equal(await o.dialog.getByText('Only the end of the response').count(), 0)
  await o.handoff.selectOption('')
  assert.equal(await o.message.inputValue(), o.whole)
  await o.send.click()
  await o.toast.getByText('Sent to Reviewer').waitFor()
  assert.deepEqual(o.sent, [{ to: 'ses_reviewer', text: o.whole }])
  assert.equal(o.reads, 1)
})

test('the dialog says when the rest of a response could not be read, or the session is working again', async t => {
  const o = await world(t)
  await o.sendFrom('ses_builder')
  assert.equal(o.reads, 0)
  assert.equal(await o.dialog.locator('[role="status"]').count(), 0)
  await o.dialog.getByRole('button', { name: 'Cancel' }).click()

  o.builder.lastReply = `…${'y'.repeat(30000)}`
  o.builder.said = [o.builder.lastReply]
  o.builder.status = 'working'
  o.why = 'no transcript was found'
  await o.page.evaluate(() => refresh(true))
  await o.sendFrom('ses_builder')
  await o.dialog.getByText('Only the end of the response is here').waitFor()
  await o.dialog.getByText('(no transcript was found)').waitFor()
  await o.dialog.getByText('working again').waitFor()
  assert.equal(await o.message.inputValue(), o.builder.lastReply)
  o.why = ''
  o.whole = `All of it. ${'y'.repeat(30000)}`
  await o.dialog.getByRole('button', { name: 'Read It Again' }).click()
  await o.page.waitForFunction(whole => document.querySelector('#modal textarea')?.value === whole, o.whole)
  assert.equal(await o.dialog.getByText('Only the end of the response').count(), 0)
  assert.equal(o.reads, 2)
})

test('Copy takes a response longer than Slorp keeps whole from the session\'s record, and says when it could not', async t => {
  const o = await world(t)
  const copy = o.page.getByRole('button', { name: 'Copy', exact: true }), copied = () => o.page.evaluate(() => window.copied)
  await o.page.evaluate(() => { state.actSel = 'ses_builder'; render() })
  await copy.click()
  await o.toast.getByText('Copied', { exact: true }).waitFor()
  assert.deepEqual(await copied(), [o.builder.lastReply])
  assert.equal(o.reads, 0)

  o.whole = `It starts here. ${'y'.repeat(30000)}`
  o.builder.lastReply = 'y'.repeat(30000)
  o.hold = true
  await o.page.evaluate(() => refresh(true))
  await copy.click()
  const copying = o.page.getByRole('button', { name: 'Copying…', exact: true })
  await copying.waitFor()
  assert.ok(await copying.isDisabled())
  while (!o.release) await new Promise(resolve => setTimeout(resolve, 10))
  o.release()
  await copy.waitFor()
  assert.deepEqual((await copied()).slice(1), [o.whole])
  assert.equal(await o.toast.textContent(), 'Copied')

  o.hold = false
  o.why = 'no transcript was found'
  await copy.click()
  await o.toast.getByText('the rest could not be read (no transcript was found), so it starts part-way').waitFor()
  assert.deepEqual((await copied()).slice(2), [o.builder.lastReply])
  assert.equal(o.reads, 2)
})

const SKILL = { name: 'test-evidence', description: 'Checks the evidence', body: 'Check it.' }
const NAMES = 'Check the work with {{skills.test-evidence}}:\n{{response}}'
const named = (said, mention) => `Check the work with ${mention}:\n${said}`

test('a draft is filled again from the handoff for each destination until it is edited, and then offered to be started over', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Check', text: NAMES }, { id: 'h2', name: 'Plain', text: REVIEW }], skills: [SKILL] })
  o.data.sessions.push({ ...o.reviewer, id: 'ses_codex', label: 'Coder', agent: 'codex' })
  await o.page.evaluate(() => refresh(true))
  const said = o.builder.lastReply, note = o.dialog.getByText('Its skill names were written for')
  await o.sendFrom('ses_builder')
  await o.handoff.selectOption('h1')
  assert.equal(await o.message.inputValue(), named(said, '/slorp:test-evidence'))
  await o.to.selectOption('ses_reviewer')
  assert.equal(await o.message.inputValue(), named(said, '@slorp-test-evidence'))
  await o.to.selectOption('ses_codex')
  assert.equal(await o.message.inputValue(), named(said, '$slorp-test-evidence'))
  await o.to.selectOption('ses_other')
  assert.equal(await o.message.inputValue(), named(said, '/slorp:test-evidence'))
  assert.equal(await note.count(), 0)

  /* Edited, the draft stays as it is, and the dialog says what it was written for. */
  await o.message.fill(`${named(said, '/slorp:test-evidence')}\n\nBe strict.`)
  await o.to.selectOption('ses_reviewer')
  assert.equal(await o.message.inputValue(), `${named(said, '/slorp:test-evidence')}\n\nBe strict.`)
  await note.waitFor()
  assert.match(await o.dialog.locator('[role=status]').filter({ hasText: 'skill names' }).textContent(), /written for Claude Code/)
  await o.to.selectOption('ses_codex')
  assert.equal(await o.message.inputValue(), `${named(said, '/slorp:test-evidence')}\n\nBe strict.`)
  await note.waitFor()
  await o.to.selectOption('ses_other')
  assert.equal(await note.count(), 0)
  await o.to.selectOption('ses_codex')
  await o.dialog.getByRole('button', { name: 'Start Over' }).click()
  assert.equal(await o.message.inputValue(), named(said, '$slorp-test-evidence'))
  assert.equal(await note.count(), 0)
  await o.send.click()
  await o.toast.getByText('Sent to Coder').waitFor()
  assert.deepEqual(o.sent, [{ to: 'ses_codex', text: named(said, '$slorp-test-evidence') }])

  /* A handoff that names no skill has nothing to say, edited or not. */
  await o.sendFrom('ses_builder')
  await o.handoff.selectOption('h2')
  await o.message.fill('Mine.')
  await o.to.selectOption('ses_reviewer')
  assert.equal(await o.message.inputValue(), 'Mine.')
  assert.equal(await note.count(), 0)
})

test('a prompt sent to a new session is filled again for the engine chosen there, until it is edited', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Check', text: NAMES }], skills: [SKILL],
    profiles: [{ id: 'p1', name: 'On OpenCode', engine: 'opencode', default: true }, { id: 'p2', name: 'On Claude', engine: 'claude' }] })
  const said = o.builder.lastReply, prompt = o.dialog.locator('textarea[name="prompt"]'), note = o.dialog.getByText('Its skill names were written for')
  const start = async () => {
    await o.sendFrom('ses_builder')
    await o.to.selectOption('__new')
    await o.dialog.getByRole('button', { name: 'Continue…' }).click()
    await o.dialog.getByRole('heading', { name: 'New Session' }).waitFor()
  }
  const engine = name => o.dialog.getByRole('button', { name, exact: true })
  await start()
  assert.equal(await prompt.inputValue(), named(said, '@slorp-test-evidence'))
  await o.dialog.locator('select[name="profile"]').selectOption('p2')
  assert.equal(await prompt.inputValue(), named(said, '/slorp:test-evidence'))
  await engine('OpenCode').click()
  assert.equal(await prompt.inputValue(), named(said, '@slorp-test-evidence'))
  await engine('Local Model').or(engine('fixture-model')).click()
  assert.equal(await prompt.inputValue(), named(said, '/slorp:test-evidence'))
  assert.equal(await note.count(), 0)

  await prompt.fill(`${await prompt.inputValue()}\n\nBe strict.`)
  await engine('OpenCode').click()
  assert.equal(await prompt.inputValue(), `${named(said, '/slorp:test-evidence')}\n\nBe strict.`)
  await note.waitFor()
  await engine('Claude Code').click()
  assert.equal(await note.count(), 0)
  await engine('OpenCode').click()
  await o.dialog.getByRole('button', { name: 'Start Over' }).click()
  assert.equal(await prompt.inputValue(), named(said, '@slorp-test-evidence'))
  assert.equal(await note.count(), 0)
  await o.dialog.getByRole('button', { name: 'Start Session' }).click()
  await o.toast.getByText('Started.').waitFor()
  assert.equal(o.started[0].prompt, named(said, '@slorp-test-evidence'))

  /* Edited in Send To already, the prompt is not filled again on the engine changing. */
  await o.sendFrom('ses_builder')
  await o.to.selectOption('__new')
  await o.message.fill(`${await o.message.inputValue()}\n\nBe strict.`)
  await o.dialog.getByRole('button', { name: 'Continue…' }).click()
  await o.dialog.getByRole('heading', { name: 'New Session' }).waitFor()
  assert.equal(await prompt.inputValue(), `${named(said, '@slorp-test-evidence')}\n\nBe strict.`)
  await engine('Claude Code').click()
  assert.equal(await prompt.inputValue(), `${named(said, '@slorp-test-evidence')}\n\nBe strict.`)
  await note.waitFor()
  await o.dialog.getByRole('button', { name: 'Start Over' }).click()
  assert.equal(await prompt.inputValue(), named(said, '/slorp:test-evidence'))
})

test('a draft that begins with a skill does not begin as a command for Claude Code, and a response that does is left alone', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Check', text: '{{skills.test-evidence}} on this:\n{{response}}' }, { id: 'h2', name: 'As Said', text: '{{response}}' }], skills: [SKILL] })
  o.builder.lastReply = '/slorp:test-evidence is what I ran.'
  await o.page.evaluate(() => refresh(true))
  await o.sendFrom('ses_builder')
  await o.handoff.selectOption('h1')
  await o.to.selectOption('ses_other')
  assert.equal(await o.message.inputValue(), `Use /slorp:test-evidence on this:\n${o.builder.lastReply}`)
  await o.to.selectOption('ses_reviewer')
  assert.equal(await o.message.inputValue(), `@slorp-test-evidence on this:\n${o.builder.lastReply}`)
  await o.to.selectOption('ses_other')
  await o.handoff.selectOption('h2')
  assert.equal(await o.message.inputValue(), o.builder.lastReply)
})

test('a draft for a workflow names a skill as the agent its entry runs on does', async t => {
  const o = await world(t, { handoffs: [{ id: 'h1', name: 'Check', text: NAMES }], skills: [SKILL], profiles: [{ id: 'p1', name: 'On Codex', engine: 'codex' }, { id: 'p2', name: 'On OpenCode', engine: 'opencode' }] })
  const node = (id, more) => ({ id, label: id, profile: '', gather: false, x: 0, y: 0, ...more })
  const flow = (id, more) => ({ id, name: id, opening: '', ceiling: 0, lanes: [], edges: [], ...more })
  o.data.knowledge.workflows = [flow('own', { entry: 'b', nodes: [node('a', { profile: 'p2' }), node('b', { profile: 'p1' })] }),
    flow('laned', { entry: 'a', lanes: [{ id: 'l1', name: 'Lane', profile: 'p2' }], nodes: [node('a', { lane: 'l1' })] })]
  await o.page.evaluate(() => refresh(true))
  await o.sendFrom('ses_builder')
  await o.to.selectOption('workflow:own')
  assert.equal(await o.message.inputValue(), named(o.builder.lastReply, '$slorp-test-evidence'))
  await o.to.selectOption('workflow:laned')
  assert.equal(await o.message.inputValue(), named(o.builder.lastReply, '@slorp-test-evidence'))
})
