# Streaming a response as it is written — design

Status: built. D1 to D5 were accepted as written, and all five phases are done: the hub, server and page, then Codex, OpenCode and Claude Code, each checked end to end by its own smoke. Where what was built departs from what was first proposed, the section says what was built. The findings in §2 were probed on this machine on 2026-11-29 against `codex-cli 0.172.0`, Claude Code `2.1.332` and `opencode v2.4.1`, with Slorp at `86139ee`. The probes were throwaway scripts; Phase 0 turns them into gates.

Markers: **[probed]** was observed in a probe, **[read]** comes from an installed type definition or Slorp's own code, **[unverified]** is believed and not yet checked.

## 1. Summary

Today a session's page shows each thing its agent says once that thing is complete. This plan shows the text while it is being written, on the session's page, for Claude Code, OpenCode and Codex.

Every agent already exposes the text as it is generated (§2). What Slorp lacks is a way to carry it: every change today goes hub → bare `change` tick on `/api/events` → the page reads all of `/api/sessions` again and draws everything again. That path stays as it is and stays the authority. Beside it:

- a session gains **`Saying`**: the text its agent is saying, or has said, that `Said` does not hold yet, as keyed blocks;
- a block's text grows through a **cheap write** that does not go through `Apply` and `changed()`;
- the page hears of growth on the existing event stream as a named **`say`** event, and redraws only that block.

The snapshot always carries `saying` whole, so a page that loads late, misses an event or falls behind is put right by the next read it would have made anyway. The `say` events are only what happens between two reads.

```
Codex app server ── item/agentMessage/delta ──▶ internal/codex ─┐
Claude Code ── turn.step hook ── POST /api/bridge/say ──────────┼─▶ Hub.Say ─▶ /api/events "say" ─▶ one block of the page
OpenCode ── session.text.delta ── POST /api/bridge/say ─────────┘      │
                                                                       └─ Session.Saying, whole, in every /api/sessions
```

## 2. What was found

| Agent | Where the text is | Finding |
|---|---|---|
| Codex | `item/agentMessage/delta {threadId, turnId, itemId, delta}` | A client that only subscribed received all 40 pieces of a streamed answer about as far apart as the model sent them, and they concatenate to the completed item's `text` **[probed]**. `item/started` for the message arrives first with `text: ""` **[probed]** |
| Codex | the same, for a late subscriber | A client that subscribed half-way received only the pieces from then on: no replay, no `item/started`, and its `thread/resume` result held no agent message for the turn in progress **[probed]** |
| Codex | what Slorp does today | `initialize` opts out of nothing (`capabilities: {}`), so these notifications already reach `internal/codex` and fall through the `switch` in `threads.go` **[read]**. `optOutNotificationMethods` does suppress them for a client that asks **[probed]** |
| Claude Code | `turn.step`, a streaming hook of the plugin's hooks module | A hook written as `async function*` received 139 `text` chunks about 21 ms apart for one answer, each `{kind:'text', index, text}`, and they concatenate to the step's `answer` **[probed, in `claude -p` only]**. Posted on with `$.http.fetch` in 100 ms batches, each reached a local listener within 95 ms **[probed]** |
| Claude Code | the hook's contract | `return yield* next(e)` passes the stream through. A hook that fails mid-stream is left out and the rest comes from beneath it. Its 10 s budget counts only its own code, never a wait at a `yield` **[read: `.claude-plugin/types/claude-code/index.d.ts`]** |
| Claude Code | elsewhere | Nothing else carries partial text: the transcript gains an assistant entry only once a content block is complete, and `claude logs` prints terminal output **[read]** |
| OpenCode | `session.text.delta {sessionID, assistantMessageID, ordinal, delta}` | The server's `/api/event` stream carried 36 of them for 40 pieces sent (OpenCode gathers them for about 100 ms), live, concatenating to the `text` of `session.text.ended`. They have no `durable` member **[probed, on the HTTP stream]** |
| OpenCode | the plugin's `ctx.event.subscribe` | Carries the same events, live: with the model held half-way the plugin had heard exactly the first half **[probed, on 2.4.1]**. The plugin already acts on `session.tool.progress`, which is ephemeral in the same way **[read]** |
| Slorp | hub to page | `/api/events` sends `data: change` with no payload; the page then reads `/api/sessions` (55 KB on the running instance) and draws the whole page again, which since `73ac8a6` changes only the nodes that differ **[read]** |
| Slorp | Claude Code's `Said` | Comes only from the transcript tail, on a 5 s poll that nothing wakes mid-turn, so a message can be five seconds old before the page has it **[read]** |
| Slorp | Markdown | `md()` renders text cut off mid-block; an unclosed fence runs to the end **[read]** |

