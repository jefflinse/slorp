import type { EngineInterface, Register } from 'claude-code'

const AGENT = 'claude'
const POLL_MS = 2000
const SUMMARY_LIMIT = 400
/** Inputs longer than this are too much to judge in Slorp; the terminal asks. */
const INPUT_LIMIT = 8000
/** How long Slorp may answer a prompt before only the terminal can. */
const ANSWER_MAX_MS = 60 * 60_000
/** How much of a subagent's account of what it is doing is passed on. */
const DOING_LIMIT = 300
/** Refusals after which Slorp may yet take the same request. */
const REFUSED_FOR_NOW = new Set([408, 429])
/** Tools whose prompt only the terminal's own dialog can answer. */
const NEEDS_PERSON = new Set(['ExitPlanMode'])
/** How long what a response says is gathered before it is sent on. */
const SAY_MS = 100
/**
 * Where a prompt comes from when it is the session's own work coming back to
 * it and no message of anyone's: a background task's notification, or a note
 * between an agent and its observer.
 */
const OWN_WORK = new Set(['task-notification', 'observer', 'observer-activity'])
/** How many submitted replies are kept waiting for the turn each begins. */
const SUBMITTED_KEPT = 16
/** How much of why a reply was dropped is passed on. */
const REASON_LIMIT = 300

type Reply = { id: string; text: string }
type Acknowledgement = { state: 'delivered' | 'dropped'; reason?: string }

let base = ''
let cwd = ''
/** What the session's model can take, in tokens; zero until the engine says. */
let contextWindow = 0
/** The engine's estimate of the session's cost so far, in US dollars. */
let costUsd = 0
/** The account's usage windows as last read, and when; zero for a reading of unknown age. */
let rateLimits: object[] = []
let measuredAt = 0
let isPolling = false
/** How each reply submitted went, by id, with why one was dropped, until Slorp takes it. */
const acknowledgements = new Map<string, Acknowledgement>()
let isAcknowledging = false
/** The replies submitted whose turn has not been heard to begin, the oldest first. */
const submitted: Reply[] = []
/** The events reported so far, settled once the last of them has been sent. */
let reported: Promise<unknown> = Promise.resolve()

function send($: EngineInterface, path: string, body: object) {
  return $.http.fetch(base + path, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(body),
  })
}

async function post($: EngineInterface, path: string, body: object) {
  const res = await send($, path, body)
  return res.ok && res.text ? JSON.parse(res.text) : undefined
}

/**
 * Tells Slorp of an event once every event reported before it has been sent
 * and after has settled, so Slorp hears them in the order they came. Never
 * throws.
 */
function report($: EngineInterface, type: string, fields: object = {}, after: Promise<unknown> = Promise.resolve()) {
  reported = Promise.all([reported, after.catch(() => {})])
    .then(() => $.session.id())
    .then(sessionId => post($, '/api/bridge/event', { agent: AGENT, sessionId, type, ...fields }))
    .catch(() => {})
}

/**
 * The id of the submitted reply whose text a turn began with, which is then
 * no longer waited for; undefined when no reply began it.
 */
function began(text: string) {
  const at = submitted.findIndex(reply => reply.text === text)
  return at < 0 ? undefined : submitted.splice(at, 1)[0]?.id
}

/**
 * A block of text a response is writing: all of it heard so far, how much of
 * that Slorp has taken and in how many writes, and whether the response has
 * ended or Slorp will take no more of it.
 */
type Block = { text: string; taken: number; writes: number; isEnded: boolean; isRefused: boolean }

/** The blocks not yet all sent on, by key, in the order they began. */
const blocks = new Map<string, Block>()
/** Whether a send of them is waiting for its time, or under way. */
let isSaying = false
/** The send under way, settled when none is. */
let said: Promise<void> = Promise.resolve()
/** Set for good once Slorp answers that it has no such route. */
let isSayingOff = false
/** Set while Slorp does not hold the session, until a poll reaches it. */
let isUnheld = false

/**
 * Notes a piece of the text a response is writing, to be sent on within
 * SAY_MS. Never throws.
 */
