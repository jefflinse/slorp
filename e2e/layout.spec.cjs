const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { join } = require('node:path')
const { test } = require('node:test')
const { chromium } = require('playwright')
const { advertise } = require('./advertised.cjs')

const ago = mins => new Date(Date.now() - mins * 60000).toISOString()
const session = (id, effort, label, status, mins) => ({ id, agent: 'claude', kind: 'interactive', label, cwd: `/work/${effort || 'scratch'}`, status, effort,
  startedAt: ago(mins + 60), activeAt: ago(mins), lastPrompt: '', lastReply: '', used: {}, canReply: true, timeline: [{ at: ago(mins), prompt: 'Carry on' }],
  model: 'claude-opus-5-5', contextTokens: 50000, contextWindow: 200000 })

/* A service that advertises what it takes of permissions and runs from a session, each unless `off` names it. */
async function world(t, hash, { off, ...extra } = {}, replies = {}) {
  const data = {
    sessions: [{ ...session('quiet', 'solo', 'Tidy the importer', 'idle', 8), lastReply: '**Done.** The importer is tidy.\n\n- Want the tests next?' }, session('asks', 'pair', 'Wire the outbox', 'waiting', 2), session('busy', 'pair', 'Benchmark the loader', 'working', 5),
      ...Array.from({ length: 8 }, (_, i) => session(`w${i}`, 'fleet', `Worker ${i + 1}`, 'idle', 10 + i))],
    efforts: [...['solo', 'pair', 'fleet', 'bare'].map(id => ({ id, name: id, about: '', dirs: [`/work/${id}`] })),
      { id: 'past', name: 'past', about: '', dirs: ['/work/past'], activeAt: ago(2880) }],
    items: [{ id: 'item', sessionId: 'asks', kind: 'question', title: 'Which retry policy?', ask: 'Pick one.', urgency: 'awaiting', at: ago(2), replies: [] }],
    summarizer: { model: 'fixture' }, capabilities: {}, ...extra,
  }
  advertise(data, off)
  const posts = [], reads = []
  /* Profiles are kept as the service keeps them, so that a change made in Settings is there to be read back: each
     permission field absent where empty and kept only for the engines that have it, and a profile it would not keep
     refused with its reason as plain text, which a reply may be too. A service that does not advertise permissions
     takes no permission field and refuses nothing of them, as one older than the page does. */
  const takes = { claude: () => data.capabilities.claude?.permissions === true, codex: () => data.capabilities.codex?.permissions === true }
  const refusedProfile = p => p.engine === 'local' && p.permissionMode === 'auto' && takes.claude() ? "a local profile's permission mode is acceptEdits"
    : p.engine === 'codex' && p.codexSandbox && !p.codexApprovals && takes.codex() ? 'a profile that sets a Codex sandbox sets its Codex approvals too' : ''
  const profiled = (method, id, asked) => {
    const list = (data.knowledge ||= { questions: [], context: [], routing: [], roles: [], workspaces: [] }).profiles ||= []
    const sent = { ...asked }
    if (!takes.claude()) delete sent.permissionMode
    if (!takes.codex()) { delete sent.codexSandbox; delete sent.codexApprovals }
    const at = list.findIndex(p => p.id === id), kept = { ...(id ? list[at] : {}), ...sent, id: id || `p${list.length + 1}` }
    if (method === 'DELETE') { list.splice(at, 1); return {} }
    const why = refusedProfile(kept)
    if (why) return { refused: why }
    for (const key of ['permissionMode', 'codexSandbox', 'codexApprovals']) if (!kept[key]) delete kept[key]
    if (kept.engine !== 'claude' && kept.engine !== 'local') delete kept.permissionMode
    if (kept.engine !== 'codex') { delete kept.codexSandbox; delete kept.codexApprovals }
    if (kept.default) list.forEach(p => { p.default = false })
    if (id) list[at] = kept; else list.push(kept)
    return id ? {} : { id: kept.id }
  }
  const server = createServer((req, res) => {
    if (req.url === '/api/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream' }); res.write(': connected\n\n')
    } else if (req.method === 'POST' || req.method === 'DELETE') {
      let body = ''
      req.on('data', chunk => { body += chunk }).on('end', () => {
        const sent = JSON.parse(body || '{}'), profile = req.url.match(/^\/api\/profiles(?:\/(.+))?$/)
        posts.push([req.method === 'POST' ? req.url : `${req.method} ${req.url}`, sent])
        const said = profile ? profiled(req.method, profile[1], sent) : replies[req.url] || {}
        if (said.refused) { res.writeHead(400, { 'content-type': 'text/plain' }); res.end(said.refused); return }
        res.setHeader('content-type', 'application/json'); res.end(JSON.stringify(said))
      })
    } else if (req.url === '/api/sessions') {
      res.setHeader('content-type', 'application/json'); res.end(JSON.stringify(data))
    } else if (replies[req.url.split('?')[0]]) {
      reads.push(decodeURIComponent(req.url))
      res.setHeader('content-type', 'application/json'); res.end(JSON.stringify(replies[req.url.split('?')[0]]))
    } else {
      res.setHeader('content-type', 'text/html'); res.end(readFileSync(join(__dirname, '..', 'index.html')))
    }
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => { server.closeAllConnections(); server.close() })
  const browser = await chromium.launch({ headless: true })
  t.after(() => browser.close())
  const page = await browser.newPage({ viewport: { width: 1500, height: 900 } })
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  t.after(() => assert.deepEqual(errors, []))
  await page.goto(`http://127.0.0.1:${server.address().port}/#${hash}`)
  page.posts = posts
  page.reads = reads
  page.data = data
  return page
}

test('a change from the service redraws the page without taking focus, an open menu or a scroll from the user', async t => {
  const page = await world(t, 'sessions')
  const list = page.locator('.pane.list'), menu = page.locator('#acts')
  await menu.locator('summary.icon').click()
  await list.evaluate(el => { el.scrollTop = 120; el.firstElementChild.held = true })
  const busy = page.data.sessions.find(s => s.id === 'busy')
  for (let i = 1; i <= 3; i++) {
    Object.assign(busy, { contextTokens: 50000 + i * 1000, activeAt: new Date().toISOString() })
    await page.evaluate(() => refresh(true))
  }
  assert.equal(await menu.evaluate(el => el.open && el.querySelector('summary.icon') === document.activeElement), true)
  assert.equal(await list.evaluate(el => el.scrollTop), 120)
  assert.equal(await list.evaluate(el => el.firstElementChild.held), true)
})

test('a redraw leaves what is typed in the box in use, and sets every other box, list and check as drawn', async t => {
  const page = await world(t, 'sessions')
  await page.locator('.pane.list').waitFor()
  const after = await page.evaluate(() => {
    const at = document.body.appendChild(document.createElement('div'))
    const html = '<select><option value="">Move To…</option><option value="a">A</option></select><input type="checkbox"><input class="in-use"><input class="other">'
    redraw(at, html)
    const [list, check, used, other] = at.children
    list.focus(); list.value = 'a'
    check.checked = true
    redraw(at, html)
    const listed = [list.isConnected, list.value, check.checked]
    check.focus(); check.checked = true
    redraw(at, html)
    const checked = check.checked
    used.focus(); used.value = 'typed'; other.value = 'left'
    redraw(at, html)
    return [...listed, checked, used.value, other.value, document.activeElement === used]
  })
  assert.deepEqual(after, [true, '', false, false, 'typed', '', true])
})

test('an effort card lists what needs you and then every other open session', async t => {
  const page = await world(t, 'efforts')
  const rows = id => page.locator(`.ecard[data-id="${id}"] .en .nt`).allInnerTexts()
  await page.locator('.ecard[data-id="solo"] .en').waitFor()
  assert.deepEqual(await rows('solo'), ['Tidy the importer'])
  assert.deepEqual(await rows('pair'), ['Which retry policy?', 'Benchmark the loader'])
  assert.deepEqual(await rows('fleet'), ['Worker 1', 'Worker 2', 'Worker 3', 'Worker 4', 'Worker 5', 'Worker 6'])
  assert.equal(await page.locator('.ecard[data-id="fleet"] .more').innerText(), 'and two more')
  await page.locator('.ecard[data-id="solo"] .en').click()
  assert.match(await page.locator('.pane.detail h1').innerText(), /^Tidy the importer/)
})

test('an effort with nothing open, even one with past work, is hidden until asked for, on the board and in the column', async t => {
  const page = await world(t, 'efforts')
  const cards = () => page.locator('.ecard[data-id]').evaluateAll(els => els.map(el => el.dataset.id))
  const toggle = page.getByLabel('Hide Empty Efforts')
  await page.locator('.ecard[data-id="solo"]').waitFor()
  assert.deepEqual(await cards(), ['solo', 'pair', 'fleet'])
  assert.equal(await toggle.isChecked(), true)
  assert.match(await page.locator('.phead .opt').innerText(), /2 hidden/)
  await toggle.uncheck()
  assert.deepEqual(await cards(), ['solo', 'pair', 'fleet', 'bare', 'past'])
  await page.reload()
  await page.locator('.ecard[data-id="bare"]').waitFor()
  await page.locator('.ecard[data-id="solo"] .eh').click()
  await page.locator('.estack .ecard[data-id="bare"]').waitFor()
  await page.locator('.estack').getByLabel('Hide Empty Efforts').check()
  assert.deepEqual(await cards(), ['solo', 'pair', 'fleet', 'unsorted'])
  await page.locator('.estack').getByLabel('Hide Empty Efforts').uncheck()
  await page.locator('.estack .ecard[data-id="bare"]').click()
  await page.locator('.estack').getByLabel('Hide Empty Efforts').check()
  assert.deepEqual(await cards(), ['solo', 'pair', 'fleet', 'unsorted', 'bare'])
})

