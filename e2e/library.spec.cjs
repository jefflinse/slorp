const assert = require('node:assert/strict')
const { execFileSync, spawn } = require('node:child_process')
const { once } = require('node:events')
const { mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } = require('node:fs')
const { createServer } = require('node:net')
const { tmpdir } = require('node:os')
const { join } = require('node:path')
const { test } = require('node:test')
const { setTimeout: delay } = require('node:timers/promises')
const { chromium } = require('playwright')

// Exercise discovery, persistence and change notifications against the actual
// service, with an isolated home, no agent executables and no model.
async function service(t, home) {
  const bin = join(home, 'slorp')
  execFileSync('go', ['build', '-o', bin, '.'], { cwd: join(__dirname, '..') })
  const socket = createServer()
  socket.listen(0, '127.0.0.1')
  await once(socket, 'listening')
  const addr = '127.0.0.1:' + socket.address().port
  await new Promise(resolve => socket.close(resolve))
  const child = spawn(bin, ['-addr', addr, '-claude=', '-opencode=', '-codex=', '-llm=', '-go='], {
    env: { HOME: home, PATH: process.env.PATH }
  })
  let log = ''
  child.stderr.on('data', chunk => { log += chunk })
  const exited = once(child, 'exit')
  t.after(async () => {
    child.kill()
    await exited
    rmSync(home, { recursive: true, force: true })
  })
  const url = 'http://' + addr
  for (let i = 0; i < 100 && child.exitCode === null; i++) {
    try {
      if ((await fetch(url + '/api/sessions')).ok) return url
    } catch {}
    await delay(50)
  }
  assert.fail(log)
}

test('Library discovers files, tracks profile and workflow references, and recovers after a missing directory', async t => {
  const home = mkdtempSync(join(tmpdir(), 'slorp-library-'))
  const url = await service(t, home)
  const dir = join(home, 'team')
  mkdirSync(join(dir, 'agents'), { recursive: true })
  mkdirSync(join(dir, 'skills', 'test-evidence'), { recursive: true })
  const agent = join(dir, 'agents', 'reviewer.md')
  writeFileSync(agent, '---\ndescription: Review a change.\n---\nCheck the diff.')
  writeFileSync(join(dir, 'agents', 'Bad.md'), 'Invalid')
  writeFileSync(join(dir, 'skills', 'test-evidence', 'SKILL.md'), '---\nname: test-evidence\ndescription: Check the test results.\n---\nRun tests.')
  const browser = await chromium.launch()
  t.after(() => browser.close())
  const page = await browser.newPage()
  page.setDefaultTimeout(12000)
  const errors = []
  page.on('pageerror', e => errors.push(e.message))
  await page.goto(url)
  await page.waitForFunction(() => typeof live !== 'undefined' && live !== null)
  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  const nav = name => page.locator('#main .kbnav').getByRole('button', { name }).click()
  await nav(/^Library/)
  const directory = page.getByLabel('Library directory')
  assert.equal(await directory.inputValue(), '~/.slorp/library')
  await directory.fill(dir)
  await page.getByRole('button', { name: 'Save Directory' }).click()
  await page.getByText('Review a change.', { exact: true }).waitFor()
  await page.getByText('Check the test results.', { exact: true }).waitFor()
  await page.getByText('agents/Bad.md').waitFor()
  await nav(/^Session Profiles/)
  await page.getByLabel('Name', { exact: true }).fill('Team Review')
  await page.getByRole('button', { name: 'Add Profile' }).click()
  const saved = page.waitForResponse(r => r.url().includes('/api/profiles/') && r.request().method() === 'POST')
  await page.getByLabel('Profile agent', { exact: true }).selectOption('reviewer')
  assert.equal((await saved).status(), 204)
  const state = async () => (await page.request.get(url + '/api/sessions')).json()
  const [profile] = (await state()).knowledge.profiles
  assert.equal(profile.agentDefinition, 'reviewer')
  const handoff = await page.request.post(url + '/api/handoffs', { data: { name: 'Evidence', text: 'Use {{skills.test-evidence}}.' } })
  const wf = await page.request.post(url + '/api/workflows', { data: {
    name: 'Delivery', opening: (await handoff.json()).id, entry: 'a',
    nodes: [{ id: 'a', label: 'Check', profile: profile.id, instructions: 'Use {{ skills.test-evidence }}.' }, { id: 'done', end: 'success' }],
    edges: [{ id: 'end', from: 'a', to: 'done' }]
  } })
  const { id, problems } = await wf.json()
  assert.deepEqual(problems, [])
  await nav(/^Library/)
  await page.getByText('Profile · Team Review').waitFor()
  await page.getByText('Handoff · Evidence').waitFor()
  await page.getByText('Step · Delivery / Check').waitFor()
  writeFileSync(agent, '---\ndescription: Review the new revision.\n---\nCheck the diff.')
  await page.getByText('Review the new revision.').waitFor()
  renameSync(dir, dir + '-away')
  await page.getByText('Showing the last successful scan.').waitFor()
  assert.ok(await page.getByText('Review the new revision.').isVisible())
  assert.equal((await state()).problems[id][0].level, 'error')
  renameSync(dir + '-away', dir)
  await page.getByText('Library unconfirmed').waitFor({ state: 'hidden' })
  assert.deepEqual((await state()).problems[id], [])
  assert.deepEqual(errors, [])
})