## 3. Scope

In: the text of an agent's own messages, for the latest exchange of an open session, on that session's page.

Not in this plan:

- thinking and reasoning text, tool input and command output, though all three agents stream them;
- subagents' text;
- Home, Attention and the session lists, which keep showing `lastReply`;
- a setting to turn it off, and following the tail by scrolling;
- anything kept: `Saying` is never written to the database, the archive or the journal, and the local model never reads it.

## 4. Design

### 4.1 `Saying`

```go
// Saying is something a session's agent is saying, or has said, in answer to
// LastPrompt that Said does not hold yet.
type Saying struct {
	Key  string `json:"key"`
	Rev  uint64 `json:"rev"`
	Text string `json:"text"`
	// writes is how many writes the block has taken, and after how many
	// things had been said when it began: SaidEarlier + len(Said) then.
	writes, after int
}
```

`Session.Saying []Saying` (`json:"saying,omitempty"`), oldest first. A key is its feeder's and means nothing to the hub. `Rev` is stamped from one counter for the whole hub on every write, so a later text of any block always has a higher `Rev` than an earlier one.

A block holds its text whole, up to `SayingLimit` (256 KiB); a session holds at most `SayingBlocks` (16), the oldest going first. What leaves the hub, in a snapshot or a `say` event, is `Tail(text, ReplyLimit)`, the cut a `Said` entry gets.

Two invariants carry the design:

1. **A block and the `Said` entry that replaces it change hands inside one hub lock.** A snapshot therefore never holds a text twice, nor drops it between the two.
2. **Any failure degrades to today.** A block that is refused, lost or never sent means that message shows when it is complete, as it does now.

### 4.2 Writing a block

```go
// Say writes to the block key of a session of agent. With n zero, text is
// the whole of the block, which begins or begins again; otherwise text is
// added to a block that has taken n writes. It refuses a session it does not
// hold, an n that is not the block's, and a block grown past SayingLimit.
func (h *Hub) Say(agent, id, key string, n int, text string) error
```

- `n == 0` creates the block at the end, or replaces its text. Creating one changes the snapshot's shape, so it calls `changed()`. A block that would begin as the whole of an entry of `Said` is not created, and the write is taken: a writer that sends a block whole again, after the hub let it go, may do so once the text is already said, and such a block would never be retired.
- `n == writes` appends. This is the common case and does not call `changed()`: it stamps `Rev` and signals those subscribed to saying.
- anything else is `ErrNotHeld`. The writer answers by sending the whole text again with `n` zero. This one rule mends every loss: a request that never arrived, a Slorp restart, a block the hub dropped, a session not yet in the roster.
- past `SayingLimit` is `ErrTooLong`: the hub drops the block, so that message shows when it is complete, and the writer stops sending it.

A count of writes, and not an offset, because the writers count in UTF-16 units and the hub in bytes.

### 4.3 When a block leaves

Each feeder removes its own blocks, in the same `Apply` that puts the text into `Said` where it can:

| Agent | Who feeds `Said` | How a block leaves |
|---|---|---|
| Codex | the adapter, from the item | `fill` keeps only blocks whose key is an agent message still unfinished and heard from its start on this connection (§4.6). `item/completed` puts the text in `Said` and drops the block in one `Apply` |
| OpenCode | the plugin's snapshot | The snapshot lists the keys still unsaid (`saying: [...]`); `bridgeSnapshot.apply` drops every block not listed, beside setting `Said` |
| Claude Code | the transcript tail, not the plugin | By the hub's own rule below, and on the bridge's `turn.start` and `turn.complete`, which clear `Saying` |

