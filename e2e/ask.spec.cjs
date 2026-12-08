const assert = require('node:assert/strict')
const { EventEmitter, once } = require('node:events')
const { readFileSync } = require('node:fs')
const { createServer } = require('node:http')
const { join } = require('node:path')
const { test } = require('node:test')
const { chromium } = require('playwright')

const day = '2026-11-20'
const model = 'lab/fixture-model'
const question = 'Where did I discuss SQLite checkpoints?'
const answer = 'There were two discussions about <b>SQLite</b> checkpoints.'
const sources = [
  { kind: 'session', id: 'primary', label: 'SQLite maintenance' },
  { kind: 'session', id: 'closed', label: 'SQLite maintenance' },
  { kind: 'journal', id: day, label: 'November journal entry' },
  { kind: 'session', id: 'old', label: '<i>Older discussion</i>' },
]

async function world(t, { off = false, demo = false, viewport = { width: 1500, height: 900 } } = {}) {
  const at = new Date().toISOString(), ready = { installed: true, enabled: true }
  const session = { id: 'primary', agent: 'claude', kind: 'interactive', label: 'SQLite maintenance', cwd: '/work', status: 'idle', startedAt: at, activeAt: at, used: {}, timeline: [] }
  const closed = { ...session, id: 'closed', endedAt: at, summary: 'Earlier discussion of checkpoint intervals.' }
  const entry = { day, state: 'ready', at, headline: 'Checkpoint intervals documented.', tags: [], efforts: [] }
  const data = { sessions: [session], archive: [closed], items: [], efforts: [], journal: [entry], plugins: { claude: ready, opencode: ready }, summarizer: off ? { off: true } : { model }, settings: { model: {} } }
  const asked = new EventEmitter(), requests = []
  const json = (res, value) => res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(value))
  const server = createServer(async (req, res) => {
    if (req.url === '/api/events') {
      res.writeHead(200, { 'content-type': 'text/event-stream' }); res.write(': connected\n\n')
    } else if (req.url === '/api/sessions') {
      if (demo) res.writeHead(404).end()
      else json(res, data)
    } else if (req.url === '/api/ask' && req.method === 'POST') {
      let body = ''
      for await (const chunk of req) body += chunk
      const sent = JSON.parse(body)
      requests.push(sent)
      asked.emit('request', {
        sent,
        reply: (answer, sources = []) => json(res, { answer, sources, model }),
        fail: text => res.writeHead(502, { 'content-type': 'text/plain' }).end(text),
      })
    } else if (req.url.startsWith('/api/archive/')) {
      json(res, data.archive.find(s => req.url.endsWith('/' + s.id)))
    } else if (req.url === `/api/journal/${day}`) {
      json(res, entry)
    } else if (req.url === '/') {
      res.writeHead(200, { 'content-type': 'text/html' }).end(readFileSync(join(__dirname, '..', 'index.html')))
    } else res.writeHead(404).end()
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => { server.closeAllConnections(); server.close() })
  const browser = await chromium.launch({ headless: true })
  t.after(() => browser.close())
  const page = await browser.newPage({ viewport })
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  t.after(() => assert.deepEqual(errors, []))
  await page.goto(`http://127.0.0.1:${server.address().port}/`)
  if (!demo) await page.getByRole('button', { name: 'Ask Slorp', exact: true }).waitFor()
  const dialog = page.getByRole('dialog', { name: 'Ask Slorp' }), box = dialog.getByRole('textbox', { name: 'Your question' })
  const send = async text => {
    const request = once(asked, 'request')
    if (text != null) await box.fill(text)
    await box.press('Enter')
    return (await request)[0]
  }
  return { page, dialog, box, data, session, requests, send }
}