test('the pane beside a session leads with its vitals and keeps Details folded until asked', async t => {
  const page = await world(t, 'sessions')
  const side = page.locator('.pane.side')
  await side.locator('.tl').waitFor()
  assert.deepEqual(await side.locator('.facts.vitals dt').allInnerTexts(), ['Context', 'Model', 'Last Active'])
  assert.ok((await side.innerText()).indexOf('Last Active') < (await side.innerText()).toUpperCase().indexOf('RECAP'))
  const details = side.getByRole('button', { name: 'Details' })
  assert.equal(await details.getAttribute('aria-expanded'), 'false')
  assert.equal(await side.locator('dt', { hasText: 'Directory' }).count(), 0)
  await details.click()
  assert.equal(await details.getAttribute('aria-expanded'), 'true')
  const facts = await side.locator('.facts:not(.vitals) dt').allInnerTexts()
  assert.ok(facts.includes('Directory'))
  for (const moved of ['Context', 'Model', 'Last Active']) assert.ok(!facts.includes(moved))
})

test('the top bar starts a session under no effort, presuming no directory', async t => {
  const page = await world(t, 'sessions')
  await page.getByRole('button', { name: 'New Session', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'New Session' })
  assert.equal(await dialog.locator('form').getAttribute('data-id'), 'unsorted')
  assert.equal(await dialog.locator('input[name=dir]').inputValue(), '')
  assert.ok((await dialog.locator('#start-dirs option').evaluateAll(all => all.map(o => o.value))).includes('/work/solo'))
})

test('a theme is chosen in Settings and kept', async t => {
  const page = await world(t, 'settings')
  const look = () => page.evaluate(() => document.documentElement.dataset.look)
  await page.getByRole('button', { name: 'Hot Dog Stand' }).click()
  assert.equal(await look(), 'hotdog')
  assert.equal(await page.getByRole('group', { name: 'Appearance' }).count(), 0)
  await page.reload()
  await page.getByRole('button', { name: 'The Matrix' }).click()
  assert.equal(await look(), 'matrix')
  await page.getByRole('button', { name: 'Slorp', exact: true }).click()
  assert.equal(await look(), 'slorp')
  assert.equal(await page.getByRole('group', { name: 'Appearance' }).count(), 1)
})

test('Home opens the most pressing thing that needs you with its answer, and leads to its session', async t => {
  const page = await world(t, 'attention')
  const open = page.locator('.qi.open')
  await open.waitFor()
  assert.equal(new URL(page.url()).hash, '#home')
  assert.equal(await page.locator('#nav button.on').innerText(), 'Home1')
  assert.equal(await open.locator('.qh .t').innerText(), 'Which retry policy?')
  assert.equal(await open.locator('.ask').innerText(), 'Pick one.')
  assert.equal(await open.getByPlaceholder('Reply to this session…').count(), 1)
  await open.getByRole('button', { name: 'Open Session ›' }).click()
  assert.equal(new URL(page.url()).hash, '#sessions')
  assert.match(await page.locator('.pane.detail h1').innerText(), /^Wire the outbox/)
  assert.deepEqual(await page.locator('.pane.list .ghead .name').allInnerTexts(), ['Needs You', 'Active', 'Closed'].map(name => `▼\n${name}`))
  assert.equal(await page.locator('.pane.list .ghead + .row .t').first().innerText(), 'Wire the outbox')
})

test('Home says what moved today, by effort and the latest first', async t => {
  const page = await world(t, 'home')
  const groups = page.locator('.home aside .tg')
  await groups.first().waitFor()
  assert.deepEqual(await groups.locator('.eff').allInnerTexts(), ['S\nsolo', 'P\npair', 'F\nfleet'])
  assert.deepEqual(await groups.nth(1).locator('.th button').allInnerTexts(), ['Wire the outbox', 'Benchmark the loader'])
  const pair = groups.nth(1).locator('.tr'), solo = groups.nth(0).locator('.tr')
  assert.match(await pair.nth(1).locator('.th .w').innerText(), /^working · /)
  assert.equal(await pair.nth(1).locator('.lead').count(), 0)
  assert.equal(await pair.nth(1).locator('.last').innerText(), 'Carry on')
  assert.match(await solo.locator('.th .w').innerText(), /^idle · /)
  assert.equal(await solo.locator('.lead').innerText(), 'Done. The importer is tidy. Want the tests next?')
  assert.equal(await solo.locator('.tm').innerText(), '25%')
  await groups.nth(1).locator('.th button').nth(1).click()
  assert.match(await page.locator('.pane.detail h1').innerText(), /^Benchmark the loader/)
})

test('a key opens the New Session dialog from anywhere, and only Escape or Cancel closes it', async t => {
  const page = await world(t, 'home')
  const dialog = page.getByRole('dialog', { name: 'New Session' })
  await page.locator('.home').waitFor()
  assert.equal(await page.locator('[data-form="start"]').count(), 0)
  await page.keyboard.press('n')
  await dialog.waitFor()
  assert.equal(await dialog.locator('[name=dir]').evaluate(el => el === document.activeElement), true)
  await page.mouse.click(8, 500)
  assert.equal(await dialog.count(), 1)
  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 0)
  await page.getByRole('button', { name: 'Settings' }).click()
  await page.getByRole('button', { name: 'Session Profiles' }).click()
  await page.locator('form[data-form="profiles"]').getByLabel('Name').focus()
  await page.keyboard.press('Control+n')
  await dialog.waitFor()
  await dialog.getByRole('button', { name: 'Cancel' }).click()
  assert.equal(await dialog.count(), 0)
  assert.equal(await page.getByRole('button', { name: 'New Session', exact: true }).count(), 1)
})

/* What a profile in the fixture leaves unsaid. */
const profile = (id, name, sets = {}) => ({ id, name, default: false, engine: 'claude', dir: '', effort: '', role: '', terminal: false, model: '', effortLevel: '', thinking: true, temperature: null, ...sets })
const kept = profiles => ({ knowledge: { questions: [], context: [], routing: [], roles: [], workspaces: [], profiles } })

test('a profile is made and edited in Settings, with only one of them the default', async t => {
  const page = await world(t, 'settings')
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  const cards = page.locator('.card.profile'), form = page.locator('form[data-form="profiles"]')
  const changes = () => page.posts.filter(([url]) => url.startsWith('/api/profiles/')).length
  assert.match(await page.locator('.pane.detail .none').innerText(), /^No profiles yet/)
  await form.getByLabel('Name').fill('  Reviews ')
  await form.getByRole('button', { name: 'Add Profile' }).click()
  await page.getByLabel('Profile name').waitFor()
  assert.deepEqual(page.posts, [['/api/profiles', { engine: 'claude', thinking: true, name: 'Reviews' }]])
  assert.equal(await form.getByLabel('Name').inputValue(), '')
  assert.equal(await cards.locator('.why').innerText(), 'Claude Code')

  await page.getByLabel('Profile directory').fill('/work/elsewhere')
  await page.getByLabel('Profile directory').press('Tab')
  await page.getByLabel('Profile effort', { exact: true }).selectOption('pair')
  await page.getByLabel('Profile model').selectOption('opus')
  await page.getByLabel('Profile effort level').selectOption('high')
  await page.getByRole('group', { name: 'Default profile' }).getByRole('button', { name: 'On' }).click()
  await cards.locator('.tag', { hasText: 'Default' }).waitFor()
  assert.equal(changes(), 5)
  assert.deepEqual(page.posts.slice(1), [['/api/profiles/p1', { dir: '/work/elsewhere' }], ['/api/profiles/p1', { effort: 'pair' }], ['/api/profiles/p1', { model: 'opus' }], ['/api/profiles/p1', { effortLevel: 'high' }], ['/api/profiles/p1', { default: true }]])
  assert.equal(await cards.locator('.why').innerText(), 'Claude Code · Opus · high effort')
  assert.deepEqual(await cards.locator('.meta span:not(.mono)').allInnerTexts(), ['/work/elsewhere', 'filed under pair'])

  await page.getByRole('group', { name: 'What a session runs on' }).getByRole('button', { name: 'fixture' }).click()
  await page.getByLabel('Profile temperature').fill('0.4')
  await page.getByLabel('Profile temperature').press('Tab')
  await page.getByRole('group', { name: 'Thinking' }).getByRole('button', { name: 'Off' }).click()
  await page.waitForFunction(() => document.querySelector('.card.profile .why')?.textContent === 'fixture · no thinking · temperature 0.4')
  assert.equal(await page.getByLabel('Profile model').count(), 0)
  await page.getByLabel('Profile name').fill('   ')
  await page.getByLabel('Profile name').press('Tab')
  assert.equal(await page.getByLabel('Profile name').inputValue(), 'Reviews')
  assert.equal(changes(), 8)
  await page.getByLabel('Profile name').fill('Reviewing')
  await page.evaluate(() => refresh(true))
  assert.deepEqual([await page.getByLabel('Profile name').inputValue(), await page.getByLabel('Profile name').evaluate(el => el === document.activeElement), changes()], ['Reviewing', true, 8])
  await page.getByLabel('Profile name').press('Tab')
  await page.waitForFunction(() => document.querySelector('.card.profile .nm')?.textContent.startsWith('Reviewing'))
  assert.deepEqual([changes(), page.posts.at(-1)[1].name], [9, 'Reviewing'])
  await page.getByLabel('Profile name').fill('Reviews')
  await page.getByLabel('Profile name').press('Enter')
  await page.waitForFunction(() => document.querySelector('.card.profile .nm')?.textContent.trim() === 'Reviews Default')
  assert.equal(changes(), 10)

  await form.getByLabel('Name').fill('Quick')
  await form.getByRole('button', { name: 'Add Profile' }).click()
  await cards.nth(1).waitFor()
  assert.equal(await page.getByLabel('Profile name').inputValue(), 'Quick')
  await page.getByRole('group', { name: 'Default profile' }).getByRole('button', { name: 'On' }).click()
  await page.waitForFunction(() => [...document.querySelectorAll('.card.profile')].map(c => !!c.querySelector('.tag')).join() === 'false,true')
  await cards.nth(1).getByRole('button', { name: 'Done' }).click()
  assert.equal(await page.locator('.pedit').count(), 0)
  await cards.first().getByRole('button', { name: 'Remove' }).click()
  await page.waitForFunction(() => document.querySelectorAll('.card.profile').length === 1)
  assert.deepEqual(page.posts.at(-1), ['DELETE /api/profiles/p1', {}])
  assert.equal(await cards.locator('.nm').innerText(), 'Quick DEFAULT')
})

