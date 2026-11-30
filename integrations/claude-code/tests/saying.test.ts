import type { On, TurnStepChunk, TurnStepInput, TurnStepResult } from 'claude-code'
import { describe, expect, mock, test } from 'claude-code/testing'

type Said = { agent: string; sessionId: string; key: string; n: number; text: string }

/**
 * Slorp as the bridge sees it while a response is written: every request by
 * its path in order, each write to what the session is saying, and each
 * write answered as answer says, given the write and how many came before
 * it. An answer may be a promise, for a write Slorp is slow to take, and a
 * thrown one is a request that never arrived.
 */
function slorp(on: On, answer: (said: Said, n: number) => number | Promise<number> = () => 204) {
  const paths: string[] = []
  const says: Said[] = []
  on('http.fetch', async ($, e) => {
    const path = new URL(e.url).pathname
    const body = JSON.parse(String(e.init?.body ?? '{}'))
    const respond = (status: number, value?: object) => ({ value: { status, ok: status < 300, headers: {}, text: value ? JSON.stringify(value) : '' } })
    if (path === '/api/bridge/say') {
      says.push(body)
      const status = await answer(body, says.length - 1)
      paths.push(path)
      return respond(status)
    }
    paths.push(path === '/api/bridge/event' ? `${path} ${body.type}` : path)
    return path === '/api/bridge/poll' ? respond(200, { replies: [] }) : respond(204)
  })
  on('session.id', () => ({ value: 'ses_1' }))
  on('agent.list', () => ({ value: [] }))
  on('session.start', ($, e) => ({ cwd: e.cwd }))
  on('turn.start', ($, e) => ({ turnId: e.turnId }))
  on('turn.complete', ($, e) => ({ text: e.answer }))
  return { paths, says }
}

/** What Slorp has been told so far of each block, as it would hold it. */
function held(says: Said[]) {
  const blocks: Record<string, string> = {}
  for (const s of says) blocks[s.key] = s.n === 0 ? s.text : (blocks[s.key] ?? '') + s.text
  return blocks
}

const step = (index = 0, agentId?: string): TurnStepInput => ({ turnId: 't1', index, model: 'haiku', messageCount: 1, ...(agentId ? { agentId } : {}) })
const text = (index: number, text: string, ref: number): TurnStepChunk => ({ kind: 'text', index, text, ref })
const result = (index: number, answer: string): TurnStepResult => ({ turnId: 't1', index, answer, toolUses: [], stopReason: 'end_turn', usage: null })
const complete = { answer: 'Done.', durationMs: 1, isAborted: false, turnId: 't1', reason: 'answer' as const }

/**
 * A response the test writes a piece at a time: write gives the model's next
 * chunks and resolves once the hooks above have passed each on, and end
 * finishes the response and resolves to what the hooks returned.
 */
function response(on: On) {
  let wake = () => {}
  const waiting: (TurnStepChunk | TurnStepResult)[] = []
  on('turn.step', async function* () {
    for (;;) {
      while (!waiting.length) await new Promise<void>(resolve => (wake = resolve))
      const next = waiting.shift()!
      if ('kind' in next) yield next
      else return next
    }
  })
  return {
    passed: [] as TurnStepChunk[],
    async write(stream: AsyncGenerator<TurnStepChunk, TurnStepResult>, ...chunks: TurnStepChunk[]) {
      for (const chunk of chunks) {
        waiting.push(chunk)
        wake()
        this.passed.push((await stream.next()).value as TurnStepChunk)
      }
    },
    async end(stream: AsyncGenerator<TurnStepChunk, TurnStepResult>, value: TurnStepResult) {
      waiting.push(value)
      wake()
      return (await stream.next()).value
    },
  }
}