**The hub's own rule**, run for every session in `changed()` before the snapshot is taken:

> A block is said once an entry of `Said` is the block's text as `Tail` cuts it, at or after the place `Said` had reached when the block began, and after the entry that an earlier block was said by. A said block leaves, and every block before it leaves with it; the blocks left are from then on held to have begun no sooner than that entry, so the entry cannot say a later block of the same text too. A block that began at a place `Said` no longer reaches leaves too: the exchange began again.

`Say` runs it too, for its own session, after a write: the entry can land a moment before the block's last write does, and nothing else would look again until the next change.

It is what Claude Code needs, because there the stream and `Said` have different feeders and no id in common. It is harmless to the other two, whose blocks have left by their own feeder first, and it is their net if a feeder fails. The place a block began is what keeps a second "Let me check." from being taken for the first.

The hub does not clear `Saying` by status. The page shows blocks only while the session is in a turn (§4.5), and a turn that ends without its feeder saying so leaves blocks that the next `turn.start`, snapshot or `fill` removes.

`SetRoster` carries `Saying` over from the session it replaces, as it carries `Timeline`.

### 4.4 Hub to page

**Snapshot.** `saying` is on every session of `/api/sessions`, cut as above. The comparison in `changed()` that decides whether to tick leaves each block's `Text` and `Rev` out, so growth alone never causes a tick and a full redraw; a block beginning or leaving does.

**Events.** `/api/events` gains a named event beside the unnamed `change`:

```
event: say
data: {"id":"<session>","key":"<block>","rev":412,"text":"…the block's text so far, cut…"}
```

A page that does not know the name ignores it, since `onmessage` only receives unnamed events. The handler subscribes to saying as it does to changes, and at most every 100 ms asks the hub for the blocks whose `Rev` is past the last it sent. It keeps one number per connection, and a slow reader simply gets fewer, larger steps.

The event carries the text whole and not what was added. At 100 ms and at most 30,000 runes that is a few hundred kilobytes a second over loopback at the very worst, and it makes an event idempotent: there is no offset to agree on and no gap to detect.

### 4.5 The page

- `refresh()` takes `saying` from the snapshot, except that a block the page already holds at a higher `rev` keeps the page's text. A read that was in flight while newer `say` events arrived cannot roll the text back.
- A `say` event is applied only to a block the page's snapshot holds, and only when its `rev` is higher. One for a block the page has not read of yet is dropped: creating the block ticked, and the read that tick causes brings the block and its text.
- Applying one sets the block's text in the page's state and the `innerHTML` of that block alone, found by `data-saying="<session>:<key>"`. No `render()`.
- In `detailTabs`, while `inTurn(s)`, the blocks follow what `saidOf(s)` gives, each as `<div class="out" data-saying=…>` through `answered()`, so Rendered and Raw apply and a block looks exactly like the entry it becomes. The Working bar stays beneath. A block whose text is blank is drawn hidden, so the event that brings its first text has a block to put it in.
- Copy and Send To still act on `lastReply`, a complete message.

Selecting text inside a block that is growing is lost at each step. Selecting anywhere else is no longer lost with each thing said, because nothing else is redrawn for it.

### 4.6 Codex

`item/agentMessage/delta` is handled in the `switch` in `threads.go`:

- only for a root thread Slorp shows; a child thread's is dropped (subagents, §3);
- only for an agent message whose `item/started` arrived on the current connection and which is unfinished. The `entry` records the connection generation it was heard on and keeps what it has been told so far. A message joined half-way has no head (§2), so it is not streamed and shows when complete;
- the delta goes to `Hub.Say(Agent, thread, itemID, n, delta)`, with `n` the entry's count. On `ErrNotHeld` the adapter sends what it has kept, with `n` zero; if that is refused too, the next delta sends the whole again. On `ErrTooLong` it stops streaming that item.
- what an entry has been told begins with the text of its `item/started`, which is empty for a message that streams and whole for one sent whole **[probed]**. A message sent whole has no deltas, so it is never a block.