test('the New Session dialog opens with the default profile, and takes on another that is chosen, keeping what was written', async t => {
  const page = await world(t, 'home', kept([profile('p1', 'Reviews', { default: true, dir: '/work/elsewhere', effort: 'pair', model: 'opus' }),
    profile('p2', 'Thinker', { engine: 'local', thinking: false, temperature: 0.4 }), profile('p3', 'Solo', { effort: 'solo', effortLevel: 'high' })]))
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  const shown = async () => [await field('profile').inputValue(), await field('dir').inputValue(), await field('effortPick').inputValue(), await field('model').inputValue()]
  const engine = () => dialog.getByRole('group', { name: 'What it runs on' }).locator('button.on').innerText()
  await page.getByRole('button', { name: 'New Session', exact: true }).click()
  assert.deepEqual(await field('profile').locator('option').allInnerTexts(), ['No Profile', 'Reviews (default)', 'Thinker', 'Solo'])
  assert.deepEqual(await shown(), ['p1', '/work/elsewhere', 'pair', 'opus'])
  assert.equal(await field('prompt').evaluate(el => el === document.activeElement), true)
  await field('prompt').fill('Add a dead-letter queue')

  await field('profile').selectOption('p2')
  assert.deepEqual([await engine(), await field('temperature').inputValue(), await dialog.getByRole('group', { name: 'Thinking' }).locator('button.on').innerText()], ['fixture', '0.4', 'Off'])
  assert.deepEqual([await field('dir').inputValue(), await field('effortPick').inputValue(), await field('prompt').inputValue()], ['/work/elsewhere', 'pair', 'Add a dead-letter queue'])
  await field('profile').selectOption('p3')
  assert.deepEqual([await engine(), ...await shown(), await field('effortLevel').inputValue()], ['Claude Code', 'p3', '/work/solo', 'solo', '', 'high'])
  await field('profile').selectOption('')
  assert.deepEqual([...await shown(), await field('effortLevel').inputValue(), await field('prompt').inputValue()], ['', '/work/solo', 'solo', '', '', 'Add a dead-letter queue'])
  await field('profile').selectOption('p1')
  await field('effortPick').selectOption('solo')
  assert.equal(await field('dir').inputValue(), '/work/solo')
  await dialog.getByRole('button', { name: 'Start Session' }).click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  const [, body] = page.posts.find(([url]) => url === '/api/sessions')
  assert.deepEqual([body.prompt, body.dir, body.effort, body.model], ['Add a dead-letter queue', '/work/solo', 'solo', 'opus'])
  await page.keyboard.press('n')
  assert.deepEqual(await shown(), ['p1', '/work/elsewhere', 'pair', 'opus'])
  await page.keyboard.press('Escape')

  await page.goto(page.url().replace(/#.*/, '#efforts'))
  await page.locator('.ecard[data-id="fleet"] .eh').click()
  await page.locator('.ebig').getByRole('button', { name: 'New Session', exact: true }).click()
  assert.deepEqual(await shown(), ['p1', '/work/fleet', 'fleet', 'opus'])
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: 'Settings' }).click()
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  await page.locator('.card.profile', { hasText: 'Solo' }).getByRole('button', { name: 'New Session' }).click()
  assert.deepEqual([...await shown(), await field('effortLevel').inputValue()], ['p3', '/work/solo', 'solo', '', 'high'])
})

test('an OpenCode profile chooses its agent, model and variant from what OpenCode offers where it starts', async t => {
  const offers = { agents: [{ name: 'build', description: 'Writes code' }, { name: 'review' }],
    models: [{ id: 'openai/gpt-5', name: 'GPT-5', provider: 'OpenAI', variants: ['high', 'low'] }, { id: 'zen/big-pickle', name: 'Big Pickle', provider: 'Zen', variants: [] }],
    defaults: { agentName: 'build', model: 'zen/big-pickle', variant: '' } }
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Critical review', { engine: 'opencode', opencodeAgent: 'gone' }), profile('p2', 'Plain')]),
    capabilities: { opencode: { start: true, launchOptions: true } } }, { '/api/agents/opencode/launch-options': offers })
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  const card = page.locator('.card.profile').first(), pick = name => page.getByLabel(`Profile OpenCode ${name}`)
  await card.getByRole('button', { name: 'Edit' }).click()
  await page.locator('.pedit [role=status]', { hasText: 'your home directory' }).waitFor()
  assert.deepEqual(page.reads, ['/api/agents/opencode/launch-options?dir=~'])
  assert.deepEqual(await pick('agent').locator('option').allInnerTexts(), ['Native Default (build)', 'build — Writes code', 'review', 'gone (unavailable)'])
  assert.deepEqual(await pick('model').locator('option').allInnerTexts(), ['Native Default (zen/big-pickle)', 'GPT-5 · openai/gpt-5', 'Big Pickle · zen/big-pickle'])
  assert.deepEqual(await pick('variant').locator('option').allInnerTexts(), ['Native Default'])
  await pick('agent').selectOption('review')
  await pick('model').selectOption('openai/gpt-5')
  await page.waitForFunction(() => document.querySelectorAll('[aria-label="Profile OpenCode Variant"] option').length === 3)
  await pick('variant').selectOption('high')
  await page.waitForFunction(() => document.querySelector('.card.profile .why')?.textContent === 'OpenCode · review · openai/gpt-5 · high')
  assert.deepEqual(page.posts.map(([, sent]) => sent), [{ opencodeAgent: 'review' }, { opencodeModel: 'openai/gpt-5', opencodeVariant: '' }, { opencodeVariant: 'high' }])
  await pick('model').selectOption('zen/big-pickle')
  await page.waitForFunction(() => document.querySelector('.card.profile .why')?.textContent === 'OpenCode · review · zen/big-pickle')
  assert.deepEqual(page.posts.at(-1)[1], { opencodeModel: 'zen/big-pickle', opencodeVariant: '' })
  await pick('model').selectOption('openai/gpt-5')
  await page.waitForFunction(() => document.querySelectorAll('[aria-label="Profile OpenCode Variant"] option').length === 3)
  await pick('variant').selectOption('low')

  await page.getByLabel('Profile directory').fill('/work/pair')
  await page.getByLabel('Profile directory').press('Tab')
  await page.locator('.pedit [role=status]', { hasText: '/work/pair' }).waitFor()
  assert.deepEqual(page.reads, ['/api/agents/opencode/launch-options?dir=~', '/api/agents/opencode/launch-options?dir=/work/pair'])
  await page.waitForFunction(() => document.querySelector('.card.profile .meta')?.textContent.includes('/work/pair'))
  await card.getByRole('button', { name: 'New Session' }).click()
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  await page.waitForFunction(() => document.querySelector('.modal.start [name=variant]')?.value === 'low')
  assert.deepEqual([await field('profile').inputValue(), await field('agentName').inputValue(), await field('model').inputValue(), await field('dir').inputValue()], ['p1', 'review', 'openai/gpt-5', '/work/pair'])
  await field('prompt').fill('Review it')
  await page.waitForFunction(() => !document.querySelector('.modal.start button.go').disabled)
  await field('profile').selectOption('p2')
  assert.equal(await field('agentName').count(), 0)
  await field('profile').selectOption('p1')
  await page.waitForFunction(() => document.querySelector('.modal.start [name=variant]')?.value === 'low' && !document.querySelector('.modal.start button.go').disabled)
  await dialog.getByRole('button', { name: 'Start Session' }).click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  const [, body] = page.posts.find(([url]) => url === '/api/sessions')
  assert.deepEqual([body.agent, body.agentName, body.model, body.variant, body.dir], ['opencode', 'review', 'openai/gpt-5', 'low', '/work/pair'])
})

const CODEX_ON = { capabilities: { codex: { start: true, launchOptions: true } } }
const edit = async (page, name) => {
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  await page.locator('.card.profile', { hasText: name }).getByRole('button', { name: 'Edit' }).click()
}
/* A field of the profile being edited: its box, and the line that says what the choice does. */
const field = (page, label) => ({ box: page.getByLabel(label, { exact: true }), help: page.locator('.pedit .card.set').filter({ has: page.getByLabel(label, { exact: true }) }).locator('.why') })
const summary = page => page.locator('.card.profile .why').first()
const marks = page => page.locator('.card.profile .wmark.unasked')
const options = box => box.locator('option').allInnerTexts()
const disabled = box => box.locator('option:disabled').allInnerTexts()
const last = page => page.posts.at(-1)
const waitSays = (page, text) => page.waitForFunction(text => document.querySelector('.card.profile .why')?.textContent === text, text)

test('a Claude Code profile sets Permission Mode, which is sent as chosen and cleared by sending nothing, with its help following the choice', async t => {
  const page = await world(t, 'settings', kept([profile('p1', 'Reviews', { model: 'opus' })]))
  await edit(page, 'Reviews')
  const mode = field(page, 'Profile permission mode')
  assert.deepEqual(await options(mode.box), ['As Configured', 'Accept Edits', 'Auto Mode'])
  assert.deepEqual([await mode.box.inputValue(), await mode.help.innerText(), await marks(page).count()], ['', "Leaves it to Claude Code's own settings.", 0])

  await mode.box.selectOption('acceptEdits')
  await waitSays(page, 'Claude Code · Opus · accept edits')
  assert.deepEqual(last(page), ['/api/profiles/p1', { permissionMode: 'acceptEdits' }])
  assert.match(await mode.help.innerText(), /Any other command still asks/)
  assert.equal(await marks(page).count(), 0)

  await mode.box.selectOption('auto')
  await waitSays(page, 'Claude Code · Opus · auto mode')
  assert.deepEqual(last(page), ['/api/profiles/p1', { permissionMode: 'auto' }])
  assert.match(await mode.help.innerText(), /goes back to asking.*needs a model that supports it/)
  const mark = marks(page)
  assert.deepEqual([await mark.count(), await mark.getAttribute('role'), await mark.getAttribute('aria-label'), await mark.getAttribute('title')], [1, 'img', 'Goes on without asking', 'Goes on without asking you: Auto Mode'])
  assert.equal(await page.locator('.card.profile .nm').innerText(), 'Reviews»')

  await mode.box.selectOption('')
  await waitSays(page, 'Claude Code · Opus')
  assert.deepEqual(last(page), ['/api/profiles/p1', { permissionMode: '' }])
  assert.deepEqual([await marks(page).count(), 'permissionMode' in page.data.knowledge.profiles[0], page.posts.length], [0, false, 3])
})