function note($: EngineInterface, key: string, text: string) {
  try {
    if (isSayingOff) return
    const block = blocks.get(key) ?? { text: '', taken: 0, writes: 0, isEnded: false, isRefused: false }
    if (block.isRefused) return
    block.text += text
    blocks.set(key, block)
    wake($)
  } catch {
    // What is written is shown when it is complete.
  }
}

/** Marks the blocks of one response as ended, the last of each still to be sent. Never throws. */
function ended($: EngineInterface, step: string) {
  try {
    for (const [key, block] of blocks) {
      if (!key.startsWith(step)) continue
      block.isEnded = true
      if (block.isRefused || block.taken === block.text.length) blocks.delete(key)
    }
    wake($)
  } catch {
    // As above.
  }
}

/** Forgets every block, as a turn begins or ends. */
function forget() {
  blocks.clear()
}

/** Sees that what is waiting to be sent goes within SAY_MS, unless a send is already due or under way. */
function wake($: EngineInterface) {
  const isWaiting = [...blocks.values()].some(block => !block.isRefused && block.text.length > block.taken)
  if (isSaying || isSayingOff || isUnheld || !isWaiting) return
  $.clock.after(SAY_MS, () => {
    said = say($)
      .then(() => {
        isSaying = false
        wake($)
      })
      .catch(() => {})
  })
  isSaying = true
}

/**
 * Sends Slorp what each block has gained since it last took some, one request
 * at a time: all of a block Slorp holds none of, and otherwise what was added.
 * A block Slorp no longer holds is sent whole the next time, one grown too
 * long is sent no more, and when Slorp does not hold the session or does not
 * answer, nothing is sent until a poll has reached it.
 */
async function say($: EngineInterface) {
  try {
    const sessionId = await $.session.id()
    for (const [key, block] of [...blocks]) {
      if (blocks.get(key) !== block) continue
      // A pair of code units cut in two would reach Slorp as another character.
      const upTo = block.text.length - (!block.isEnded && /[\ud800-\udbff]$/.test(block.text) ? 1 : 0)
      if (upTo > block.taken && !block.isRefused) {
        const whole = block.writes === 0
        const res = await send($, '/api/bridge/say', { agent: AGENT, sessionId, key, n: block.writes, text: block.text.slice(whole ? 0 : block.taken, upTo) })
        if (blocks.get(key) !== block) continue
        if (res.status === 404 || res.status === 405) {
          isSayingOff = true
          forget()
          return
        }
        if (res.ok) {
          block.taken = upTo
          block.writes++
        } else if (res.status === 413) {
          block.isRefused = true
        } else if (res.status === 409 && !whole) {
          block.taken = 0
          block.writes = 0
        } else {
          throw new Error(`Slorp answered ${res.status}`)
        }
      }
      if (block.isEnded && (block.isRefused || block.taken === block.text.length)) blocks.delete(key)
    }
  } catch {
    unheld()
  }
}

/**
 * Slorp is not running or does not hold the session: it may hold some of any
 * block or none, so each is sent whole once a poll reaches Slorp.
 */
function unheld() {
  isUnheld = true
  for (const block of blocks.values()) {
    block.taken = 0
    block.writes = 0
  }
}

function measured(usage: { context: { window: number }; cost?: { usd: number }; rateLimits: object[] }, at: number) {
  contextWindow = usage.context.window
  costUsd = usage.cost?.usd ?? costUsd
  if (usage.rateLimits.length) [rateLimits, measuredAt] = [usage.rateLimits, at]
}

/**
 * Submits a reply as the user's own prompt, waiting for the turn it begins,
 * and has Slorp told how it went: dropped, with why, when the session would
 * not take it or Claude Code refused it.
 */
async function deliver($: EngineInterface, reply: Reply) {
  submitted.push(reply)
  if (submitted.length > SUBMITTED_KEPT) submitted.shift()
  let reason: string | undefined
  try {
    reason = (await $.prompt.submit({ text: reply.text, asUser: true })).drop
  } catch (err) {
    reason = (err instanceof Error ? err.message : String(err)) || 'Claude Code refused it'
  }
  if (reason === undefined) {
    acknowledgements.set(reply.id, { state: 'delivered' })
  } else {
    const at = submitted.indexOf(reply)
    if (at >= 0) submitted.splice(at, 1)
    acknowledgements.set(reply.id, { state: 'dropped', reason: reason.slice(0, REASON_LIMIT) })
  }
  await acknowledge($)
}