A delta does not count as something happening to the thread for the roster scan, and does not `touch` it: a turn's own traffic never has.

`transcript` gains the set of keys still unsaid: agent messages of the turn in progress, unfinished, heard from their start on this connection. `fill` filters `s.Saying` by it. A turn that completes, fails or is interrupted has none, and after a reconnect none carries over.

Slorp is usually subscribed before a turn's first message starts, because it subscribes on the `active` broadcast and the model's first token comes later; for a reply delivered from the page it is subscribed before `turn/start`. Over 12 turns typed into a terminal, a client that sent `thread/resume` on the `active` broadcast was answered 1.5 to 2.6 ms later, and the first message's `item/started` came 4.9 to 12.8 ms after the broadcast, with a model that answers at once: it was in time 12 times of 12 **[probed]**. The cost when it is not is today's behaviour for that one message.

### 4.7 The bridge route

`POST /api/bridge/say {agent, sessionId, key, n, text}` → `Hub.Say`.

| Answer | Meaning to the writer |
|---|---|
| 204 | taken |
| 409 | not held: send the whole text with `n` zero next time |
| 413 | too long: stop sending this block |
| 400 | no session, no key, a key over 200 bytes or a negative `n`: a fault in the writer |
| 404 or 405 | this Slorp is older than the plugin: stop for as long as the plugin is loaded |

Both plugins follow the same discipline: at most one request in flight for a session; no flush sooner than 100 ms after the last, with whatever has gathered since; and the last of a block sent unless its text has reached `Said` first, as OpenCode's usually has by the read that follows a part's end.

### 4.8 OpenCode

In `slorp.ts`, for a root session that is open:

- `session.text.started` begins a block keyed `<assistantMessageID>:<ordinal>`; `session.text.delta` adds to it; `session.text.ended` sets it to the event's `text`, which is authoritative, and marks it ended.
- Deltas are taken ahead of the event-id ring and never queue a hydrate: they are ephemeral, are not redelivered, and would push durable ids out of the ring.
- Flushes go through `inOrder`, at most one queued per session, so a snapshot and a write reach Slorp in the order they were made.
- A block is dropped in the step in which a transcript read gives that part's text and puts it into `said`. The snapshot posted after lists the keys that remain, so the entry arrives and the block leaves in one `Apply`. It is by what the read holds, and not by when the read began: a read can return a part's finished text before the plugin has taken its `ended`, and a read that is not a refresh can reuse a part cached while it was empty.
- The plugin remembers which parts of the current exchange the transcript has given, and a late event does not begin one of them again.
- A new prompt lets go of the blocks begun before it. A turn's end lets go of those it left unended, once its transcript has been read: OpenCode keeps what was written of an interrupted part as its text, so that half is said once.
- A write of more than `SayingLimit` is never sent, and a 400 stops its block as a 413 does. A block Slorp refused is left out of `saying`, so Slorp lets go of what it holds of it.
- A session Slorp does not show yet keeps its blocks and sends each whole after its first poll, so the first turn of a session new to Slorp can begin to be shown up to 2 s late.
- `snapshot()` carries `saying: [keys]`. A plugin that sends none has no blocks.

What the gate on OpenCode 2.4.1 showed **[probed]**:

- `started`, `delta` and `ended` reach the plugin's own subscription for a root session, in that order for each `(assistantMessageID, ordinal)`. A delta has an `id` of its own and no `durable`; `started` and `ended` are durable. The deltas of a part, joined, are its `ended.text`.
- OpenCode itself gathers deltas for about 100 ms, so 40 pieces 20 ms apart arrive as 8 deltas. With the plugin's own 100 ms the page is at worst about 200 ms behind the model.
- A transcript read of a part still being written holds `text: ""`, never part of it.
- With a model that sends two text parts in one message, ordinal 0 starts and ends before ordinal 1 starts. With chat-completions models, text after a tool call is a new assistant message at ordinal 0.
- A `Said` entry is each of a message's text parts trimmed and joined by a blank line. A block with space at either end, or one part of a two-part message, therefore never equals an entry, and the hub's own rule (§4.3) does not retire it: for OpenCode only the snapshot's `saying` keys do. `ordinal` counts a message's text parts alone, where the plugin's own part ids count every part, so the two do not agree: a block is matched to the text part of the same place among the message's text parts.