test('a local profile is offered Accept Edits and not Auto Mode, and is summarized by it', async t => {
  const page = await world(t, 'settings', kept([profile('p1', 'Thinker', { engine: 'local', thinking: false })]))
  await edit(page, 'Thinker')
  const mode = field(page, 'Profile permission mode')
  assert.deepEqual(await options(mode.box), ['As Configured', 'Accept Edits'])
  await mode.box.selectOption('acceptEdits')
  await waitSays(page, 'fixture · no thinking · accept edits')
  assert.deepEqual(last(page), ['/api/profiles/p1', { permissionMode: 'acceptEdits' }])
  assert.equal(await marks(page).count(), 0)
  await mode.box.selectOption('')
  await waitSays(page, 'fixture · no thinking')
  assert.deepEqual([last(page), 'permissionMode' in page.data.knowledge.profiles[0]], [['/api/profiles/p1', { permissionMode: '' }], false])
})

test('a Codex profile sets a sandbox and approvals: a sandbox chosen with approvals as configured sets Ask You in the same save, and keeps As Configured out of the approvals while it stands', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Builds', { engine: 'codex', codexModel: 'gpt-x' })]), ...CODEX_ON })
  await edit(page, 'Builds')
  const sandbox = field(page, 'Profile sandbox'), approvals = field(page, 'Profile approvals')
  assert.deepEqual(await options(sandbox.box), ['As Configured', 'Read Only', 'Workspace Write'])
  assert.deepEqual(await options(approvals.box), ['As Configured', 'Ask You', 'Auto-review', 'Never Ask'])
  assert.deepEqual([await disabled(approvals.box), await page.getByLabel('Profile permission mode').count()], [[], 0])

  await approvals.box.selectOption('never')
  await waitSays(page, 'Codex · gpt-x · never asks')
  assert.deepEqual(last(page), ['/api/profiles/p1', { codexApprovals: 'never' }])
  assert.deepEqual([await marks(page).getAttribute('title'), await approvals.help.innerText()], ['Goes on without asking you: Never Ask', 'Nobody is asked: what the sandbox refuses fails back to the model.'])
  await approvals.box.selectOption('')
  await waitSays(page, 'Codex · gpt-x')
  assert.deepEqual([last(page), await marks(page).count()], [['/api/profiles/p1', { codexApprovals: '' }], 0])

  await sandbox.box.selectOption('read-only')
  await waitSays(page, 'Codex · gpt-x · read only sandbox · asks you')
  assert.deepEqual(page.posts.slice(2), [['/api/profiles/p1', { codexSandbox: 'read-only', codexApprovals: 'ask' }]])
  assert.deepEqual([await approvals.box.inputValue(), await disabled(approvals.box), await sandbox.help.innerText()], ['ask', ['As Configured'], "It can read files and write none. Network access is as Codex's own configuration has it."])

  await approvals.box.selectOption('auto-review')
  await waitSays(page, 'Codex · gpt-x · read only sandbox · auto-review')
  assert.deepEqual(last(page), ['/api/profiles/p1', { codexApprovals: 'auto-review' }])
  assert.deepEqual([await marks(page).getAttribute('title'), await sandbox.box.inputValue()], ['Goes on without asking you: Auto-review', 'read-only'])
  await sandbox.box.selectOption('workspace-write')
  await waitSays(page, 'Codex · gpt-x · workspace write sandbox · auto-review')
  assert.deepEqual(last(page), ['/api/profiles/p1', { codexSandbox: 'workspace-write' }])
  assert.match(await sandbox.help.innerText(), /^It can write in its directory\. Network access, and any other folders it may write to, are as Codex's own configuration has them\.$/)
  await approvals.box.selectOption('ask')
  await waitSays(page, 'Codex · gpt-x · workspace write sandbox · asks you')
  assert.equal(await marks(page).count(), 0)

  await sandbox.box.selectOption('')
  await waitSays(page, 'Codex · gpt-x · asks you')
  assert.deepEqual([last(page), await approvals.box.inputValue(), await disabled(approvals.box)], [['/api/profiles/p1', { codexSandbox: '' }], 'ask', []])
  assert.deepEqual(page.data.knowledge.profiles[0], { ...profile('p1', 'Builds', { engine: 'codex', codexModel: 'gpt-x' }), codexApprovals: 'ask' })
})

test('a refusal of a profile is shown, and the profile is as the service has it', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Builds', { engine: 'codex', codexSandbox: 'read-only' })]), ...CODEX_ON })
  await edit(page, 'Builds')
  const approvals = field(page, 'Profile approvals')
  assert.deepEqual(await disabled(approvals.box), ['As Configured'])
  await page.getByLabel('Profile Codex model').fill('gpt-y')
  await page.getByLabel('Profile Codex model').press('Tab')
  await page.locator('#toast').getByText('That did not work: a profile that sets a Codex sandbox sets its Codex approvals too').waitFor()
  assert.deepEqual(last(page), ['/api/profiles/p1', { codexModel: 'gpt-y' }])
  await page.waitForFunction(() => document.querySelector('[aria-label="Profile Codex model"]')?.value === '')
  assert.equal(await summary(page).innerText(), 'Codex · read only sandbox')
})

test('a profile changing engine keeps what its new engine has and nothing of the old one is shown, marked or sent', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Reviews', { permissionMode: 'auto' }), profile('p2', 'Plain', { permissionMode: 'acceptEdits' })]), ...CODEX_ON })
  await edit(page, 'Reviews')
  const runsOn = name => page.getByRole('group', { name: 'What a session runs on' }).getByRole('button', { name, exact: true })
  assert.equal(await marks(page).count(), 1)

  await runsOn('Codex').click()
  await page.getByLabel('Profile sandbox').waitFor()
  assert.deepEqual(last(page), ['/api/profiles/p1', { engine: 'codex' }])
  assert.deepEqual([await page.getByLabel('Profile permission mode').count(), await marks(page).count(), 'permissionMode' in page.data.knowledge.profiles[0]], [0, 0, false])
  await page.getByLabel('Profile approvals').selectOption('never')
  await waitSays(page, 'Codex · never asks')
  assert.equal(await marks(page).count(), 1)

  await runsOn('Claude Code').click()
  await page.getByLabel('Profile permission mode').waitFor()
  assert.deepEqual(last(page), ['/api/profiles/p1', { engine: 'claude' }])
  assert.deepEqual([await page.getByLabel('Profile permission mode').inputValue(), await marks(page).count(), await summary(page).innerText(), Object.keys(page.data.knowledge.profiles[0]).filter(k => k.startsWith('codex'))], ['', 0, 'Claude Code', []])

  await page.getByLabel('Profile permission mode').selectOption('auto')
  await waitSays(page, 'Claude Code · auto mode')
  await runsOn('fixture').click()
  await page.getByLabel('Profile temperature').waitFor()
  assert.deepEqual(last(page), ['/api/profiles/p1', { engine: 'local', permissionMode: '' }])
  assert.deepEqual([await options(page.getByLabel('Profile permission mode')), await marks(page).count(), await summary(page).innerText()], [['As Configured', 'Accept Edits'], 0, 'fixture · thinking'])

  await page.locator('.card.profile', { hasText: 'Plain' }).getByRole('button', { name: 'Edit' }).click()
  await runsOn('fixture').click()
  await page.waitForFunction(() => document.querySelector('.pedit [aria-label="Profile temperature"]'))
  assert.deepEqual(last(page), ['/api/profiles/p2', { engine: 'local' }])
  assert.equal(await page.getByLabel('Profile permission mode').inputValue(), 'acceptEdits')
})

test('a profile card carries the mark for Auto Mode, Auto-review and Never Ask, and for no other choice, engine or profile', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Auto', { permissionMode: 'auto' }), profile('p2', 'Edits', { permissionMode: 'acceptEdits' }), profile('p3', 'Review', { engine: 'codex', codexSandbox: 'workspace-write', codexApprovals: 'auto-review' }),
    profile('p4', 'Never', { engine: 'codex', codexApprovals: 'never' }), profile('p5', 'Asks', { engine: 'codex', codexSandbox: 'read-only', codexApprovals: 'ask' }), profile('p6', 'Open', { engine: 'opencode', permissionMode: 'auto' }),
    profile('p7', 'Stray', { engine: 'codex', permissionMode: 'auto' }), profile('p8', 'Plain')]), ...CODEX_ON })
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  const cards = page.locator('.card.profile')
  await cards.nth(7).waitFor()
  assert.deepEqual(await cards.evaluateAll(els => els.map(el => [el.querySelector('.nm').textContent.trim(), el.querySelector('.wmark.unasked')?.title ?? ''])), [
    ['Auto»', 'Goes on without asking you: Auto Mode'], ['Edits', ''], ['Review»', 'Goes on without asking you: Auto-review'], ['Never»', 'Goes on without asking you: Never Ask'], ['Asks', ''], ['Open', ''], ['Stray', ''], ['Plain', '']])
  assert.deepEqual(await cards.locator('.why').allInnerTexts(), ['Claude Code · auto mode', 'Claude Code · accept edits', 'Codex · workspace write sandbox · auto-review', 'Codex · never asks', 'Codex · read only sandbox · asks you', 'OpenCode', 'Codex', 'Claude Code'])
})