/**
 * Tells Slorp how each submitted reply went, oldest first, stopping at one
 * Slorp could not take; that one and those after it are told again on the
 * next poll. One Slorp refuses for good is not told again.
 */
async function acknowledge($: EngineInterface) {
  if (isAcknowledging) return
  isAcknowledging = true
  try {
    for (const [id, { state, reason }] of acknowledgements) {
      const res = await send($, '/api/bridge/ack', reason === undefined ? { id, state } : { id, state, reason })
      const refused = res.status >= 400 && res.status < 500 && !REFUSED_FOR_NOW.has(res.status)
      if (!res.ok && !refused) return
      acknowledgements.delete(id)
    }
  } catch {
    // Slorp is not running; the next poll tries again.
  } finally {
    isAcknowledging = false
  }
}

/**
 * The session's subagents as the engine has them now, each with how its loop
 * stands, what it says it is doing and its latest token readings. Undefined
 * where the engine cannot list them, which is not the same as having none.
 */
async function subagents($: EngineInterface) {
  try {
    return (await $.agent.list()).map(a => ({
      id: a.id,
      type: a.type,
      description: a.description,
      status: a.status,
      doing: a.label === a.description ? '' : a.label.slice(0, DOING_LIMIT),
      parentId: a.parentId,
      model: a.model,
      startTime: a.startTime,
      tokenSamples: a.tokenSamples,
      costUsd: a.cost?.usd,
    }))
  } catch {
    return undefined
  }
}

async function poll($: EngineInterface) {
  void acknowledge($)
  if (isPolling) return
  isPolling = true
  try {
    const sessionId = await $.session.id()
    const agents = await subagents($)
    const claimed = await post($, '/api/bridge/poll', { agent: AGENT, sessionId, cwd, contextWindow, costUsd, rateLimits, measuredAt, agents })
    if (claimed && isUnheld) {
      isUnheld = false
      wake($)
    }
    for (const reply of (claimed?.replies ?? []) as Reply[]) {
      void deliver($, reply).catch(() => {})
    }
  } catch {
    // Slorp is not running; the next tick tries again.
  } finally {
    isPolling = false
  }
}

/**
 * Offers a permission prompt to Slorp while the session's own dialog is also
 * asking, and resolves to the user's `allow` or `deny` from Slorp. Resolves to
 * `terminal` when the answer will not come from Slorp: the dialog was
 * answered or the turn interrupted, the prompt must stay in the terminal,
 * or Slorp is not running. agentId is the subagent that asks, when one does.
 */
async function askSlorp($: EngineInterface, tool: string, input: unknown, agentId: string | undefined, abandoned: AbortSignal, terminalOnly: RegExp | undefined) {
  const { command, questions } = (input ?? {}) as { command?: unknown; questions?: unknown }
  const full = typeof command === 'string' ? command : JSON.stringify(input ?? {}, null, 2)
  const asks = tool === 'AskUserQuestion' && Array.isArray(questions) ? questions.map(q => String(q?.question ?? '')).join(' ') : full
  const canAnswer = !NEEDS_PERSON.has(tool) && full.length <= INPUT_LIMIT && !terminalOnly?.test(tool) && !terminalOnly?.test(full)
  const asked = await post($, '/api/bridge/permission', {
    agent: AGENT,
    sessionId: await $.session.id(),
    tool,
    summary: asks.slice(0, SUMMARY_LIMIT),
    input: full.slice(0, INPUT_LIMIT),
    canAnswer,
    question: tool === 'AskUserQuestion',
    agentId,
  })
  if (!canAnswer || !asked?.answerable) return { state: 'terminal' }

  // Answering in the terminal abandons this hook; tell Slorp at once so it
  // stops offering a request that is already decided.
  const settled = () => void post($, '/api/bridge/permission/done', { id: asked.id }).catch(() => {})
  abandoned.addEventListener('abort', settled)
  for (const deadline = Date.now() + ANSWER_MAX_MS; !abandoned.aborted && Date.now() < deadline; ) {
    const answer = await post($, '/api/bridge/permission/wait', { id: asked.id })
    if (answer?.state !== 'waiting') return answer ?? { state: 'terminal' }
  }
  settled()
  return { state: 'terminal' }
}

