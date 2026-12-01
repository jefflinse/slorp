import type { On, TurnCompleteInput } from 'claude-code'
import { describe, expect, mock, test } from 'claude-code/testing'

type Event = { agent: string; sessionId: string; type: string; [field: string]: unknown }

/**
 * Slorp as the bridge sees it while turns begin and end: every event reported,
 * in the order it arrived, and the replies queued, each handed out by one poll
 * only. Core takes every prompt submitted unless drop says to drop it.
 */
function slorp(on: On, queued: { id: string; text: string }[] = [], drop: (text: string) => string | undefined = () => undefined) {
  const events: Event[] = []
  on('http.fetch', ($, e) => {
    const path = new URL(e.url).pathname
    const body = JSON.parse(String(e.init?.body ?? '{}'))
    const respond = (status: number, value?: object) => ({ value: { status, ok: status < 300, headers: {}, text: value ? JSON.stringify(value) : '' } })
    if (path === '/api/bridge/event') events.push(body)
    return path === '/api/bridge/poll' ? respond(200, { replies: queued.splice(0) }) : respond(204)
  })
  on('session.id', () => ({ value: 'ses_1' }))
  on('agent.list', () => ({ value: [] }))
  on('session.start', ($, e) => ({ cwd: e.cwd }))
  on('turn.start', ($, e) => ({ turnId: e.turnId }))
  on('turn.complete', ($, e) => ({ text: e.answer }))
  on('prompt.submit', ($, e) => {
    const why = drop(e.text)
    return why === undefined ? { text: e.text } : { drop: why }
  })
  return events
}

const ended = (turnId: string, answer: string, reason: 'answer' | 'aborted' | 'error'): TurnCompleteInput => ({ answer, durationMs: 1, isAborted: reason === 'aborted', turnId, reason })
const typed = (text: string, turnId?: string) => ({ text, wait: false, origin: { kind: 'composer' as const }, ...(turnId ? { turnId } : {}) })