test('the New Session dialog is filled with a profile\'s permission mode for the engine it runs on, and sends one only where it is set', async t => {
  const page = await world(t, 'home', kept([profile('p1', 'Reviews', { default: true, dir: '/work/elsewhere', permissionMode: 'auto' }),
    profile('p2', 'Thinker', { engine: 'local', dir: '/work/elsewhere', permissionMode: 'acceptEdits' }), profile('p3', 'Plain', { dir: '/work/elsewhere' })]))
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  const runsOn = name => dialog.getByRole('group', { name: 'What it runs on' }).getByRole('button', { name, exact: true })
  const started = () => page.posts.filter(([url]) => url === '/api/sessions').map(([, body]) => body)
  const start = async prompt => {
    await field('prompt').fill(prompt)
    await dialog.getByRole('button', { name: 'Start Session' }).click()
    await page.waitForFunction(() => !document.querySelector('.modal.start'))
  }
  await page.getByRole('button', { name: 'New Session', exact: true }).click()
  assert.deepEqual([await field('permissionMode').inputValue(), await options(field('permissionMode'))], ['auto', ['As Configured', 'Accept Edits', 'Auto Mode']])
  await runsOn('fixture').click()
  assert.deepEqual([await field('permissionMode').inputValue(), await options(field('permissionMode'))], ['', ['As Configured', 'Accept Edits']])
  assert.equal(await page.evaluate(() => startDraft.local.permissionMode), '')
  await runsOn('Claude Code').click()
  assert.equal(await field('permissionMode').inputValue(), 'auto')
  await start('Review it')
  assert.deepEqual(started().at(-1), { dir: '/work/elsewhere', name: '', prompt: 'Review it', role: '', effort: '', model: '', effortLevel: '', permissionMode: 'auto' })

  await page.keyboard.press('n')
  await field('profile').selectOption('p2')
  assert.deepEqual([await field('permissionMode').inputValue(), await options(field('permissionMode'))], ['acceptEdits', ['As Configured', 'Accept Edits']])
  await start('Think it over')
  assert.deepEqual(started().at(-1), { dir: '/work/elsewhere', name: '', prompt: 'Think it over', role: '', effort: '', local: { thinking: true, temperature: null }, permissionMode: 'acceptEdits' })

  await page.keyboard.press('n')
  await field('profile').selectOption('p3')
  assert.equal(await field('permissionMode').inputValue(), '')
  await start('Plain work')
  assert.deepEqual(started().at(-1), { dir: '/work/elsewhere', name: '', prompt: 'Plain work', role: '', effort: '', model: '', effortLevel: '' })

  await page.keyboard.press('n')
  await field('permissionMode').selectOption('acceptEdits')
  await field('profile').selectOption('p1')
  assert.equal(await field('permissionMode').inputValue(), 'auto')
  await field('permissionMode').selectOption('acceptEdits')
  await start('Edit it')
  assert.deepEqual([started().length, started().at(-1).permissionMode], [4, 'acceptEdits'])
})

test('the page offers, sends and names no mode that turns permission checks off', async t => {
  const source = readFileSync(join(__dirname, '..', 'index.html'), 'utf8')
  assert.equal(/bypassPermissions|dontAsk|danger-full-access|dangerously/i.test(source), false)
})

/* What a profile's editor says where the service takes no permissions. */
const OLDER = 'This Slorp is older than its page and needs restarting to set permissions.'
const posted = async (page, count) => { for (let tries = 0; tries < 300 && page.posts.length < count; tries++) await new Promise(resolve => setTimeout(resolve, 10)) }
const startFrom = (page, name) => page.locator('.card.profile', { hasText: name }).getByRole('button', { name: 'New Session' }).click()

test('with no Claude Code permissions in the service, a Claude Code or local profile has no Permission Mode, says why, and its summary and card carry nothing of one', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Reviews', { model: 'opus', permissionMode: 'auto' }), profile('p2', 'Thinker', { engine: 'local', permissionMode: 'acceptEdits' }),
    profile('p3', 'Builds', { engine: 'codex', codexSandbox: 'read-only', codexApprovals: 'never' })]), ...CODEX_ON, off: ['claude'] })
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  await page.locator('.card.profile').nth(2).waitFor()
  assert.deepEqual(await page.locator('.card.profile .why').allInnerTexts(), ['Claude Code · Opus', 'fixture · thinking', 'Codex · read only sandbox · never asks'])
  assert.deepEqual(await page.locator('.card.profile').evaluateAll(els => els.map(el => el.querySelector('.wmark.unasked')?.title ?? '')), ['', '', 'Goes on without asking you: Never Ask'])
  for (const name of ['Reviews', 'Thinker']) {
    await edit(page, name)
    assert.deepEqual([await page.getByLabel('Profile permission mode').count(), await page.locator('.pedit .none').allInnerTexts()], [0, [OLDER]], name)
  }
  await edit(page, 'Builds')
  assert.deepEqual([await page.getByLabel('Profile sandbox').count(), await page.getByLabel('Profile approvals').count(), await page.locator('.pedit .none').count()], [1, 1, 0])
})

test('with no Claude Code permissions in the service, a change to a profile sends nothing of a mode, nor does making it a local one', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Reviews', { model: 'opus', permissionMode: 'auto' })]), off: ['claude'] })
  await edit(page, 'Reviews')
  await page.getByLabel('Profile model').selectOption('sonnet')
  await posted(page, 1)
  assert.deepEqual(page.posts, [['/api/profiles/p1', { model: 'sonnet' }]])
  await page.getByRole('group', { name: 'What a session runs on' }).getByRole('button', { name: 'fixture', exact: true }).click()
  await posted(page, 2)
  assert.deepEqual(page.posts, [['/api/profiles/p1', { model: 'sonnet' }], ['/api/profiles/p1', { engine: 'local' }]])
})

/* The New Session dialog, and the line it says a held choice cannot be honored in. */
const startDialog = page => {
  const dialog = page.getByRole('dialog', { name: 'New Session' })
  return { dialog, field: name => dialog.locator(`[name="${name}"]`), start: dialog.getByRole('button', { name: 'Start Session' }), status: dialog.locator('#start-status'),
    asConfigured: dialog.getByRole('button', { name: 'Set As Configured' }) }
}
const sessionsPosted = page => page.posts.filter(([url]) => url === '/api/sessions').map(([, body]) => body)
/* Waits for a session to be started or for the dialog to say why it was not. */
async function settled(page, status) {
  for (let tries = 0; tries < 300 && !sessionsPosted(page).length && !await status.count(); tries++) await new Promise(resolve => setTimeout(resolve, 10))
}
const NOT_TAKEN = (names, them) => `This Slorp is older than its page and does not take ${names}: restart it, or set ${them} back to As Configured.`

test('with no Claude Code permissions in the service, a New Session dialog started from a profile that sets a mode says so, posts nothing, and goes ahead once the mode is set back to As Configured', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Reviews', { default: true, dir: '/work/elsewhere', permissionMode: 'auto' }),
    profile('p2', 'Thinker', { engine: 'local', dir: '/work/elsewhere', permissionMode: 'acceptEdits' }), profile('p3', 'Plain', { dir: '/work/elsewhere' })]), off: ['claude'] })
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  const { field, start, status, asConfigured } = startDialog(page)

  await startFrom(page, 'Reviews')
  await field('prompt').fill('Review it')
  assert.deepEqual([await field('model').count(), await field('permissionMode').count(), await status.innerText(), await start.isDisabled()], [1, 0, NOT_TAKEN('Auto Mode', 'it'), true])
  assert.deepEqual(sessionsPosted(page), [])
  await asConfigured.click()
  assert.deepEqual([await status.count(), await start.isDisabled()], [0, false])
  await start.click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  assert.deepEqual(sessionsPosted(page), [{ dir: '/work/elsewhere', name: '', prompt: 'Review it', role: '', effort: '', model: '', effortLevel: '' }])

  await startFrom(page, 'Thinker')
  await field('prompt').fill('Think it over')
  assert.deepEqual([await field('temperature').count(), await field('permissionMode').count(), await status.innerText(), await start.isDisabled()], [1, 0, NOT_TAKEN('Accept Edits', 'it'), true])
  await asConfigured.click()
  await start.click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  assert.deepEqual(sessionsPosted(page).at(-1), { dir: '/work/elsewhere', name: '', prompt: 'Think it over', role: '', effort: '', local: { thinking: true, temperature: null } })

  await startFrom(page, 'Plain')
  await field('prompt').fill('Plain work')
  assert.deepEqual([await field('permissionMode').count(), await status.count(), await start.isDisabled()], [0, 0, false])
  await start.click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  assert.deepEqual(sessionsPosted(page).at(-1), { dir: '/work/elsewhere', name: '', prompt: 'Plain work', role: '', effort: '', model: '', effortLevel: '' })
})

test('a New Session dialog holding a Claude Code or local mode posts nothing when the service stops taking it, says so, and goes ahead once the mode is set back to As Configured', async t => {
  const page = await world(t, 'settings', kept([profile('p1', 'Reviews', { default: true, dir: '/work/elsewhere', permissionMode: 'auto' }), profile('p2', 'Thinker', { engine: 'local', dir: '/work/elsewhere', permissionMode: 'acceptEdits' })]))
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  const { dialog, field, start, status, asConfigured } = startDialog(page)
  const take = on => page.evaluate(on => { capabilities.claude.permissions = on || undefined }, on)

  await startFrom(page, 'Reviews')
  await field('prompt').fill('Review it')
  assert.deepEqual([await field('permissionMode').inputValue(), await status.count()], ['auto', 0])
  await take(false)
  await start.click()
  await settled(page, status)
  assert.deepEqual(sessionsPosted(page), [])
  assert.deepEqual([await status.innerText(), await dialog.count(), await start.isDisabled(), await field('permissionMode').count()], [NOT_TAKEN('Auto Mode', 'it'), 1, true, 0])
  await asConfigured.click()
  await start.click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  assert.deepEqual(sessionsPosted(page), [{ dir: '/work/elsewhere', name: '', prompt: 'Review it', role: '', effort: '', model: '', effortLevel: '' }])

  await take(true)
  await startFrom(page, 'Thinker')
  await field('prompt').fill('Think it over')
  assert.equal(await field('permissionMode').inputValue(), 'acceptEdits')
  await take(false)
  await page.keyboard.press('ControlOrMeta+Enter')
  await settled(page, status)
  assert.equal(sessionsPosted(page).length, 1)
  assert.deepEqual([await status.innerText(), await dialog.count(), await start.isDisabled()], [NOT_TAKEN('Accept Edits', 'it'), 1, true])
  await asConfigured.click()
  await start.click()
  await page.waitForFunction(() => !document.querySelector('.modal.start'))
  assert.deepEqual(sessionsPosted(page).at(-1), { dir: '/work/elsewhere', name: '', prompt: 'Think it over', role: '', effort: '', local: { thinking: true, temperature: null } })
})