/**
 * Bridges one Claude Code session to the Slorp service at the `url` option,
 * or at SLORP_URL when that is set. Every POLL_MS it
 * claims replies queued for this session and submits each as the user's own
 * prompt, telling Slorp how each went until Slorp takes it, and never
 * submitting one again; alongside, it reports turn events in the order they
 * came: each turn of the session's own loop by its id as it begins, with the
 * reply that began it, and as it ends, with why, and each message that enters
 * a turn already running, which the session's own background work is not. It also passes on the text of
 * each response of the session's own loop as it is written, passing every
 * piece of the response on as it came. A permission prompt, a
 * subagent's included, is offered
 * to Slorp as well as the terminal's own dialog, and whichever the user
 * answers first decides it; a question is answered there with the options
 * the user picked. Each poll also carries the size of the model's context
 * window, the engine's estimate of the session's cost, the account's usage
 * windows as this session last read them, and how its subagents stand.
 */
export const register: Register = (on, options) => {
  let terminalOnly: RegExp | undefined
  const pattern = String(options.terminalOnly ?? '')
  try {
    terminalOnly = pattern === '' ? undefined : new RegExp(pattern)
  } catch {
    // Keep every prompt in the terminal if the pattern is invalid.
    terminalOnly = /(?:)/
  }

  on('session.start', async ($, e, next) => {
    base = ((await $.env.get('SLORP_URL')) || String(options.url)).replace(/\/+$/, '')
    cwd = e.cwd
    void $.session
      .usage()
      .then(usage => measured(usage, 0))
      .catch(() => {})
    $.clock.every(POLL_MS, () => void poll($))
    return next(e)
  })

  on('session.measure', ($, e, next) => {
    measured(e, Date.now())
    return next(e)
  })

  on('turn.start', ($, e, next) => {
    if (e.agentId === undefined) {
      forget()
      const reply = began(e.text)
      report($, 'turn.start', reply === undefined ? { text: e.text, turnId: e.turnId } : { text: e.text, turnId: e.turnId, reply }, said)
    }
    return next(e)
  })

  on('turn.complete', ($, e, next) => {
    if (e.agentId === undefined) {
      forget()
      report($, 'turn.complete', { text: e.answer, turnId: e.turnId, reason: e.reason }, said)
    }
    return next(e)
  })

  on('prompt.submit', async ($, e, next) => {
    const sent = await next(e)
    if (e.turnId !== undefined && sent.drop === undefined && !OWN_WORK.has(e.origin?.kind)) report($, 'turn.join', { turnId: e.turnId })
    return sent
  })

  on('turn.step', async function* ($, e, next) {
    if (e.agentId !== undefined) return yield* next(e)
    const step = `${e.turnId}:${e.index}:`
    const stream = next(e)
    try {
      for await (const chunk of stream) {
        if (chunk.kind === 'text') note($, step + chunk.index, chunk.text)
        yield chunk
      }
    } finally {
      ended($, step)
    }
    return await stream.result
  })

  on('classic.PermissionRequest', async ($, e, next) => {
    const answer = await askSlorp($, e.tool_name, e.tool_input, e.agent_id, next.signal, terminalOnly).catch(() => ({ state: 'terminal' }))
    if (answer.state === 'allow' && e.tool_name === 'AskUserQuestion') {
      if (!answer.answers) return next(e)
      return { decision: { behavior: 'allow' as const, updatedInput: { ...(e.tool_input as object), answers: answer.answers } } }
    }
    if (answer.state === 'allow') return { decision: { behavior: 'allow' as const } }
    if (answer.state === 'deny') {
      const why = answer.message ? `The user denied this in Slorp and said: ${answer.message}` : 'The user denied this in Slorp.'
      return { decision: { behavior: 'deny' as const, message: why } }
    }
    return next(e)
  }).catch(($, e, next) => next(e))

  on('classic.PostToolUse', ($, e, next) => {
    report($, 'tool.done')
    return next(e)
  })

  on('classic.PostToolUseFailure', ($, e, next) => {
    report($, 'tool.done')
    return next(e)
  })

  on('classic.PermissionDenied', ($, e, next) => {
    report($, 'tool.done')
    return next(e)
  })
}