describe('a response as it is written', () => {
  test('passes every chunk on as it came and returns what the model returned, while its text goes to Slorp a little at a time', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const chunks: TurnStepChunk[] = [
      { kind: 'thinking', index: 0, text: 'hm', ref: 1 } as TurnStepChunk,
      text(1, 'Reading ', 2),
      text(1, 'the cache', 3),
      { kind: 'tool', index: 2, id: 'toolu_1', name: 'Read', ref: 4 } as TurnStepChunk,
      text(1, ' code.', 5),
      { kind: 'stop', stopReason: 'end_turn', usage: null, ref: 6 },
    ]

    const stream = $.turn.step(step())
    await model.write(stream, ...chunks.slice(0, 3))
    expect(says).toHaveLength(0)
    await clock.advance(100)
    expect(says).toEqual([{ agent: 'claude', sessionId: 'ses_1', key: 't1:0:1', n: 0, text: 'Reading the cache' }])
    await model.write(stream, ...chunks.slice(3))
    expect(await model.end(stream, result(0, 'Reading the cache code.'))).toEqual(result(0, 'Reading the cache code.'))
    await clock.advance(100)
    expect(says.slice(1)).toEqual([{ agent: 'claude', sessionId: 'ses_1', key: 't1:0:1', n: 1, text: ' code.' }])
    expect(model.passed).toEqual(chunks)

    // A block that has ended and been taken whole is not sent again.
    await clock.advance(1000)
    expect(says).toHaveLength(2)
  })

  test('keeps each block of a response, and each response of a turn, apart', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })

    const first = $.turn.step(step(0))
    await model.write(first, text(0, 'One.', 1), text(2, 'Two.', 2))
    await model.end(first, result(0, 'One.Two.'))
    const second = $.turn.step(step(1))
    await model.write(second, text(0, 'Three.', 3))
    await clock.advance(100)
    await model.end(second, result(1, 'Three.'))
    await clock.advance(100)
    expect(held(says)).toEqual({ 't1:0:0': 'One.', 't1:0:2': 'Two.', 't1:1:0': 'Three.' })
  })

  test('leaves a subagent\'s response alone', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step(0, 'agent_1'))
    await model.write(stream, text(0, 'A subagent\'s.', 1))
    expect(await model.end(stream, result(0, 'A subagent\'s.'))).toEqual(result(0, 'A subagent\'s.'))
    await clock.advance(1000)
    expect(says).toHaveLength(0)
    expect(model.passed).toEqual([text(0, 'A subagent\'s.', 1)])
  })

  test('is passed on whole when nothing of it can be sent', async ($, on) => {
    mock.env(on, {})
    on('clock.every', () => ({ value: undefined }))
    on('clock.after', () => {
      throw new Error('no timers')
    })
    const { says } = slorp(on)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'One ', 1), text(0, 'two.', 2))
    expect(await model.end(stream, result(0, 'One two.'))).toEqual(result(0, 'One two.'))
    expect(model.passed).toEqual([text(0, 'One ', 1), text(0, 'two.', 2)])
    expect(says).toHaveLength(0)
  })

  test('has one write with Slorp at a time, and the next carries all that gathered meanwhile', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    let take = () => {}
    const { says } = slorp(on, (said, n) => (n === 0 ? new Promise<number>(resolve => (take = () => resolve(204))) : 204))
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'One', 1))
    await clock.advance(100)
    await model.write(stream, text(0, ' two', 2))
    await clock.advance(100)
    await model.write(stream, text(0, ' three', 3))
    await clock.advance(300)
    expect(says).toHaveLength(1)
    take()
    await clock.advance(99)
    expect(says).toHaveLength(1)
    await clock.advance(1)
    expect(says.slice(1)).toEqual([{ agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 1, text: ' two three' }])
  })

  test('sends a block whole again when Slorp no longer holds it', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on, (said, n) => (n === 1 ? 409 : 204))
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'One', 1))
    await clock.advance(100)
    await model.write(stream, text(0, ' two', 2))
    await clock.advance(100)
    expect(says.at(-1)).toEqual({ agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 1, text: ' two' })
    await clock.advance(100)
    expect(says.at(-1)).toEqual({ agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 0, text: 'One two' })
    await model.write(stream, text(0, ' three', 3))
    await clock.advance(100)
    expect(says.at(-1)).toEqual({ agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 1, text: ' three' })
    expect(says).toHaveLength(4)
  })

  test('does not send half of a character that arrived in two pieces', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'Done \ud83c', 1))
    await clock.advance(100)
    await model.write(stream, text(0, '\udf89 and', 2))
    await clock.advance(100)
    await model.write(stream, text(0, ' out \ud83c', 3))
    await model.end(stream, result(0, 'Done \ud83c\udf89 and out \ud83c'))
    await clock.advance(100)
    expect(says.map(s => [s.n, s.text])).toEqual([[0, 'Done '], [1, '\ud83c\udf89 and'], [2, ' out \ud83c']])
  })

  test('sends no more of a block Slorp finds too long, and goes on with the next', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on, said => (said.key === 't1:0:0' ? 413 : 204))
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'Long', 1))
    await clock.advance(100)
    await model.write(stream, text(0, 'er', 2), text(1, 'Next.', 3))
    await clock.advance(300)
    await model.end(stream, result(0, 'LongerNext.'))
    await clock.advance(300)
    expect(says).toEqual([
      { agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 0, text: 'Long' },
      { agent: 'claude', sessionId: 'ses_1', key: 't1:0:1', n: 0, text: 'Next.' },
    ])
  })

  for (const status of [404, 405]) test(`sends nothing more to a Slorp without the route (${status})`, async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on, () => status)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const first = $.turn.step(step(0))
    await model.write(first, text(0, 'One', 1))
    await clock.advance(100)
    await model.write(first, text(0, ' two', 2))
    await model.end(first, result(0, 'One two'))
    const second = $.turn.step(step(1))
    await model.write(second, text(0, 'Three', 3))
    await clock.advance(5000)
    expect(says).toHaveLength(1)
    expect(model.passed).toHaveLength(3)
  })

  for (const [why, refuse] of [
    ['does not hold the session', () => 409],
    ['fails', () => 503],
    ['is not running', () => { throw new Error('connection refused') }],
  ] as [string, () => number][]) test(`waits for a poll to reach a Slorp that ${why}, then sends each block it holds whole`, async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    let isUp = false
    const { says, paths } = slorp(on, () => (isUp ? 204 : refuse()))
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const first = $.turn.step(step(0))
    await model.write(first, text(0, 'Ended ', 1))
    await clock.advance(100)
    expect(says).toHaveLength(1)
    await model.write(first, text(0, 'meanwhile.', 2))
    await model.end(first, result(0, 'Ended meanwhile.'))
    const second = $.turn.step(step(1))
    await model.write(second, text(0, 'Still ', 3))
    await clock.advance(1000)
    expect(says).toHaveLength(1)

    isUp = true
    await model.write(second, text(0, 'being written', 4))
    await clock.advance(1000)
    expect(paths).toContain('/api/bridge/poll')
    expect(says.slice(1)).toEqual([
      { agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 0, text: 'Ended meanwhile.' },
      { agent: 'claude', sessionId: 'ses_1', key: 't1:1:0', n: 0, text: 'Still being written' },
    ])
  })

  for (const event of ['turn.complete', 'turn.start'] as const) test(`lets go of what was not sent at ${event}, which Slorp hears of after the write under way`, async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    let take = () => {}
    const { says, paths } = slorp(on, () => new Promise<number>(resolve => (take = () => resolve(204))))
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'One', 1))
    await clock.advance(100)
    await model.write(stream, text(0, ' two', 2))
    await model.end(stream, result(0, 'One two'))
    expect(says).toHaveLength(1)

    if (event === 'turn.complete') await $.turn.complete(complete)
    else await $.turn.start({ text: 'next', turnId: 't2' })
    await clock.settle()
    expect(paths).toEqual([])
    take()
    await clock.advance(1000)
    expect(paths).toEqual(['/api/bridge/say', `/api/bridge/event ${event}`])
    expect(says).toHaveLength(1)
  })

  test('leaves a subagent\'s turn out of it', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const { says } = slorp(on)
    const model = response(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const stream = $.turn.step(step())
    await model.write(stream, text(0, 'One', 1))
    await $.turn.complete({ ...complete, agentId: 'agent_1' })
    await $.turn.start({ text: 'a task', turnId: 't9', agentId: 'agent_1' })
    await clock.advance(100)
    expect(says).toEqual([{ agent: 'claude', sessionId: 'ses_1', key: 't1:0:0', n: 0, text: 'One' }])
  })
})