test('a profile change to a permission the service stops taking is refused with a word and not shown as made, making it a local one clears nothing the service does not take, and a change to anything else still goes', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Reviews', { dir: '/work/elsewhere', model: 'opus', permissionMode: 'auto' }), profile('p2', 'Builds', { engine: 'codex', codexModel: 'gpt-x' })]), ...CODEX_ON })
  await edit(page, 'Reviews')
  const mode = page.getByLabel('Profile permission mode')
  await mode.waitFor()
  await page.evaluate(() => { capabilities.claude.permissions = undefined })
  await mode.selectOption('acceptEdits')
  await page.locator('#toast').getByText(OLDER).waitFor()
  assert.deepEqual([page.posts, await page.evaluate(() => profileById('p1').permissionMode)], [[], 'auto'])
  await page.getByRole('group', { name: 'What a session runs on' }).getByRole('button', { name: 'fixture', exact: true }).click()
  await posted(page, 1)
  assert.deepEqual(page.posts, [['/api/profiles/p1', { engine: 'local' }]])
  await page.getByLabel('Profile model').selectOption('sonnet')
  await posted(page, 2)
  assert.deepEqual(page.posts.at(-1), ['/api/profiles/p1', { model: 'sonnet' }])

  await edit(page, 'Builds')
  await page.getByLabel('Profile sandbox').waitFor()
  await page.evaluate(() => { capabilities.codex.permissions = undefined })
  await page.getByLabel('Profile sandbox').selectOption('read-only')
  await page.locator('#toast').getByText(OLDER).waitFor()
  assert.deepEqual([page.posts.length, await page.evaluate(() => [profileById('p2').codexSandbox, profileById('p2').codexApprovals])], [2, [undefined, undefined]])
  await page.getByLabel('Profile Codex model').fill('gpt-y')
  await page.getByLabel('Profile Codex model').press('Tab')
  await posted(page, 3)
  assert.deepEqual(page.posts.at(-1), ['/api/profiles/p2', { codexModel: 'gpt-y' }])
})

test('with no Codex permissions in the service, a Codex profile has no Sandbox or Approvals, says why, and its summary and card carry nothing of them', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Builds', { engine: 'codex', codexModel: 'gpt-x', codexSandbox: 'workspace-write', codexApprovals: 'never' }),
    profile('p2', 'Reviews', { permissionMode: 'auto' })]), ...CODEX_ON, off: ['codex'] })
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  await page.locator('.card.profile').nth(1).waitFor()
  assert.deepEqual(await page.locator('.card.profile .why').allInnerTexts(), ['Codex · gpt-x', 'Claude Code · auto mode'])
  assert.deepEqual(await page.locator('.card.profile').evaluateAll(els => els.map(el => el.querySelector('.wmark.unasked')?.title ?? '')), ['', 'Goes on without asking you: Auto Mode'])
  await edit(page, 'Builds')
  assert.deepEqual([await page.getByLabel('Profile sandbox').count(), await page.getByLabel('Profile approvals').count(), await page.locator('.pedit .none').allInnerTexts()], [0, 0, [OLDER]])
  await page.getByLabel('Profile Codex model').fill('gpt-y')
  await page.getByLabel('Profile Codex model').press('Tab')
  await posted(page, 1)
  assert.deepEqual(page.posts, [['/api/profiles/p1', { codexModel: 'gpt-y' }]])
  await edit(page, 'Reviews')
  assert.deepEqual([await page.getByLabel('Profile permission mode').count(), await page.locator('.pedit .none').count()], [1, 0])
})

test('Codex\'s Workspace Write and Read Only say what Slorp can promise of them, and leave network access and other folders to Codex\'s own configuration', async t => {
  const page = await world(t, 'settings', { ...kept([profile('p1', 'Builds', { engine: 'codex', codexModel: 'gpt-x' })]), ...CODEX_ON })
  await edit(page, 'Builds')
  const sandbox = field(page, 'Profile sandbox')
  await sandbox.box.selectOption('workspace-write')
  assert.equal(await sandbox.help.innerText(), "It can write in its directory. Network access, and any other folders it may write to, are as Codex's own configuration has them.")
  await sandbox.box.selectOption('read-only')
  assert.equal(await sandbox.help.innerText(), "It can read files and write none. Network access is as Codex's own configuration has it.")
  const source = readFileSync(join(__dirname, '..', 'index.html'), 'utf8')
  assert.equal(/no network/i.test(source), false)
})

test('with no default profile the New Session dialog opens with none, and without profiles it does not ask for one', async t => {
  const page = await world(t, 'home', kept([profile('p1', 'Reviews', { model: 'opus' })]))
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  await page.getByRole('button', { name: 'New Session', exact: true }).click()
  assert.deepEqual([await field('profile').inputValue(), await field('model').inputValue()], ['', ''])
  await field('profile').selectOption('p1')
  assert.equal(await field('model').inputValue(), 'opus')
  const bare = await world(t, 'home')
  await bare.getByRole('button', { name: 'New Session', exact: true }).click()
  await bare.getByRole('dialog', { name: 'New Session' }).locator('[name=prompt]').waitFor()
  assert.equal(await bare.getByRole('dialog', { name: 'New Session' }).locator('[name=profile]').count(), 0)
})

test('the defaults a browser kept before there were profiles become the default profile, once', async t => {
  const page = await world(t, 'home')
  await page.locator('.home').waitFor()
  await page.evaluate(() => {
    const state = JSON.parse(localStorage.getItem('slorp.proto.v1') || '{}')
    localStorage.setItem('slorp.proto.v1', JSON.stringify({ ...state, startOpts: { engine: 'claude', dir: '/work/elsewhere', effort: 'pair', role: 'gone', model: 'opus', temperature: '' } }))
  })
  await page.reload()
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  await page.waitForFunction(() => !('startOpts' in JSON.parse(localStorage.getItem('slorp.proto.v1'))))
  assert.deepEqual(page.posts, [['/api/profiles', { name: 'Default', default: true, engine: 'claude', dir: '/work/elsewhere', effort: 'pair', role: '', terminal: false, model: 'opus', effortLevel: '', thinking: true, temperature: null }]])
  await page.getByRole('button', { name: 'New Session', exact: true }).click()
  await page.waitForFunction(() => document.querySelector('.modal.start [name=profile]')?.value === 'p1')
  assert.deepEqual([await field('dir').inputValue(), await field('effortPick').inputValue(), await field('model').inputValue()], ['/work/elsewhere', 'pair', 'opus'])
  await page.reload()
  await page.locator('.home').waitFor()
  assert.equal(page.posts.length, 1)
})

test('Home lists a stopped session as your turn, with what it last said, a box to answer in and a way to set it aside', async t => {
  const page = await world(t, 'home')
  const turn = page.locator('.qi').filter({ hasText: 'Tidy the importer' })
  await turn.waitFor()
  assert.deepEqual(await page.locator('.home .sec > .label > span:first-child').allInnerTexts(), ['NEEDS YOU (1)', 'YOUR TURN (1)', 'TODAY'])
  assert.equal(await page.locator('.qi').count(), 2)
  assert.equal(await turn.locator('.st').innerText(), 'Done. The importer is tidy. Want the tests next?')
  await page.keyboard.press('j')
  assert.equal(await turn.locator('.qsaid b').innerText(), 'Done.')
  await turn.getByPlaceholder('Say something to this session…').fill('Yes, the tests')
  await turn.getByRole('button', { name: 'Send' }).click()
  await page.waitForFunction(() => document.querySelector('.qi.open textarea')?.value === '')
  assert.deepEqual(page.posts.find(([url]) => url === '/api/sessions/quiet/reply'), ['/api/sessions/quiet/reply', { text: 'Yes, the tests' }])
  await turn.getByRole('button', { name: 'Not Now' }).click()
  await turn.waitFor({ state: 'detached' })
  assert.equal(await page.locator('.qi.open .qh .t').innerText(), 'Which retry policy?')
  await page.getByRole('button', { name: 'Undo' }).click()
  await turn.locator('.qsaid').waitFor()
})

test('the legacy Attention view is there only while Settings keeps it, and the logo leads Home', async t => {
  const page = await world(t, 'settings')
  const keep = page.getByRole('group', { name: 'Show Legacy Attention View' }), tabs = () => page.locator('#nav button').allInnerTexts()
  await keep.waitFor()
  assert.equal(await keep.locator('button.on').innerText(), 'Off')
  assert.deepEqual((await tabs()).slice(0, 2), ['Home1', 'Efforts'])
  await keep.getByRole('button', { name: 'On' }).click()
  assert.deepEqual((await tabs()).slice(0, 3), ['Home1', 'Attention', 'Efforts'])
  await page.locator('#nav button', { hasText: 'Attention' }).click()
  await page.locator('.brief').waitFor()
  assert.equal(new URL(page.url()).hash, '#attention')
  assert.equal(await page.locator('.row.sel .t').innerText(), 'Which retry policy?')
  assert.match(await page.locator('.pane.detail h1').innerText(), /^Wire the outbox/)
  await page.locator('a.brand').click()
  await page.locator('.home').waitFor()
  assert.equal(new URL(page.url()).hash, '#home')
  await page.goto(page.url().replace('#home', '#settings'))
  await keep.getByRole('button', { name: 'Off' }).click()
  assert.deepEqual((await tabs()).slice(0, 2), ['Home1', 'Efforts'])
  await page.evaluate(() => { location.hash = 'attention' })
  await page.locator('.home').waitFor()
  assert.equal(await page.locator('.brief').count(), 0)
})