A message of two text parts is one `Said` entry, joined, as today. While its second part is being written the page shows the first as that entry and the second as a block; when the second ends the entry becomes both and the block leaves.

### 4.9 Claude Code

In `register.ts`:

```ts
on('turn.step', async function* ($, e, next) {
  if (e.agentId !== undefined) return yield* next(e)
  const step = `${e.turnId}:${e.index}:`
  const stream = next(e)
  try {
    for await (const chunk of stream) {
      if (chunk.kind === 'text') note($, step + chunk.index, chunk.text)   // never throws
      yield chunk
    }
  } finally {
    ended($, step)                                                        // never throws
  }
  return await stream.result
})
```

- A block is keyed `<turnId>:<step index>:<content block index>`. All three are on the hook's event and chunks, and a `turn.start`, every `turn.step` and the `turn.complete` of one turn carry the same `turnId` **[probed]**. Thinking and tool blocks take indexes too, so a response's text blocks are not numbered densely.
- `note` only adds to a buffer and may start a flush; it awaits nothing, and everything in it is caught. Each chunk is yielded as it was received, so the engine's handle on it is kept and what is shown and recorded is unchanged.
- The hook has no `.catch`. One that called `next(e)` again would make a second model request, and the contract already leaves a hook that fails mid-stream out, the rest coming from beneath it.
- A block's chunks, joined, are byte for byte the text of one transcript entry, which Claude Code writes when the block ends **[probed, 22 blocks of 22]**. The transcript puts that text in `Said` within a poll, and the hub's rule (§4.3) retires the block then. The plugin sends no end of a block; until the entry lands the block shows the complete text, which looks the same.
- The server's `turn.start` and `turn.complete` handlers clear `Saying`. `turn.complete` already puts the final answer into `Said`, in the same `Apply`. It fires for an interrupted turn too, 7 to 15 ms after the interrupt, with the text written so far as its answer **[probed]**.
- At `turn.start` and `turn.complete` the plugin lets go of every block it holds, and reports the event only once the write it has with Slorp has been answered. A write that reached Slorp after the event would begin a block again that nothing retires until the next turn.
- When Slorp does not hold the session, fails or is not running, the plugin sends nothing until a poll has reached Slorp, and then sends each block it holds whole: Slorp may hold some of a block or none. One whose text the transcript has put in `Said` by then is not begun again (§4.2).
- A write never ends on half of a character that arrived in two chunks.
- A prompt typed while a turn runs either joins the turn, with no `turn.start` and no user entry in the transcript, so `Said` goes on growing; or waits for the turn to end and begins a new one in the ordinary way **[probed]**. Neither needs anything of §4.3 beyond what the other cases do.

This is the one place the plan changes what the plugin *is*: it has only observed until now, and with this hook every model response of every session passes through it. §2 gives the contract that bounds the risk, and D1 asks for the decision.

Sessions without the plugin, or with one older than 0.1.7, are unchanged.

## 5. Changes by file