describe('how a turn ended', () => {
  test('is told with the turn\'s id at its start, and with its id, its answer and why it ended at its end', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events = slorp(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    const turns: [string, () => Promise<unknown>][] = [
      ['answer', () => $.turn.complete(ended('t1', 'Done.', 'answer'))],
      ['aborted', () => $.turn.complete(ended('t2', 'Half', 'aborted'))],
      ['refusal', () => $.turn.complete({ answer: 'No.', durationMs: 1, isAborted: false, turnId: 't3', reason: 'refusal', refusal: { category: null, explanation: null } })],
      ['error', () => $.turn.complete(ended('t4', '', 'error'))],
    ]
    for (const [n, [, end]] of turns.entries()) {
      await $.turn.start({ text: `ask ${n}`, turnId: `t${n + 1}` })
      await end()
    }
    await clock.advance(100)
    expect(events).toEqual([
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.start', text: 'ask 0', turnId: 't1' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.complete', text: 'Done.', turnId: 't1', reason: 'answer' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.start', text: 'ask 1', turnId: 't2' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.complete', text: 'Half', turnId: 't2', reason: 'aborted' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.start', text: 'ask 2', turnId: 't3' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.complete', text: 'No.', turnId: 't3', reason: 'refusal' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.start', text: 'ask 3', turnId: 't4' },
      { agent: 'claude', sessionId: 'ses_1', type: 'turn.complete', text: '', turnId: 't4', reason: 'error' },
    ])
  })

  test('names the reply that began a turn, on that turn alone', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events = slorp(on, [{ id: 'r1', text: 'carry on' }, { id: 'r2', text: 'and then' }])
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    await clock.advance(2000)
    await $.turn.start({ text: 'typed first', turnId: 't1' })
    await $.turn.complete(ended('t1', 'a', 'answer'))
    await $.turn.start({ text: 'carry on', turnId: 't2' })
    await $.turn.complete(ended('t2', 'b', 'answer'))
    await $.turn.start({ text: 'carry on', turnId: 't3' })
    await $.turn.complete(ended('t3', 'c', 'answer'))
    await $.turn.start({ text: 'and then', turnId: 't4' })
    await clock.advance(100)
    const starts = events.filter(e => e.type === 'turn.start').map(e => [e.turnId, e.reply])
    expect(starts).toEqual([['t1', undefined], ['t2', 'r1'], ['t3', undefined], ['t4', 'r2']])
  })

  test('names no reply the session dropped', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events = slorp(on, [{ id: 'r1', text: 'carry on' }], () => 'a Stop stands')
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    await clock.advance(2000)
    await $.turn.start({ text: 'carry on', turnId: 't1' })
    await clock.advance(100)
    expect(events.filter(e => e.type === 'turn.start')).toEqual([{ agent: 'claude', sessionId: 'ses_1', type: 'turn.start', text: 'carry on', turnId: 't1' }])
  })

  test('is told of a prompt that entered a running turn, and of no other', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events = slorp(on, [], text => (text === 'refused' ? 'no' : undefined))
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    await $.prompt.submit(typed('begin'))
    await $.turn.start({ text: 'begin', turnId: 't1' })
    await $.prompt.submit(typed('also this', 't1'))
    await $.prompt.submit(typed('refused', 't1'))
    await $.turn.complete(ended('t1', 'Done.', 'answer'))
    await clock.advance(100)
    expect(events.map(e => [e.type, e.turnId])).toEqual([['turn.start', 't1'], ['turn.join', 't1'], ['turn.complete', 't1']])
    expect(events[1]).toEqual({ agent: 'claude', sessionId: 'ses_1', type: 'turn.join', turnId: 't1' })
  })

  test('is told of no join when what entered a running turn is the session\'s own work coming back', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events = slorp(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    await $.prompt.submit(typed('begin'))
    await $.turn.start({ text: 'begin', turnId: 't1' })
    for (const kind of ['task-notification', 'observer', 'observer-activity'] as const)
      await $.prompt.submit({ ...typed('<task-notification>done</task-notification>', 't1'), origin: { kind } })
    await $.turn.complete(ended('t1', 'Done.', 'answer'))
    await $.prompt.submit(typed('next'))
    await $.turn.start({ text: 'next', turnId: 't2' })
    for (const origin of [{ kind: 'peer' as const }, { kind: 'scheduled-trigger' as const }, { kind: 'unclassified' as const }, { kind: 'bridge' as const }])
      await $.prompt.submit({ ...typed('and this', 't2'), origin })
    await $.turn.complete(ended('t2', 'Done.', 'answer'))
    await clock.advance(100)
    expect(events.map(e => [e.type, e.turnId])).toEqual([['turn.start', 't1'], ['turn.complete', 't1'],
      ['turn.start', 't2'], ['turn.join', 't2'], ['turn.join', 't2'], ['turn.join', 't2'], ['turn.join', 't2'], ['turn.complete', 't2']])
  })

  test('is told in the order it came, though Slorp is slow to take the first', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events: string[] = []
    let take = () => {}
    on('http.fetch', async ($, e) => {
      const body = JSON.parse(String(e.init?.body ?? '{}'))
      if (body.type === 'turn.start') await new Promise<void>(resolve => (take = resolve))
      if (body.type) events.push(body.type)
      return { value: { status: 204, ok: true, headers: {}, text: '' } }
    })
    on('session.id', () => ({ value: 'ses_1' }))
    on('session.start', ($, e) => ({ cwd: e.cwd }))
    on('turn.start', ($, e) => ({ turnId: e.turnId }))
    on('turn.complete', ($, e) => ({ text: e.answer }))
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    await $.turn.start({ text: 'fail fast', turnId: 't1' })
    await $.turn.complete(ended('t1', '', 'error'))
    await clock.advance(100)
    expect(events).toEqual([])
    take()
    await clock.advance(100)
    expect(events).toEqual(['turn.start', 'turn.complete'])
  })

  test('leaves a subagent\'s turns out of it', async ($, on) => {
    const clock = mock.clock(on)
    mock.env(on, {})
    const events = slorp(on)
    await $.session.start({ cwd: '/w', surface: null, isInteractive: false })
    await $.turn.start({ text: 'a task', turnId: 't9', agentId: 'agent_1' })
    await $.turn.complete({ ...ended('t9', 'report', 'answer'), agentId: 'agent_1' })
    await clock.advance(100)
    expect(events).toEqual([])
  })
})