test('Ask keeps a pending question across close, opens citations, and sends their IDs with a follow-up', { timeout: 15000 }, async t => {
  const { page, dialog, box, data, session, requests, send } = await world(t)
  const origin = page.getByRole('button', { name: 'Sessions', exact: true })
  await origin.focus()
  await page.keyboard.press('Shift+Slash')
  assert.equal(await box.evaluate(el => el === document.activeElement), true)
  const first = await send(question)
  assert.deepEqual(first.sent, { question, history: [] })

  await page.keyboard.press('Escape')
  assert.equal(await dialog.count(), 0)
  assert.equal(await origin.evaluate(el => el === document.activeElement), true)
  const opener = page.getByRole('button', { name: 'Ask Slorp', exact: true })
  await opener.click()
  await dialog.getByText('Looking up an answer…').waitFor()
  assert.equal(await dialog.getByRole('button', { name: 'Ask', exact: true }).isDisabled(), true)
  await box.press('Enter')
  await page.keyboard.press('Escape')
  assert.equal(await opener.evaluate(el => el === document.activeElement), true)
  assert.equal(requests.length, 1)

  const response = page.waitForResponse(res => res.url().endsWith('/api/ask'))
  first.reply(answer, sources)
  await response
  await page.keyboard.press('Shift+Slash')
  await dialog.getByText(answer, { exact: true }).waitFor()
  assert.equal(await dialog.locator('.ask-answer b, .ask-sources i').count(), 0)
  assert.equal(await dialog.getByText(sources[3].label, { exact: true }).count(), 1)
  assert.equal(await dialog.getByRole('button', { name: sources[3].label }).count(), 0)

  await dialog.getByRole('button', { name: 'SQLite maintenance', exact: true }).nth(1).click()
  await page.getByText('Earlier discussion of checkpoint intervals.').waitFor()
  assert.match(page.url(), /#sessions$/)
  assert.equal(await page.locator('#main .row.sel').getAttribute('data-id'), 'closed')
  await page.keyboard.press('Shift+Slash')
  await dialog.getByRole('button', { name: 'November journal entry' }).click()
  assert.match(page.url(), /#journal$/)
  assert.equal(await page.locator('#main .row.sel').getAttribute('data-id'), day)

  data.sessions = []
  data.archive.push({ ...session, endedAt: new Date().toISOString() })
  await page.evaluate(() => refresh(true))
  await page.keyboard.press('Shift+Slash')
  const next = await send('Which of those is still open?')
  assert.deepEqual(next.sent, { question: 'Which of those is still open?', history: [{ question, answer, sources }] })
  next.reply('Both are now closed.', sources.slice(0, 2))
  await dialog.getByText('Both are now closed.').waitFor()

  await page.reload()
  await opener.click()
  assert.equal(await dialog.locator('.ask-turn').count(), 0)
  assert.equal(await box.inputValue(), '')
  assert.doesNotMatch(await page.evaluate(() => JSON.stringify(localStorage)), /SQLite checkpoints|Both are now closed/)
})

test('a failed question can be retried with the newest three successful turns', { timeout: 15000 }, async t => {
  const { page, dialog, box, send } = await world(t)
  await page.keyboard.press('Shift+Slash')
  const turns = []
  for (let i = 0; i < 4; i++) {
    const turn = { question: `Question ${i}?`, answer: `Answer ${i}.`, sources: [] }
    const request = await send(turn.question)
    assert.deepEqual(request.sent.history, turns.slice(-3))
    request.reply(turn.answer)
    turns.push(turn)
    await dialog.getByText(turn.answer, { exact: true }).waitFor()
  }

  const failed = await send('Try this one?')
  failed.fail('The model replied with an <em>unusable lookup</em>.')
  await dialog.getByRole('alert').getByText('The model replied with an <em>unusable lookup</em>.').waitFor()
  assert.equal(await dialog.locator('em').count(), 0)
  assert.equal(await dialog.locator('.ask-answer').count(), 4)
  await page.evaluate(() => refresh(true))
  await page.keyboard.press('Escape')
  await page.keyboard.press('Shift+Slash')
  assert.equal(await box.inputValue(), 'Try this one?')
  assert.equal(await dialog.getByRole('button', { name: 'Retry' }).isEnabled(), true)
  const retry = await send()
  assert.deepEqual(retry.sent, { question: 'Try this one?', history: turns.slice(-3) })
  retry.reply('This time it worked.')
  await dialog.getByText('This time it worked.').waitFor()
  assert.equal(await dialog.getByRole('alert').count(), 0)
})

test('Ask follows the typing guard and points to Local Model settings when the model is off', { timeout: 15000 }, async t => {
  const { page, dialog, box, requests } = await world(t, { off: true, viewport: { width: 390, height: 844 } })
  await page.keyboard.press('w')
  const search = page.getByRole('textbox', { name: 'Search the journal' })
  await search.press('Shift+Slash')
  assert.equal(await search.inputValue(), '?')
  assert.equal(await dialog.count(), 0)

  await page.getByRole('button', { name: 'Ask Slorp', exact: true }).click()
  assert.equal(await box.evaluate(el => el.readOnly && el === document.activeElement), true)
  await box.press('Enter')
  assert.equal(requests.length, 0)
  await dialog.getByText('No local model is running.').waitFor()
  const bounds = await dialog.boundingBox()
  assert.ok(bounds.x >= 0 && bounds.x + bounds.width <= 390)
  await dialog.getByRole('button', { name: 'Settings → Local Model' }).click()
  await page.getByRole('heading', { name: 'Local Model' }).waitFor()
  await page.getByRole('button', { name: 'Keyboard', exact: true }).click()
  assert.match(await page.locator('.facts.keys').innerText(), /\?\s+Ask Slorp about your sessions and journal/)
})

test('the demo has no Ask shortcut or control', { timeout: 15000 }, async t => {
  const { page, dialog, requests } = await world(t, { demo: true })
  await page.keyboard.press('Shift+Slash')
  assert.equal(await dialog.count(), 0)
  assert.equal(await page.getByRole('button', { name: 'Ask Slorp', exact: true }).count(), 0)
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await page.getByRole('button', { name: 'Keyboard', exact: true }).click()
  assert.doesNotMatch(await page.locator('.facts.keys').innerText(), /Ask Slorp/)
  assert.equal(requests.length, 0)
})