| File | Change |
|---|---|
| `internal/hub/said.go` | `Saying`, `SayingLimit`, `SayingBlocks`, and the pure function for §4.3's rule |
| `internal/hub/hub.go` | `Session.Saying`; `Say`; subscribing to saying and reading blocks past a `Rev`; the rule and the text-blind comparison in `changed()`; the cut in `snapshot()`; the carry-over in `SetRoster` |
| `internal/server/server.go` | `POST /api/bridge/say`; the `say` event and its pacing in `/api/events`; `turn.start` and `turn.complete` clear `Saying` |
| `internal/server/bridge.go` | `bridgeSnapshot.Saying` and its `apply` |
| `index.html` | §4.5: the `say` listener, the carry in `refresh()`, the blocks in `detailTabs` |
| `internal/codex/protocol.go`, `threads.go`, `turns.go` | the delta event, its case, what an `entry` keeps, the unsaid keys, the filter in `fill` |
| `integrations/opencode/slorp.ts`, `slorp.test.ts`, `package.json` | §4.8; version 0.8.0 |
| `integrations/opencode/text-smoke.py`, `stream-smoke.py`, and the integration's move to OpenCode 2.4.1 | the gate that answered U5, and a smoke of Slorp with real OpenCode sessions on loopback models |
| `integrations/claude-code/hooks/register.ts`, `tests/saying.test.ts`, its `.claude-plugin/plugin.json`, the root `.claude-plugin/marketplace.json` | §4.9; version 0.1.7 |
| `integrations/codex/fixture.py`, `protocol-gate.py`, `internal/codex/testdata/` | a model that streams, the gate's checks, the recorded delta frames |
| `integrations/claude-code/stream-gate.py`, `fixture.py`, `slorp-smoke.py` | the gate that answered U1 to U4 on the account Claude Code is signed in to, and a smoke of Slorp with real Claude Code sessions on a loopback model in a home of its own |
| `README.md`, the three integration READMEs, `e2e/README.md` | what a turn as it happens now shows |

## 6. Phases

Phase 1 owns every shared file. Phases 2 to 4 each stay inside one integration and can be built side by side once Phase 1 is in. Phase 0 can run beside Phase 1; its results gate only the phase each belongs to.

**Phase 0 — gates.**
- *Codex:* a `stream N` step in the fixture's `Model`, and gate checks for the three Codex findings of §2. Record the delta frames for the adapter's tests.
- *OpenCode:* that `session.text.delta` reaches the plugin's own subscription. The native gates asserted `opencode v2.3.2` and this machine has 2.4.1, so the integration and its gates were moved to 2.4.1 first.
- *Claude Code:* `turn.step` in an interactive session and in a `--bg` one; that a content block's chunks, joined, are the transcript entry's text as `Tail` cuts it; whether `turn.complete` fires for an interrupted turn; what a prompt that joins a running turn does to `turn.start` and to the transcript's `said`. This one makes a few small real requests on the account.

*Done when:* each **[unverified]** of §8 is answered, and any answer that contradicts §4 has changed §4.

**Phase 1 — hub, server, page.**
*Done when:* with no agent involved, `curl` to `/api/bridge/say` makes text grow on an open session's page without the page being redrawn; a write the hub does not hold answers 409 and the whole text mends it; a block whose text lands in `Said` is never shown twice and never missing; a page opened mid-block shows the text so far; growth alone sends no `change`.

**Phase 2 — Codex.**
*Done when:* a turn started in a terminal and one started from the page both stream on the page; a message joined half-way shows whole at its end and not before; a daemon restart mid-message leaves no block behind; an interrupted turn leaves none.

**Phase 3 — OpenCode.**
*Done when:* a turn streams on the page from a terminal session and from one Slorp started; a two-part message is never doubled; reloading the plugin mid-message recovers; against a Slorp without the route the plugin goes quiet after one refusal.

**Phase 4 — Claude Code.**
*Done when:* a turn streams in a terminal session and a `--bg` one; the terminal's own display and the transcript are byte-for-byte what they are without the hook; a subagent's steps pass through untouched; a hook made to throw mid-stream leaves the turn unharmed; a session without the plugin behaves as today.

**Phase 5 — words.** README and integration READMEs, plugin versions.

## 7. Testing