test('a session page puts the box to answer in after its last exchange', async t => {
  const page = await world(t, 'sessions')
  const inner = page.locator('.pane.detail .inner')
  await inner.locator('.need textarea').waitFor()
  const parts = await inner.evaluate(el => [...el.children].map(child => child.classList[0]))
  assert.ok(parts.indexOf('tabbody') >= 0 && parts.indexOf('tabbody') < parts.indexOf('need'), parts.join(' '))
  const head = await inner.locator('.crumb').allInnerTexts()
  assert.equal(head.length, 3)
  assert.match(head[0], /pair ›\s*Wire the outbox$/)
  assert.equal(head[1], 'Claude Code')
  assert.match(head[2], /^Opus 5\.5\s*50k \/ 200k \(25%\)\s*awaiting you\s*active 2m ago$/)
})

test('an insight Claude Code offers in passing is set apart from the rest of what it wrote', async t => {
  const page = await world(t, 'sessions')
  await page.locator('.pane.detail .inner').waitFor()
  const rule = '─'.repeat(40), said = ['Done.', '`★ Insight ' + rule + '`', '- Rebasing keeps **history** linear.', '`' + rule + '`', 'Next?'].join('\n')
  const [html, gist] = await page.evaluate(text => [md(text), gist(text)], said)
  assert.equal(html, '<div class="md"><p>Done.</p><aside class="tip"><b>★ Insight</b><div class="md"><ul><li>Rebasing keeps <b>history</b> linear.</li></ul></div></aside><p>Next?</p></div>')
  assert.equal(gist, 'Done. Rebasing keeps history linear. Next?')
  assert.equal(await page.evaluate(text => md(text), '`★ Insight ' + rule + '`\nnever closed'), '<div class="md"><p><code>★ Insight ' + rule + '</code><br>never closed</p></div>')
})

test('the top bar counts tokens before cost and says when the local model is at work', async t => {
  const page = await world(t, 'sessions')
  const model = page.locator('#tools .model')
  await model.waitFor()
  assert.equal(await model.locator('.dot.ready').count(), 1)
  await page.evaluate(() => {
    Object.assign(live[0], { used: { in: 1000, out: 500, cacheWrite: 0, cacheRead: 0 }, costUsd: 1.5 })
    summarizer.doing = 'describe quiet'
    render()
  })
  assert.equal(await page.locator('#used').innerText(), '2k tokens · ≈$1.50')
  assert.equal(await model.innerText(), 'live · fixture · ✦describing')
  assert.equal(await model.locator('.dot.running').count(), 1)
  assert.equal(await model.getAttribute('title'), 'The local model is at work: describe quiet')
})

test('a large effort card shows the three most pressing things that need you until asked for them all', async t => {
  const items = ['w0', 'w1', 'w2', 'w3'].map((id, i) => ({ id: `ask-${id}`, sessionId: id, kind: 'question', title: `Question ${i + 1}`, ask: 'Pick one.', urgency: 'awaiting', at: ago(i + 1), replies: [] }))
  const page = await world(t, 'efforts', { items })
  await page.locator('.ecard[data-id="fleet"] .eh').click()
  const needs = page.locator('.ebig .sec').filter({ hasText: 'Needs You (4)' })
  await needs.waitFor()
  assert.deepEqual(await needs.locator('.row .t').allInnerTexts(), ['Question 1', 'Question 2', 'Question 3'])
  await needs.getByRole('button', { name: 'Show all four' }).click()
  assert.equal(await needs.locator('.row').count(), 4)
  await needs.getByRole('button', { name: 'Show Fewer' }).click()
  assert.equal(await needs.locator('.row').count(), 3)
})

test('a session or a thing that needs you is dragged from one card on the board to another to file it there', async t => {
  const page = await world(t, 'efforts')
  const card = id => page.locator(`.board .ecard[data-id="${id}"]`), filed = () => page.posts.filter(([url]) => url.endsWith('/effort'))
  await card('solo').locator('.en').waitFor()
  await card('solo').locator('.en', { hasText: 'Tidy the importer' }).dragTo(card('pair'))
  await page.waitForFunction(() => document.querySelector('#toast.show'))
  assert.deepEqual(filed(), [['/api/sessions/quiet/effort', { effort: 'pair' }]])
  await card('pair').locator('.en', { hasText: 'Which retry policy?' }).dragTo(card('fleet'))
  await page.waitForFunction(() => document.querySelectorAll('.ecard.drop').length === 0)
  assert.deepEqual(filed()[1], ['/api/sessions/asks/effort', { effort: 'fleet' }])
  await card('pair').locator('.en', { hasText: 'Benchmark the loader' }).dragTo(card('pair').locator('.eh'))
  assert.equal(filed().length, 2)
})

const github = { integrations: [{ id: 'github', name: 'GitHub', enabled: true, available: true, lookups: [], watches: [] }] }

test('a pull request is dragged onto an effort to file it there on its own', async t => {
  const pull = { source: 'github', repo: 'acme/widgets', number: 7, title: 'Prune old snapshots', url: 'https://github.com/acme/widgets/pull/7', author: 'marta', mine: true, at: ago(30), needs: 'Waiting on review', effort: 'solo' }
  const page = await world(t, 'efforts', { ...github, pullRequests: [pull] })
  await page.locator('.ecard[data-id="solo"] .eh').click()
  await page.locator('.ebig').getByRole('tab', { name: /^PRs/ }).click()
  await page.locator('.ebig .tabbody .row', { hasText: 'Prune old snapshots' }).dragTo(page.locator('.estack .ecard[data-id="pair"]'))
  await page.waitForFunction(() => document.querySelector('#toast.show'))
  assert.deepEqual(page.posts.filter(([url]) => /effort$/.test(url)), [['/api/pulls/effort', { pull: 'acme/widgets#7', effort: 'pair' }]])
  assert.equal(await page.locator('#toast').innerText(), 'acme/widgets#7 filed under pair')
})

test("a pull request's page files it on its own, back with its repository, or files the whole repository", async t => {
  const pull = { source: 'github', repo: 'acme/widgets', number: 7, title: 'Prune old snapshots', url: 'https://github.com/acme/widgets/pull/7', author: 'marta', mine: true, at: ago(30), needs: 'Waiting on review', effort: 'solo', effortVia: 'you', points: [] }
  const page = await world(t, 'pulls', { ...github, pullRequests: [pull] })
  const menu = page.locator('#acts')
  await page.locator('.crumb', { hasText: 'filed by you' }).waitFor()
  const pick = async (part, to) => {
    await menu.locator('summary.icon').click()
    if (part) await menu.locator('summary', { hasText: part }).click()
    await menu.getByRole('button', { name: to, exact: true }).click()
  }
  await pick('Move To', 'pair')
  await pick('', 'File With acme/widgets Again')
  await pick('File All of acme/widgets Under', 'fleet')
  await page.waitForFunction(() => document.querySelector('#toast.show'))
  assert.deepEqual(page.posts.filter(([url]) => /effort$/.test(url)), [
    ['/api/pulls/effort', { pull: 'acme/widgets#7', effort: 'pair' }],
    ['DELETE /api/pulls/effort', { pull: 'acme/widgets#7' }],
    ['/api/repos/effort', { repo: 'acme/widgets', effort: 'fleet' }],
  ])
})

const mac = { platform: 'darwin', terminal: { apps: [{ id: 'iterm', name: 'iTerm2' }, { id: 'terminal', name: 'Terminal' }], default: 'iterm' } }

test('a background session and a closed one are opened in the terminal Slorp was started from, or the one chosen', async t => {
  const page = await world(t, 'sessions', { ...mac,
    sessions: [{ ...session('bg', 'solo', 'Runs in the background', 'idle', 3), kind: 'background', job: 'j1' }, session('mine', 'solo', 'Runs in my terminal', 'idle', 5)],
    archive: [{ ...session('shut', 'solo', 'Closed yesterday', 'idle', 900), endedAt: ago(800) }] })
  const opened = () => page.posts.filter(([url]) => url.endsWith('/terminal'))
  const button = page.locator('.pane.detail').getByRole('button', { name: 'Open in iTerm2' })
  await page.locator('.pane.list .row', { hasText: 'Runs in the background' }).click()
  await button.click()
  await page.waitForFunction(() => document.querySelector('#toast.show')?.textContent.includes('Opened in iTerm2'))
  assert.deepEqual(opened(), [['/api/sessions/bg/terminal', {}]])
  await page.locator('.pane.list .row', { hasText: 'Runs in my terminal' }).click()
  await page.locator('.pane.detail h1', { hasText: 'Runs in my terminal' }).waitFor()
  assert.equal(await button.count(), 0)
  await page.locator('.pane.list .ghead .name', { hasText: 'Closed' }).click()
  await page.locator('.pane.list .row', { hasText: 'Closed yesterday' }).click()
  await button.click()
  await page.waitForFunction(() => document.querySelectorAll('#toast.show').length && window.fetch)
  assert.deepEqual(opened().map(([url]) => url), ['/api/sessions/bg/terminal', '/api/sessions/shut/terminal'])
  await page.getByRole('button', { name: 'Settings' }).click()
  assert.equal(await page.getByLabel('Terminal', { exact: true }).inputValue(), 'iterm')
  await page.getByLabel('Terminal', { exact: true }).selectOption('terminal')
  await page.waitForFunction(() => true)
  assert.deepEqual(page.posts.filter(([url]) => url === '/api/settings'), [['/api/settings', { terminal: 'terminal' }]])
})

test('nothing offers a terminal where Slorp knows of none', async t => {
  const page = await world(t, 'sessions', { platform: 'linux', terminal: { apps: [], default: '' },
    sessions: [{ ...session('bg', 'solo', 'Runs in the background', 'idle', 3), kind: 'background', job: 'j1' }] })
  await page.locator('.pane.detail h1', { hasText: 'Runs in the background' }).waitFor()
  assert.equal(await page.getByRole('button', { name: /^Open in / }).count(), 0)
  assert.equal(await page.getByRole('button', { name: 'New Session', exact: true }).getAttribute('title'), 'Start a session (n)')
  await page.keyboard.press('n')
  assert.equal(await page.getByRole('dialog', { name: 'New Session' }).locator('[name=terminal]').count(), 0)
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: 'Settings' }).click()
  await page.locator('.card.set').first().waitFor()
  assert.equal(await page.getByLabel('Terminal', { exact: true }).count(), 0)
})