- **Hub** (`internal/hub`): `Say` for each of its four outcomes and both limits; the rule of §4.3 as a table (said in order, said out of order, a repeated text, a blank block, `Said` begun again, `SaidEarlier` rising as `Kept` drops entries); `changed()` silent for growth and not for a block beginning or leaving; a snapshot carrying the cut text; `SetRoster` carrying blocks over; nothing of `Saying` in what is stored.
- **Server**: the route's answers; `say` events named, paced, carrying only blocks past the last sent, and in `Rev` order; `turn.start` and `turn.complete` clearing; a snapshot's `saying` keys dropping the rest.
- **Codex** (fake app server): deltas before `item/started`, after `item/completed`, for a child thread, for an item read and never heard; a reconnect mid-message; an interrupted turn; the hub refusing once and twice.
- **OpenCode** (`slorp.test.ts`): the block's life across started, delta, ended and hydrate; a two-part message; 409, 413 and 404; one request in flight.
- **Claude Code** (`claude-code/testing`): chunks yielded unchanged and in order; a subagent's step untouched; `note` throwing; the flush discipline; each answer of the route.
- **Browser** (`e2e/history.spec.cjs`): a `say` event grows one block and leaves the rest of the page's nodes as they were; one for an unknown block or at a lower `rev` changes nothing; a read arriving with older text does not roll back; a block becoming an entry is seen once throughout; Raw shows a block raw; nothing is drawn once the session is idle.
- **Mutants, by hand**, after the commit they test: the rule without its place bound; without "every block before it"; `changed()` comparing text; the page taking an unknown key; the page taking a lower `rev`; Codex streaming an unheard item; OpenCode dropping a block before its hydrate; the Claude hook yielding an altered chunk.

## 8. Unverified

| | What | If it is not so |
|---|---|---|
| U1 | `turn.step` hooks run in interactive and `--bg` sessions as they do under `-p`. **Answered: they do, about 21 ms a chunk in both** | Claude Code streams only where they run; Phase 4 shrinks or stops |
| U2 | A content block's chunks, joined, equal its transcript entry's text. **Answered: byte for byte, 22 of 22** | §4.3's rule cannot retire Claude's blocks by text; the plugin must then report each block's end and the hub retire by count |
| U3 | `turn.complete` fires for an interrupted turn. **Answered: it does, with the partial text as its answer** | Blocks of an interrupted turn stay, unseen, until the next `turn.start`; harmless, and worth knowing |
| U4 | A prompt that joins a running turn resets the transcript's `said` in a way the rule's "began again" clause covers. **Answered: it resets nothing (§4.9)** | That clause is adjusted to what is seen |
| U5 | `session.text.delta` reaches the plugin's `ctx.event.subscribe`. **Answered: it does, with `started` and `ended`, live (§4.8)** | The plugin reads `/api/event` itself for open sessions, or OpenCode waits |
| U6 | A terminal-started Codex turn rarely loses its first message's stream. **Answered: so, 12 times of 12 (§4.6)** | Slorp could hold its subscription a little longer after a turn; not designed here |

## 9. Decisions for Jeff

Each has a default the plan is written to.

- **D1. The Claude Code plugin enters the response path.** Default: yes, as in §4.9, with the pass-through and catch shown there. The alternative is no streaming for Claude Code at all; nothing else carries its text.
- **D2. Text only.** Default: yes. Thinking, tool input and command output can come later through the same `Saying` with a kind on each block.
- **D3. A Codex message joined half-way is not streamed.** Default: yes. The alternative shows it from where Slorp joined, marked as cut.
- **D4. No setting and no following the tail.** Default: yes. The reply box sits under the conversation, so text growing above it moves it, as a message landing does today; if that grates in use, following or pinning is a page-only change.
- **D5. The session's page only.** Default: yes.

## Appendix: the probes

- *Codex:* the fixture's isolated home and private app server, with a loopback model answering in 40 pieces 0.1 s apart. One client started the turns; a second had only subscribed; a third subscribed half-way; a fourth had opted out of the method.
- *Claude Code:* a plugin of one `turn.step` hook that passed every chunk on and posted what it saw, with times, to a local listener; one `claude -p` request to Haiku with `--plugin-dir` and `--no-session-persistence`.
- *OpenCode:* the smoke's isolated environment and `opencode serve`, with a loopback chat-completions model answering in 40 pieces; a reader on `/api/event`; one session and one prompt through the native API.