test('a new session is opened in a terminal once it is running, when the dialog or its profile asks for that', async t => {
  const page = await world(t, 'settings', { ...mac, sessions: [{ ...session('bg', 'solo', 'Runs in the background', 'idle', 3), kind: 'background', job: 'j1' }] },
    { '/api/sessions': { sessionId: 'bg' } })
  const dialog = page.getByRole('dialog', { name: 'New Session' }), tick = dialog.getByLabel('Open it in iTerm2 once it has started')
  await page.getByRole('button', { name: 'New Session', exact: true }).waitFor()
  await page.keyboard.press('n')
  assert.equal(await tick.isChecked(), false)
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  await page.locator('form[data-form="profiles"]').getByLabel('Name').fill('In a terminal')
  await page.getByRole('button', { name: 'Add Profile' }).click()
  await page.getByRole('group', { name: 'Default profile' }).getByRole('button', { name: 'On' }).click()
  await page.getByRole('group', { name: 'Open in Terminal' }).getByRole('button', { name: 'On' }).click()
  await page.waitForFunction(() => document.querySelector('.card.profile .meta')?.textContent === 'opened in iTerm2' && document.querySelector('.card.profile .tag'))
  await page.keyboard.press('n')
  assert.equal(await tick.isChecked(), true)
  await dialog.locator('[name=dir]').fill('/work/solo')
  await dialog.locator('[name=prompt]').fill('Carry on')
  assert.equal(await tick.isChecked(), true)
  await dialog.getByRole('button', { name: 'Start Session' }).click()
  await page.waitForFunction(() => document.querySelector('#toast.show')?.textContent.includes('Opened in iTerm2'))
  assert.deepEqual(page.posts.filter(([url]) => url.endsWith('/terminal')), [['/api/sessions/bg/terminal', {}]])
})

const spaces = { knowledge: { questions: [], context: [], routing: [], roles: [], workspaces: [{ id: 'w1', name: 'Pairing', dir: '/work/pair' }, { id: 'w2', name: 'Elsewhere', dir: '/work/elsewhere' }] } }

test('workspaces are kept under Knowledge, each saying where it files and leading to a session started there', async t => {
  const page = await world(t, 'knowledge', spaces)
  await page.getByRole('button', { name: /^Workspaces/ }).click()
  const cards = page.locator('.pane.detail .card')
  assert.deepEqual(await cards.locator('.nm').allInnerTexts(), ['Pairing', 'Elsewhere'])
  assert.deepEqual(await cards.locator('.why').allInnerTexts(), ['/work/pair', '/work/elsewhere'])
  assert.deepEqual(await cards.locator('.meta').allInnerTexts(), ['pair\ntwo open sessions', 'files under no effort\nno open sessions'])
  const form = page.locator('form[data-form="workspaces"]')
  await form.getByLabel('Name').fill('  Solo work ')
  await form.getByLabel('Directory').fill('/work/solo')
  await form.getByRole('button', { name: 'Add' }).click()
  await page.waitForFunction(() => document.querySelector('#toast.show')?.textContent.includes('Solo work is now a workspace'))
  await cards.nth(1).getByRole('button', { name: 'Remove' }).click()
  await page.waitForFunction(() => document.querySelector('#toast.show')?.textContent.includes('Removed'))
  assert.deepEqual(page.posts.filter(([url]) => url.includes('/api/kb/')), [['/api/kb/workspaces', { name: 'Solo work', dir: '/work/solo' }], ['DELETE /api/kb/workspaces/w2', {}]])
  await cards.first().getByRole('button', { name: 'New Session' }).click()
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  assert.deepEqual([await field('workspace').inputValue(), await field('dir').inputValue(), await field('effortPick').inputValue()], ['w1', '/work/pair', 'pair'])
})

test('the New Session dialog asks for a workspace, and for a directory only when none of them will do', async t => {
  const page = await world(t, 'home', spaces)
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  const typed = () => field('dir').isVisible()
  await page.getByRole('button', { name: 'New Session', exact: true }).click()
  assert.deepEqual(await field('workspace').locator('option').allInnerTexts(), ['Choose a Workspace…', 'Pairing — /work/pair', 'Elsewhere — /work/elsewhere', 'Another Directory…'])
  assert.deepEqual([await field('workspace').inputValue(), await typed()], ['', false])
  assert.equal(await field('workspace').evaluate(el => el === document.activeElement), true)
  assert.equal(await dialog.getByRole('button', { name: 'Start Session' }).isDisabled(), true)
  await field('prompt').fill('Carry on')
  await field('workspace').selectOption('w2')
  assert.deepEqual([await field('dir').inputValue(), await typed(), await field('effortPick').inputValue()], ['/work/elsewhere', false, ''])
  await field('workspace').selectOption('w1')
  assert.deepEqual([await field('dir').inputValue(), await typed(), await field('effortPick').inputValue(), await field('prompt').inputValue()], ['/work/pair', false, 'pair', 'Carry on'])
  assert.equal(await field('workspace').locator('option').first().innerText(), 'Pairing — /work/pair')

  await field('workspace').selectOption('__other')
  assert.deepEqual([await field('dir').inputValue(), await typed()], ['', true])
  assert.equal(await field('dir').evaluate(el => el === document.activeElement), true)
  await field('dir').fill('/work/elsewhere')
  assert.deepEqual([await field('workspace').inputValue(), await typed()], ['__other', true])
  await field('effortPick').selectOption('solo')
  assert.deepEqual([await field('dir').inputValue(), await field('workspace').inputValue(), await typed()], ['/work/solo', '__other', true])
  await field('effortPick').selectOption('pair')
  assert.deepEqual([await field('dir').inputValue(), await field('workspace').inputValue(), await typed()], ['/work/pair', 'w1', false])

  await field('workspace').selectOption('__other')
  await field('dir').fill('/work/thing/')
  await dialog.getByRole('button', { name: 'Start Session' }).click()
  await page.locator('#toast.show').getByRole('button', { name: 'Save its directory as a workspace' }).click()
  await page.waitForFunction(() => document.querySelector('#toast.show')?.textContent.includes('thing is now a workspace'))
  assert.deepEqual(page.posts.filter(([url]) => url.includes('/api/kb/')), [['/api/kb/workspaces', { name: 'thing', dir: '/work/thing/' }]])
  assert.equal(page.posts.find(([url]) => url === '/api/sessions')[1].dir, '/work/thing/')
})

test('the directory of a profile is a workspace, or one typed when none of them will do', async t => {
  const page = await world(t, 'settings', { knowledge: { ...spaces.knowledge, profiles: [profile('p1', 'Reviews', { default: true })] } })
  await page.getByRole('button', { name: /^Session Profiles/ }).click()
  await page.locator('.card.profile').getByRole('button', { name: 'Edit' }).click()
  const space = page.getByLabel('Profile workspace'), dir = page.getByLabel('Profile directory')
  const dialog = page.getByRole('dialog', { name: 'New Session' }), field = name => dialog.locator(`[name="${name}"]`)
  const opens = async () => {
    await page.keyboard.press('Control+n')
    const got = [await field('workspace').inputValue(), await field('dir').inputValue()]
    await page.keyboard.press('Escape')
    return got
  }
  const sent = () => page.posts.at(-1)[1].dir
  assert.deepEqual(await space.locator('option').allInnerTexts(), ['Left Open', 'Pairing — /work/pair', 'Elsewhere — /work/elsewhere', 'Another Directory…'])
  assert.deepEqual([await space.inputValue(), await dir.count()], ['', 0])
  await space.selectOption('w2')
  assert.deepEqual([await space.inputValue(), await dir.count(), sent()], ['w2', 0, '/work/elsewhere'])
  assert.deepEqual(await opens(), ['w2', '/work/elsewhere'])
  await space.selectOption('__other')
  await dir.waitFor()
  assert.equal(await dir.evaluate(el => el === document.activeElement), true)
  await dir.fill('/work/thing')
  await dir.press('Tab')
  assert.deepEqual([await space.inputValue(), await dir.inputValue(), sent()], ['__other', '/work/thing', '/work/thing'])
  assert.deepEqual(await opens(), ['__other', '/work/thing'])
  await dir.fill('/work/pair/')
  await dir.press('Tab')
  assert.deepEqual([await space.inputValue(), await dir.count()], ['w1', 0])
  await space.selectOption('')
  assert.deepEqual([sent(), await opens()], ['', ['', '']])
})

test('an OpenCode session Slorp runs is opened in a terminal where the service can attach to one', async t => {
  const run = { ...session('run', 'solo', 'Slorp runs this one', 'idle', 3), agent: 'opencode', job: 'j2', canStop: true }
  const mine = { ...session('mine', 'solo', 'This one is in my terminal', 'idle', 5), agent: 'opencode' }
  const page = await world(t, 'sessions', { ...mac, sessions: [run, mine], capabilities: { opencode: { attach: true } } })
  const button = page.locator('.pane.detail').getByRole('button', { name: 'Open in iTerm2' })
  await page.locator('.pane.list .row', { hasText: 'This one is in my terminal' }).click()
  await page.locator('.pane.detail h1', { hasText: 'This one is in my terminal' }).waitFor()
  assert.equal(await button.count(), 0)
  await page.locator('.pane.list .row', { hasText: 'Slorp runs this one' }).click()
  await button.click()
  await page.waitForFunction(() => document.querySelector('#toast.show')?.textContent.includes('Opened in iTerm2'))
  assert.deepEqual(page.posts.filter(([url]) => url.endsWith('/terminal')), [['/api/sessions/run/terminal', {}]])

  const without = await world(t, 'sessions', { ...mac, sessions: [run], capabilities: { opencode: { attach: false } } })
  await without.locator('.pane.detail h1', { hasText: 'Slorp runs this one' }).waitFor()
  assert.equal(await without.getByRole('button', { name: 'Open in iTerm2' }).count(), 0)
})
