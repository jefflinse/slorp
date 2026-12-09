# Workflows — implementation plan

Status: planned, nothing built. The scope was settled with Jeff on 2026-11-30, and §10 records what he decided. The findings in §2 were read from Slorp at `00fc343`; none was probed with a running agent, and Phase 0 turns the ones that matter into gates. A review the same day changed how a turn's end is known, what Stop and a restart do with a reply still queued, what the check refuses, and what a run copies; §10 records those too.

Markers: **[read]** comes from Slorp's own code, **[unverified]** is believed and not yet checked.

## 1. Summary

Send To carries one session's response to another by hand. A workflow does the same along a saved graph, without a person pressing Send at each step, and across harnesses: a Claude Code session handing to an OpenCode session handing to a Codex session.

A node is a live session that keeps its context, and what travels along an edge is a message. Re-entering a node continues its conversation. This is not Rhizome's model, where nodes are functions passing one state value.

Five things are added:

- a **turn's end**, told to Slorp by each harness: which prompt began the turn, what it ended with, and whether it was answered, interrupted, refused or failed;
- a **phrase**: a named line of text that a handoff asks a session to end with, and that an edge looks for;
- a **workflow**: nodes that point at session profiles, joined by edges that point at saved handoffs, each edge with a rule for when it goes and a limit on how often it goes on its own;
- a **run**: one execution of a workflow in one directory, followed by an engine that watches the hub, starts each node's session on first entry, and sends each handoff as Send To would;
- a **canvas** on the page, where a workflow is drawn and edited and a run is watched.

```
                 ┌──────────────────────── internal/workflow ───────────────────────┐
hub tick ───────▶│ read each node's session ─▶ step(run, seen) ─▶ what to do next   │
page: start,     │                                 │                                 │
 send, stop ────▶│                                 ├─ start a session (launcher)     │
                 │   run saved before each act ◀───┼─ queue a reply   (Hub.Enqueue)  │
                 │                                 └─ hold for the user (Attention)  │
                 └───────────────────────────────────────────────────────────────────┘
```

The engine decides nothing from what a response means. It matches the last line of a response against phrases the user wrote, counts, and asks.

## 2. What was found

| Where | Finding |
|---|---|
| Send To | A handoff is a name and a text (`kb.Handoff`). The page fills in `{{response}}`, `{{prompt}}`, `{{session}}`, `{{directory}}` and `{{branch}}` with `/\{\{\s*(\w+)\s*\}\}/` and leaves anything else in braces as written (`HANDOFF_VARS`, `handoffText`). The server never renders one **[read]** |
| Send To | Sending is `POST /api/sessions/{id}/reply`, which is `Hub.Enqueue`; to a new session it opens the New Session dialog with the message as its prompt **[read]** |
| Replies | A reply goes `queued` → `claimed` → `delivered` or `dropped`. Claude Code's and OpenCode's plugins claim on their poll and submit it as the user's own message; Codex's adapter sends `turn/start` with the reply's id as `clientUserMessageId` **[read]** |
| Replies | A reply owned by a run Slorp started is dropped when Slorp starts again (`hub.Open`). One queued for any other session, which every Claude Code session is, is kept and delivered after the restart. The hub has no way to cancel one queued reply **[read]** |
| Turns | A session's `Status` is `working`, `waiting`, `idle`, `done` or `failed`. With the plugin, `turn.start` sets `working` and `LastPrompt`, and `turn.complete` sets `idle` and `LastReply`. Codex's adapter derives the same from the thread. Claude Code without the plugin is read from the roster and the transcript tail on a 5 s poll **[read]** |
| Turns | `LastPrompt` is the head of what was said, at most 8,000 runes. `LastReply` is the tail of the last message, at most `ReplyLimit` (30,000 runes). The whole of a long one is read from the session's own record through `History.Reply`, which `GET /api/sessions/{id}/response` serves **[read]** |
| Turns | Nothing ties a turn to the reply that began it except, for Codex, the client message id inside the adapter **[read]** |
| Turns | A `turn.complete` with no text sets the session `idle` and leaves `LastReply` as the turn before left it (`server.go`, the bridge's event route), so `idle` with a `LastReply` does not mean this turn was answered **[read]** |
| Turns | Claude Code's `turn.complete` carries `answer`, `turnId`, `isAborted` and `reason`, one of `answer`, `aborted`, `refusal` and `error`; `turn.start` carries the same `turnId`. The plugin reports only the text of each **[read: the installed type definition, and `register.ts`]** |
| Turns | OpenCode's plugin hears `session.execution.succeeded`, `.failed` and `.interrupted` apart, and reports the last two as a status of `failed` or `idle` **[read]** |
| Turns | Codex's adapter keeps each turn's status as the app server gives it, and can tell whether a turn's user message carries a client id of Slorp's (`tx.hasClient`) **[read]** |
| Ticks | The hub ticks only when its snapshot differs from the last, so nothing wakes a subscriber when time alone has passed **[read]** |
| Starting | `POST /api/sessions` validates a launch and calls the agent's `Launcher.Start`. The page turns a profile into that request; the server has no function that starts a session from a profile **[read]** |
| Starting | Claude Code's first prompt travels as a command-line argument and is refused over 200,000 bytes (`startLimit`). `Start` returns no id when the roster has not listed the session within 3 s, and does not report the job it read from `backgrounded · <job>` **[read]** |
| Starting | Claude Code and Codex need a prompt to start; OpenCode can start empty. Codex needs its app server, and starting that needs consent (`WithRuntimeStart`). Slorp sets no permission mode on a session it starts **[read]** |
| Identity | A Claude Code conversation can go on under a new session id, which the hub records with `Link` and follows through `origins` **[read]** |
| Attention | `items()` raises a session for a question, a permission prompt, a failure, or finished work the local model judged worth a look. A role's `Attention` can keep a session quiet altogether or unless it is stopped **[read]** |
| Knowledge | Profiles and handoffs live in `kb.Knowledge`, saved whole by `Store.update`, and reach the page in every `/api/sessions` as `knowledge`. A profile or handoff can be removed whatever uses it **[read]** |
| State | The page reads all of `/api/sessions` on each `change` tick; the server composes it from `hub.State` and a few fields of its own. `Hub.Touch` forces a tick **[read]** |
| Page | One file, no dependencies, four small `<svg>`s. `render()` draws every region from strings and `redraw()` changes only the nodes that differ, matching children by `id`, `data-keep`, `data-scroll` or `data-id`. Dragging today is the browser's own drag and drop **[read]** |
| Page | With no service the page is the demo at slorp.dev, where Settings says of profiles and handoffs that they are kept by the service **[read]** |
| Tests | Go tests beside each package; browser tests in `e2e/` against small fixture services, one file per feature; smokes in `integrations/*/` that drive real sessions on loopback models **[read]** |

## 3. Scope

In: each harness telling Slorp how a turn ended; phrases; workflows of nodes and edges; runs with fresh sessions in one picked directory; fan-out, gathering, limits and held handoffs; the canvas as editor and as run view; phrases in Send To.

Not in this plan, each with its reasons in §11:

- a local-model judge of whether a handoff goes;
- binding a node to a session already open, or starting a workflow from a session's response;
- a permission setting for unattended nodes;
- resuming a run after Slorp restarts;
- a cap on concurrent work;
- skipping a branch a gathering node waits for;
- isolation between branches that write in parallel;
- a worktree per run;
- auto-layout and zoom.

## 4. Design

### 4.1 Phrases

```go
// Phrase is a line of text a handoff asks a session to end its response
// with, by a name handoffs write it under.
type Phrase struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
}
```

- `Name` is lower-case letters, digits and underscores, starting with a letter, and no other phrase has it. `Text` is one line of at most 200 runes, and no other phrase has it, whatever the case.
- A handoff's text writes one as `{{phrases.name}}`. The variable pattern gains the dotted form; a name it does not know is left as written, as today.
- A phrase's text may always be changed. Its name may be changed, and it may be removed, only while no handoff's text and no workflow's edge uses it.
- Phrases are listed and edited under **Settings → Handoffs**, above the handoffs.

**Matching.** A response ends with a phrase when its last line that is not blank, with spaces and any of `` * _ ` `` trimmed from both ends, equals the phrase's text, whatever the case. `LastReply` keeps the tail of a response, so the last line is there even when the response is cut.

### 4.2 Workflows

```go
// Workflow is a graph of sessions to start and the handoffs between them.
type Workflow struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
	// Entry is the node a run's input goes to, and Opening the handoff it is
	// wrapped in, empty for the input as written.
	Entry   string `json:"entry"`
	Opening string `json:"opening"`
	// Ceiling is how many handoffs a run may send before it asks, zero for
	// DefaultCeiling.
	Ceiling int `json:"ceiling"`
}

// Node is a session a run starts, from a profile.
type Node struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Profile string `json:"profile"`
	// Gather has the node wait for all that is on its way to it and take it
	// as one message.
	Gather bool `json:"gather"`
	// X and Y are where its card sits on the canvas.
	X int `json:"x"`
	Y int `json:"y"`
}

// Edge is a handoff from one node to another, and when it goes.
type Edge struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Handoff string `json:"handoff"`
	// When is the phrase the response must end with, empty for always.
	When string `json:"when"`
	// Limit is how many times it goes on its own, and Then what becomes of
	// it after: ThenAsk or ThenStop.
	Limit int    `json:"limit"`
	Then  string `json:"then"`
}
```

- A new edge has `Limit: 1, Then: ThenAsk`. There is no unlimited edge, so every cycle is bounded by construction and nothing has to check for it.
- A node takes the engine, model and reasoning of its profile. The profile's directory and effort are ignored: the run supplies both. Its role is given to the session.
- A workflow is saved while it is still incomplete. Saving checks only its shape: ids unique within it, edges between nodes it has, at most 24 nodes and 64 edges, a limit from 0 to 20, a ceiling from 0 to 500. Whether it can run is the check's to say (§4.3).
- A node's profile, an edge's handoff and phrase, and the opening handoff are each named by id. A node's and an edge's own id is the page's to choose; the service chooses only the workflow's.
- A profile, a handoff or a phrase that a workflow uses cannot be removed. The refusal names the workflow.

**Variables in a workflow's handoff.** The source is the node whose turn just ended: `{{response}}` is all of what it said, `{{prompt}}` what it was told, `{{session}}`, `{{directory}}` and `{{branch}}` its session's. `{{input}}` is what the run was started with. The opening handoff has `{{input}}`, `{{prompt}}` as another name for it, `{{directory}}` and the phrases.

### 4.3 The check

`Check(w, knowledge) []Problem` is a pure function. A problem is an error, which keeps a run from starting, or a warning. Each carries its level, its text, and the id of the node or the edge it is about, where it is about one. Errors come first, then warnings, each in the order of the workflow's nodes or edges.

| | Problem |
|---|---|
| error | no entry node, or one the workflow does not have |
| error | a node that cannot be reached from the entry |
| error | a node whose profile is gone, or an edge whose handoff or phrase is gone |
| error | two gathering nodes each of which the graph leads to from the other: each would wait on the other for ever (§4.7) |
| warning | an edge that waits on a phrase no handoff into its source asks for, the opening handoff included: it can never go |
| warning | a gathering node with fewer than two edges into it |
| warning | a handoff into a node asks for phrases and an edge out of that node goes always: it goes whatever the answer |

Starting a run adds what only the moment can say: the directory is there; each node's agent can be started; Claude Code and OpenCode have their plugin at a version that tells how a turn ended (§4.6), which every node on them needs; Codex's app server is running or the request consents to starting it; a node on the local model has one in use.

### 4.4 Runs

```go
// Run is one execution of a workflow.
type Run struct {
	ID string `json:"id"`
	// Graph is the workflow as it stood when the run began, and Handoffs,
	// Phrases and Profiles what it uses of each, as they stood then.
	Graph    kb.Workflow  `json:"graph"`
	Handoffs []kb.Handoff `json:"handoffs"`
	Phrases  []kb.Phrase  `json:"phrases"`
	Profiles []kb.Profile `json:"profiles"`
	Dir    string      `json:"dir"`
	Effort string      `json:"effort"`
	Input  string      `json:"input"`
	// State is Running, Paused, Finished or Stopped.
	State string              `json:"state"`
	Nodes map[string]*NodeRun `json:"nodes"`
	// Sent counts, by edge, the times it has gone on its own.
	Sent map[string]int `json:"sent"`
	Held []Held         `json:"held"`
	// Delivered counts every handoff the run has sent, and Ceiling is how
	// many it may send before it asks.
	Delivered          int `json:"delivered"`
	Ceiling            int `json:"ceiling"`
	StartedAt, EndedAt time.Time
}
```

- A run keeps the graph it began with and a copy of every handoff, phrase and profile the graph uses. Nothing changed or removed afterwards reaches a run under way, and nothing a run needs can be taken from under it. A message that is held can still be changed before it is sent.
- Runs are kept in the database under the kind `run`, saved whole before each thing the engine does. The last 50 that ended are kept.
- A run is **finished** when no node is in a turn, nothing waits to be delivered and nothing is held.

**The engine** is one goroutine in a new package, `internal/workflow`. It wakes on a hub tick or on a request from the page, reads the sessions of each running run's nodes, and calls

```go
// step returns the run as it stands after what was seen, and what to do.
func step(r Run, seen map[string]Seen, k Knowledge, now time.Time) (Run, []Act)
```

`step` is pure: it reads no clock, hub or database. An `Act` is one of: start a session, queue a reply, read a whole response. The engine saves the run, performs the acts, and feeds their results back as the next thing seen. All of the rules below are `step`'s, which is what makes them testable as tables.

As built in Phase 4:

- The pure core is `Begin`, `Step`, and one function for each result or request that comes back: `Started`, `StartFailed`, `Queued`, `QueueFailed`, `Read`, `ReadFailed`, `Cancelled`, `Send`, `Drop`, `Choose`, `UseLatest`, `Stop` and `Pause`. `Step` takes no knowledge base, since a run carries its own copies.
- `internal/workflow` does not import `internal/server`. The engine declares what it needs of the hub, of starting, reading and stopping a session, and of the check, and `main.go` hands it the hub and `server.RunSessions`. One `Starter` serves the routes and the engine.
- Starting, reading and stopping a session each run on a goroutine of their own and give their result back to the engine's one, so a slow start holds nothing else up.
- The engine tells the hub of its runs with `Hub.SetRuns`: the sessions of runs under way, and the items they raise. It always ticks, which `Touch` does not when the hub's own snapshot is unchanged.
- A session is closed when its id is known and it is no longer among the hub's open sessions. One that reads `done` is not closed: a real Claude Code session in the background reads so between its turns and still takes a reply, which the loopback gate, where it read `working`, did not show.
- A handoff counts against its edge's limit and the run's ceiling when the edge goes. Only a `failed` hold keeps later messages from its node.
- Whether to start Codex's app server is kept in memory with the run and not saved, since a paused run never goes on.

### 4.5 A node's turn

A node in a run is in one of these states:

| State | Meaning | Leaves when |
|---|---|---|
| `fresh` | no session yet | a message arrives: the engine starts a session with it as the first prompt |
| `starting` | a launch was asked for | the session is listed, by id or by job |
| `sending` | a reply is queued for its session | the reply is delivered, or dropped |
| `working` | the message has reached its session | a turn of the run's own ends (§4.6) |
| `resting` | its last turn ended and was dealt with | a message arrives: the engine queues a reply |

- A node is delivered to one message at a time. What arrives while it is not `fresh` or `resting` waits in the run, in order.
- Every message a run sends is trimmed of space at both ends, as `POST /api/sessions` trims a first prompt today, and has an id: a reply's own, and one the engine makes for the first message of a session.
- A turn is **the run's own** when the record of its end names that id among its `Replies` (§4.6). Nothing is matched by its text: the gates found the prompt a harness gives back trimmed here and cut there, and an id on all three (§8).
- A turn the session takes that is not the run's own is none of the run's business. It moves no node and sends nothing on. This is the rule for what the user types into a run's session themselves.
- A node is **stuck** when its own turn ended in any way but answered, ended with no answer, or was **joined**: another message entered the turn after it began, so its answer may be to that. It is also stuck when its session has failed or closed, or waits on a permission prompt or a question. It stays in its state, the run shows why, and the session shows under Attention as any session does.
- **Use Latest Response** is the user's way past a stuck node, and the way back into a run after directing a session by hand. It is offered on a node that is stuck, and on one that is `working` when a turn of its session's that is not the run's own has ended since its message was delivered. It takes what the session last said as the response of the node's turn. It is told from the records and not from the session's status, which for a Claude Code session in the background reads `working` between turns.
- A message beginning with `/` is not sent to a Claude Code node: Claude Code runs a first prompt like that as a command and refuses it as a reply. It is held as `failed` with that as its reason, and the user changes it or drops it.

### 4.6 When a turn ends

A turn's end is told, never inferred from a session's status. Each harness reports it as one record, and the hub keeps a session's last eight:

```go
// Ended is how one of a session's turns ended, as its agent told it.
type Ended struct {
	// Turn is its agent's id for the turn.
	Turn string `json:"turn"`
	// Replies are the messages of Slorp's the turn took, by id: a reply's
	// own, or the one Slorp gave the first message it started the session
	// with. It is empty for a turn Slorp sent nothing into.
	Replies []string `json:"replies,omitempty"`
	// Joined is whether a second message entered the turn after it began,
	// from Slorp or from anyone.
	Joined bool `json:"joined,omitempty"`
	// Prompt is the head of what began it and Answer the tail of the
	// message it ended with, cut as LastPrompt and LastReply are.
	Prompt string `json:"prompt"`
	Answer string `json:"answer"`
	// Outcome is EndAnswered, EndInterrupted, EndRefused or EndFailed.
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
}
```

This is nothing the model writes, and a session looks no different in its terminal. It is what each harness already knows of a turn and does not pass on today. The gates of Phase 0 (§8) settled where each field comes from:

| Agent | Who writes the record | From what |
|---|---|---|
| Claude Code | the bridge's event route, on `turn.complete` | The plugin adds `turnId` to its `turn.start` report and `turnId` and `reason` to its `turn.complete` report. With a `turn.start` whose text is a reply it has just submitted, it sends that reply's id, and it reports a `prompt.submit` that carries a running turn's id, which is a message joining. The route keeps the prompt of the turn that started, cut to 8,000 runes by itself, and writes the record when a completion carries the same id. The first turn of a session Slorp started, with the text Slorp started it with, takes the first message's id. `answer`, `aborted`, `refusal` and `error` become the four outcomes. `answer` is the turn's final message alone, and empty when that is empty |
| OpenCode | the bridge's snapshot | Slorp and the plugin each send a message with metadata that names it, which OpenCode keeps on the stored message and never shows the model. Every execution that ends leaves an `idle` record in the transcript under the end event's id. The plugin reports each one it has not yet reported, in order, as a list: the user messages since the record before, the text of the last assistant message, and the record's outcome, with `provider.content-filter` as refused. An end it did not hear, such as a first turn over before it had connected, is found at its next read |
| Codex | the adapter, on `turn/completed` | The turn's id and status, with a failure for policy as refused. `Replies` are the client ids of the turn's user messages, and the turn is joined when it has more than one. The answer is the agent message `turn/completed` carries. The adapter sends a first prompt with the first message's id as its client id, where today it sends one made up and not kept |

- On OpenCode and Codex a message sent while a turn runs joins that turn and gets none of its own; the turn then ends with the answer to the last message that joined. On Claude Code a reply waits for the turn to end, and only what is typed in an attached terminal joins.
- A turn no message began, such as a compaction asked for by hand, leaves a record with no replies. It is why the hub keeps more than the latest: one can end a few milliseconds after the run's own.
- A record is written in the same `Apply` that sets the session's status, and the session's snapshot carries each kept record's turn and outcome, so a new record always ticks.
- Slorp's own Stop leaves no record on Claude Code or OpenCode: it ends the session or closes its runtime before the turn's end is told. A session stopped that way is closed, which is what a node is stuck on.
- A session whose plugin sends no record never ends a node's turn. The check before a run refuses it (§4.3).

As built in Phase 3:

- **Claude Code.** A plugin cannot read anything the launch could hand its session: the environment it sees is the daemon's, and `--bg` ignores `--session-id`. So the first message is tied on Slorp's side, by the job the launch printed, to the session's first turn when that turn began with the message's text and no reply began it. An end heard before the roster has listed its session is filed at the plugin's next poll. The plugin is 0.1.8, and `claude.TellsEnds` says of a version whether it tells of ends.
- **OpenCode.** The snapshot carries a session's last four ends each time, within 256 KiB, and the bridge files those the session does not keep yet. The metadata key is `slorpReply`. The plugin is 0.9.0, which a session's `PluginVersion` says.
- **Codex.** An id is Slorp's only when the adapter sent it, since a terminal gives its own prompts ids too. A turn whose start was not heard is read back; one that ends while Slorp is not connected, or whose messages cannot be told, leaves no record, and its node waits for Use Latest Response. The session's status is set one `Apply` before the record is filed, since Codex says a thread is idle before it says the turn completed.
- **A join on Claude Code** is a prompt delivered into a running turn from anywhere but the session's own work. A background task's notification, and the notes between an agent and its observer, arrive the same way and are not joins. The first run on a real model showed it: its node was stuck as joined by two notifications of its own background tasks.
- **Dropped replies** carry why, as their bridge said: `Reply.Reason`, set by `Hub.AckDropped`.

A `working` node's turn has ended when one of its session's records is of a turn of the run's own (§4.5). When the outcome is answered, the turn was not joined and the answer is not empty, the steps below follow. Otherwise the node is stuck, with which of those it was as the reason.

In order:

1. **The response.** The record's `Answer`, or the whole of it through `History.Reply` when it was cut. When the whole cannot be read, each handoff out of the node is held with what stood in the way, as Send To's dialog says today.
2. **The phrase.** The phrases the node was asked for are those written into the message it was delivered, which the run recorded with their text as sent. When it was asked for some and its response ends with none, a `Held` of kind `phrase` is made and nothing goes until the user says which it was, or that it was none.
3. **The edges.** Each edge out of the node goes when its `When` is empty or is the phrase the response ended with.
4. **The limit.** An edge that goes and has `Sent < Limit` is sent on its own and counted. One at its limit with `ThenStop` is dropped. One at its limit with `ThenAsk` becomes a `Held` of kind `limit`.
5. **The ceiling.** A send that would take `Delivered` past the ceiling is held instead, as kind `ceiling`. Sending it raises the ceiling by its own size again.

A phrase no edge waits on sends nothing on. That is how an approval ends a loop.

### 4.7 Gathering

A message for a node that gathers is kept until **nothing that can reach the node is still under way**: no other node from which the graph leads to it is `starting`, `sending`, `working` or has messages waiting, and no held handoff comes from such a node. Then everything kept for it is delivered as one message: each arrival as its own handoff rendered it, in the order of the workflow's edges, a blank line between.

- The separate aggregator: three reviewers hand to a fourth node that gathers. It is delivered to once, when the last reviewer has ended.
- The re-entrant coordinator: the entry node gathers. Its input reaches it at once, since nothing is upstream of it yet. Its edges to the reviewers are `Limit: 1, Then: ThenStop`, so its second turn sends nothing and the run finishes.
- A reviewer whose edge does not go contributes nothing, and the rest are gathered without it.
- A stuck reviewer holds the gather. Skipping it is deferred (§11.6).
- Only a gathering node ever waits on another node, so the one way for a run to wait on itself is two gathering nodes that can each reach the other. The check refuses that graph (§4.3), and both shapes above pass it.

### 4.8 Held handoffs

```go
// Held is something a run will not do until the user says.
type Held struct {
	ID string `json:"id"`
	// Kind is why: HeldLimit, HeldCeiling, HeldPhrase, HeldCut or HeldFailed.
	Kind string `json:"kind"`
	Node string `json:"node"`
	Edge string `json:"edge,omitempty"`
	// Text is the message that would go, as rendered.
	Text string `json:"text,omitempty"`
	Why  string `json:"why,omitempty"`
}
```

| Kind | Raised when | The user may |
|---|---|---|
| `limit` | an edge is past the times it goes on its own | send it, with the message changed if they like; or drop it |
| `ceiling` | the run has sent as many handoffs as it may | the same |
| `phrase` | a response ends with none of the phrases asked for | say which phrase it was, or none |
| `cut` | the whole of a long response could not be read | send what there is; or drop it |
| `failed` | a session could not be started, or a reply was dropped | try again; or drop it |

A held handoff is an item under Attention and opens in the Send To dialog, with the run's message in place of a draft and Send and Drop in place of choosing where it goes. Dropping the last thing a run was waiting on finishes it.

### 4.9 Starting sessions

The body of `POST /api/sessions` becomes a `Starter` both the route and the engine use:

```go
// Start begins a session as asked and files it. It returns the session's
// id, or the job it runs as when its agent has not listed it yet.
func (s *Starter) Start(ctx context.Context, in StartRequest) (id, job string, err error)
```

- `kb.Profile` gains `Request(dir, effort, name, prompt) StartRequest`, the mapping the page makes today.
- Claude Code's adapter reports the job it read from `backgrounded · <job>` through `hub.ReportLaunchJob`, as the other two do, so a session the roster was slow to list is still found, by `Session.Job`.
- A node's session is named `<workflow> · <node label>`, cut to the 80 runes a name may have.
- A first message over `startLimit` is held as `failed` with that as its reason.
- A `StartRequest` carries the id of its first message, which each adapter ties the session's first turn to (§4.6).

### 4.10 Attention

- A run's sessions ask for the user only when they are stopped: the hub treats a session of a running run as it treats a role whose attention is `stopped`, unless its role says `none`. Finished work in the middle of a run is the run's to hand on, not the user's to look at.
- Each `Held` is an item of kind `handoff`, urgency `awaiting`.
- A run that finishes is one item of kind `review`, urgency `whenever`, titled with the workflow's name and opening the run.
- When a run ends, its sessions ask as any others do.

### 4.11 Restart and stop

Neither a stopped run nor a paused one may send anything afterwards, so both take back what is still queued.

```go
// Cancel drops a reply that is still queued, and reports whether it did:
// one a bridge has claimed is not dropped.
func (h *Hub) Cancel(replyID string) (bool, error)
```

`Cancel` holds the lock `Claim` holds, so a reply is either cancelled or claimed and never both.

- **Stop** ends a run: nothing more is sent and what is held is dropped. Each reply the run has queued is cancelled. A node whose reply was already claimed, or whose session is still starting, is taken to be working. The session of each node that is `working` is stopped through its launcher, one still starting as soon as it is listed. Which those are is the run's own to say, from its nodes' states, and not the sessions' statuses. The sessions of nodes that are `resting` are left open.
- **When Slorp starts**, before any adapter runs, every run that was `Running` becomes `Paused` and each reply it had queued is cancelled. A reply that was claimed and not acknowledged may have begun a turn, and the run says so of that node. A paused run can be looked at and ended, and its sessions are whatever their agents kept of them. It cannot be continued (§11.4).

### 4.12 API

| Route | Does |
|---|---|
| `POST /api/phrases`, `POST /api/phrases/{id}`, `DELETE /api/phrases/{id}` | as the handoff routes do |
| `POST /api/workflows`, `POST /api/workflows/{id}`, `DELETE /api/workflows/{id}` | add, replace whole, remove. Adding and replacing answer 200 with `problems`, the check's list, and adding with `id` too |
| `POST /api/runs` `{workflow, dir, effort, input, startRuntime}` | checks and starts a run: 202 with its id, or 400 with the problems |
| `GET /api/runs/{id}` | the run whole, with the text of what is held |
| `POST /api/runs/{id}/held/{held}` `{do: "send"\|"drop"\|"phrase", text, phrase}` | answers something held |
| `POST /api/runs/{id}/nodes/{node}/latest` | Use Latest Response (§4.5) |
| `POST /api/runs/{id}/stop` | Stop (§4.11) |

`/api/sessions` gains `runs`: every kept run, the latest first, each without its input, its nodes' messages and turns, or the text of what it holds, so the snapshot stays small. Starting a run answers 202 with its id, or 400 with a list of sentences. An unknown run, node or held thing is 404, and a request the run refuses is 400 with why. Phrases and workflows ride in `knowledge`, and `problems` holds the check's list for each workflow, by workflow, so the page hears when a handoff's text changes what the check says. The engine calls `Hub.SetRuns` when a run changes.

### 4.13 The page

**Settings → Handoffs.** A list of phrases above the handoffs, each a name and a line of text. The line under a handoff's box that names the variables names the phrases too. `handoffText` fills in `{{phrases.name}}`, so a phrase works in Send To by hand.

**Workflows**, a new view between Sessions and Pull Requests: the workflows and their runs listed on the left, the canvas on the right.

*The canvas.*
- A scrolling area of fixed size. Nodes are HTML cards placed by `left` and `top`. One `<svg>` beneath them draws each edge as a curve with an arrowhead. Each edge's chip is HTML at the curve's midpoint.
- Two edges between the same pair in opposite directions bow apart. An edge from a node to itself is a loop above it.
- A node is moved with pointer events and pointer capture. While it moves, the card's style and its edges' paths are set directly, with no `render()`. What is being dragged is held in a variable the templates read, so a redraw from a service tick in the middle draws the same thing. The position is saved when it is let go.
- An edge is made by dragging from the handle on a node's edge to another node, or from **Add Handoff To…** in the node's panel, which needs no pointer.
- A card shows the node's label, its harness and model from its profile, a mark on the entry node and one on a node that gathers. A chip shows the handoff's name, the phrase it waits on, and its limit, as `changes_required · 2× then ask`.

*The panel* beside the canvas edits what is selected.
- A node: label, profile, gather, entry, remove.
- An edge: handoff, with a way to its text in Settings; when, as Always or a phrase; the limit and what follows it; remove.
- Nothing selected: the workflow's name, what it is for, its opening handoff, its ceiling, and the check's problems, each of which selects what it is about.

*Starting a run.* **Run** opens a dialog: the directory, chosen as New Session chooses one; the effort; the input; and, when a node runs on Codex and its app server is not running, the choice to start it.

*A run* is drawn on the same canvas and cannot be edited there.
- A card carries its session's status dot and how many times it has been entered, and opens the session.
- A chip carries how many times its edge has gone against its limit.
- The panel lists what is held, what each stuck node waits on with **Use Latest Response** where it applies, and **Stop**.
- A session's page says which run and node it is, and leads back.

*The demo* has no workflows: the view says they are run by the Slorp service, as Settings says of handoffs.

## 5. Changes by file

| File | Change |
|---|---|
| `internal/kb/phrases.go` (new) | `Phrase`, add, edit, remove, the name and text rules, what uses a phrase |
| `internal/kb/workflows.go` (new) | `Workflow`, `Node`, `Edge`, add, replace, remove, the shape rules, `Check` |
| `internal/kb/knowledge.go`, `handoffs.go`, `profiles.go` | `Knowledge.Phrases` and `Workflows`; removal refused for what a workflow uses; `Profile.Request` |
| `internal/workflow/render.go` (new) | a handoff's text filled in, in Go; which phrases a text asks for; whether a response ends with one |
| `internal/workflow/run.go`, `step.go` (new) | `Run`, `NodeRun`, `Held`, `Seen`, `Act`, and `step` |
| `internal/workflow/engine.go` (new) | the goroutine: hub ticks and requests in, runs saved, acts performed, pausing at start |
| `internal/hub/hub.go` | `Ended` and a session's last eight, `Session.Ends`; `Cancel`; a reply's state by id; sessions of a running run held to `stopped` attention; run items beside session items |
| `internal/server/server.go`, `bridge.go` | the bridge's event route takes `turnId` and `reason` and writes the record; `bridgeSnapshot.Ended` and its `apply` |
| `integrations/claude-code/hooks/register.ts`, its tests, its `.claude-plugin/plugin.json`, the root `.claude-plugin/marketplace.json` | `turnId` and `reason` in the two reports, the reply a turn began with, a message that joins; a reply Claude Code refuses reported as dropped; a new version |
| `integrations/opencode/slorp.ts`, `slorp.test.ts`, `package.json` | each reply sent with metadata naming it; the ends not yet reported, read from the transcript's `idle` records, in the snapshot; a new version |
| `internal/codex/turns.go`, `threads.go`, `launch.go` | the record, written on `turn/completed`, with every client id of the turn; a first prompt sent under the first message's id |
| `internal/opencode/runtime.go` | a first prompt sent with metadata naming the first message |
| `internal/server/start.go` (new), `server.go` | `Starter`, taken out of `POST /api/sessions` with no change in behaviour |
| `internal/server/workflows.go` (new) | §4.12's routes; `runs` in `/api/sessions` |
| `internal/claude/launch.go` | report the job of a session just started |
| `main.go` | build the `Starter` and the engine, and hand both to the server; pause what was running before any adapter starts |
| `index.html` | §4.13 |
| `testdata/handoff-cases.json` (new) | texts, variables and what each comes to, run by the Go renderer's test and by the page's |
| `e2e/workflows.spec.cjs` (new), `e2e/handoff.spec.cjs` | the canvas, a run, held handoffs; phrases in Send To |
| `integrations/workflow-smoke.py` (new) | runs across real sessions on loopback models |
| `integrations/*/turn-gate.py` (new) | Phase 0's gates: what each harness tells of a turn and its end, asserted against real sessions on loopback models |
| `README.md`, `e2e/README.md` | what workflows are |

## 6. Phases

Phase 1 stands alone and is useful by itself. Phase 3 stays inside the hub, the bridge and the three integrations, and can be built beside Phases 1 and 2. Phase 5 needs only Phase 2 and can be built beside Phases 3 and 4.

**Phase 0 — gates.** Answer §8's U1 to U7 with each integration's own gate script, on loopback models where the question allows. The question each gate is there to answer is the same: can this ended turn, and this answer, be tied to the message Slorp delivered?
*Done when:* each is answered, and any answer that contradicts §4 has changed §4.

**Phase 1 — phrases.** The knowledge base, the routes, Settings, and `{{phrases.name}}` in Send To.
*Done when:* a phrase is made, renamed and removed under Settings; one a handoff uses cannot be renamed or removed; a handoff that names one sends its text through Send To; the Go renderer and the page's agree on every case in the shared file.

**Phase 2 — workflows as data.** The knowledge base, `Check`, the routes. No page.
*Done when:* with `curl`, both example workflows are saved and check clean; each problem of §4.3 is reported for a workflow made to have it; a profile, handoff or phrase in use cannot be removed.

**Phase 3 — how a turn ended.** `Ended` in the hub, the bridge's event route and snapshot, both plugins, and Codex's adapter. Nothing reads the records yet.
*Done when:* for each harness, a turn that is answered, one that is interrupted in the harness's own way and one that fails each leave a record with that outcome, the reply that began it and the answer it ended with; a first message's id comes back on the session's first turn; a final message with no text leaves an empty answer on Claude Code and OpenCode, and never the turn before's; a turn another message joined says so; two turns that end within a moment of each other both leave records; an OpenCode turn that ended before the plugin had connected is still reported; a reply beginning with `/` to Claude Code is dropped with its reason and not left claimed; a plugin of the version before leaves no record and nothing else changes for it.

**Phase 4 — runs.** `step`, the engine, `Starter`, `Cancel`, the run routes, Attention. No page.
*Done when:* against the hub with scripted sessions, the loop ends on an approval in round one; it holds at its limit and goes on when sent; a response with no phrase holds; an interrupted turn and an empty answer each leave their node stuck, and Use Latest Response moves it on; both deep-review shapes gather once and finish; a message the user typed into a node's session sends nothing; a run stopped after a reply is queued and before it is claimed delivers nothing afterwards; a restart leaves the run paused and delivers nothing afterwards; `POST /api/sessions` behaves as before.

**Phase 5 — the editor.** The Workflows view, the canvas and its panel.
*Done when:* both example workflows are built from nothing with the pointer, and again without it; a node dragged while the service ticks stays under the pointer; the check's problems show and select what they are about.

**Phase 6 — runs on the page.** Starting one, watching it, held handoffs in the Send To dialog, Use Latest Response, Stop, run items under Attention.
*Done when:* a run is started, watched to its end and stopped from the page; a held handoff is changed and sent from Attention; a session's page leads to its run.

**Phase 7 — real sessions.** `workflow-smoke.py`: the loop with a Claude Code implementer and an OpenCode reviewer, and the separate-aggregator review with a Codex node, on loopback models scripted to end with phrases.
*Done when:* both run to their end unattended; the loop holds at its limit when the reviewer never approves; a turn interrupted in each harness is not handed on.

As run on 2026-11-30, `integrations/workflow-smoke.py` passes its nine scenarios in about 100 seconds. Its first run found that a run's first message carried an id with slashes in it, which the OpenCode plugin does not pass on, so a node on OpenCode never ended its first turn; the id is now letters and digits alone. It does not exercise a model that fails, a `ceiling` hold, a message beginning with `/`, starting Codex's app server from a run, or Stop on a Codex node.

**Phase 8 — words.** README, the integration READMEs, `e2e/README.md`.

## 7. Testing

- **Knowledge base** (`internal/kb`): phrase names and texts, each refusal; what uses a phrase, a handoff, a profile; a workflow's shape rules; `Check` as a table, one row for each problem and one for each example workflow.
- **Rendering** (`internal/workflow`): the shared cases; a phrase name that is not known left as written; a response's last line matched through blank lines, emphasis marks and case, and not matched mid-line or mid-response.
- **Hub and bridge**: a record written with the status it goes with; the prompt remembered from a start and matched by turn id; a completion with no start heard; each outcome from each harness's own words for it; `Cancel` against a `Claim` of the same reply, each winning once.
- **Plugins and adapter** (`claude-code/tests`, `slorp.test.ts`, Codex's fake app server): the fields sent for an answered, an interrupted and a failed turn; nothing else in what each sends changed.
- **`step`**, as tables of what is seen and what follows: a record that names the run's reply; one that names another; one of a turn that was joined; a record with no replies ending just after the run's own; a turn that is not the run's; each outcome that is not answered; an answered turn with no answer; each kind of held; an edge under, at and past its limit with each `Then`; the ceiling; a gather with one branch late, one that never goes and one stuck; the re-entrant coordinator finishing; Use Latest Response; a message waiting behind a turn.
- **Engine**: the run saved before each act; a start that returns a job and no id; a reply dropped; a whole response that cannot be read; every running run paused at start with its queued replies cancelled; Stop after a reply is queued and before it is claimed; Stop after it is claimed; Stop while a session is starting; Stop leaving idle sessions open.
- **Server**: each route's answers; `Starter` giving `POST /api/sessions` the answers it gives today, by the existing tests unchanged.
- **Browser** (`e2e/workflows.spec.cjs`): the canvas built by pointer and by panel; opposite edges drawn apart; a drag across a redraw; a run's dots and counts following the service; a held handoff changed and sent; a missing phrase answered; Stop.
- **Smoke**: Phase 7.
- **Mutants, by hand**, after the commit they test: a completion with no text keeping the last answer; a record taken for the run's own when it names another reply; a joined turn handed on; the run's record lost to a later one of the same session; an interrupted turn handed on; Stop leaving a queued reply; the check passing two gathering nodes in one cycle; a phrase matched anywhere in a response; an edge sent past its limit; `ThenStop` asking; a gather that does not wait for a stuck branch; a gather that waits on a node that cannot reach it; a turn that is not the run's sending on; a run left `Running` across a restart.

## 8. What the gates found

Phase 0 was run on 2026-11-30 against Claude Code 2.1.333, OpenCode 2.4.1 and Codex 0.172.0, on loopback models in homes of their own. Each harness has a `turn-gate.py` beside its other gates that asserts what is said here, so a later version that changes one fails it. §4.5, §4.6, §4.9 and §4.11 were rewritten to these answers.

| | What was asked | What was found |
|---|---|---|
| U1 | A session whose turn has ended takes a reply, which begins a turn | **Holds on all three**, many times over on one session. A Claude Code session in the background is never `done`: its roster row reads state `working` between turns, and Slorp shows it so |
| U2 | A message Slorp delivered comes back as the prompt of the turn it began | **The text does not hold well enough to match on; an id does.** Each harness gives the text back whole, but Slorp trims a first prompt, and `LastPrompt` is trimmed, and on OpenCode cut in UTF-16 units. Codex returns the client id on the user message; OpenCode keeps metadata on it; Claude Code's plugin knows the reply it submitted. A message beginning with `/` is refused by Claude Code as a reply, and left `claimed` for good by the plugin as it is, and run as a command as a first prompt |
| U3 | Claude Code's `turn.start` and `turn.complete` carry one `turnId` and a `reason` | **Holds**, the first prompt included, over 27 turns with no id shared and no completion without its start. `aborted` comes only from Esc in an attached terminal, with what was written so far as its answer. Slorp's Stop ends the session with no `turn.complete` at all. A reply waits for a running turn to end; a prompt typed in an attached terminal joins it |
| U4 | OpenCode's transcript read after an end holds that turn's prompt and answer; Codex's `turn/completed` tells how a turn ended | **OpenCode: the read holds the turn, but its latest prompt and answer may be the next turn's**, which can begin within 5 ms. The turn is what lies between two `idle` records. Failed, interrupted and a content filter are each heard once. Slorp's Stop is not heard. **Codex: holds** for completed, interrupted and failed, once per turn; an interrupted or failed turn carries no answer. **On both, a message sent while a turn runs joins it** |
| U5 | A turn that did its work ends with a final message that is not empty | **Could not be answered** on a scripted model. What each reports when it is empty: Claude Code an empty answer; OpenCode's transcript an empty last message; Codex an earlier answer of the same turn where there was one |
| U6 | A first prompt of 200,000 bytes starts a session | **Holds on all three** on macOS. Codex takes 1,048,576 characters. Not run on Linux, where one command-line argument is held to 131,072 bytes, which would bound Claude Code's first prompt there |
| U7 | A session keeps its id through a run, compaction included | **Holds on all three**, through an automatic compaction on each and one asked for by hand on OpenCode and Codex. A compaction asked for by hand is a turn of its own with no message; an automatic one runs inside the turn that needed it |

## 9. Decisions for Jeff

Each has a default the plan is written to.

- **D1. The engine is a package of its own that follows the hub.** Default: yes. The alternative puts runs inside `hub.go`, which is 2,760 lines and holds one lock.
- **D2. A run keeps a copy of the graph and of every handoff, phrase and profile it uses.** Decided on 2026-11-30, after review: yes. The first default read the three afresh at each send, which let a handoff a run still needed be removed once the saved workflow stopped using it.
- **D3. An opening handoff on the entry node.** Default: yes, optional. Without it the entry node cannot be asked for a phrase except in what the user types as the input.
- **D4. A run's sessions ask for you only when stopped.** Default: yes. Otherwise every turn in a run can raise "finished work to look at".
- **D5. Stop stops the sessions that are working.** Default: yes. The alternative leaves them, and Stop only ends the following.
- **D6. Two renderers, one in the page for Send To and one in Go for runs, held together by shared cases.** Default: yes. The alternative has the server draft Send To's message too, which is one renderer and a slower dialog.
- **D7. Use Latest Response.** Default: yes. Without it a node whose session failed and was mended by hand can never go on.
- **D8. Gathering waits for everything upstream to come to rest.** Default: yes. It needs no bookkeeping of which fan-out an arrival belongs to.
- **D9. What a workflow uses cannot be removed.** Default: yes. This changes removing a profile or a handoff, which nothing refuses today.
- **D10. A new edge goes once on its own and then asks; a run's ceiling is 50 handoffs.** Default: yes.
- **D11. The demo has no workflows.** Default: yes, for now.
- **D12. A turn another message joined is not handed on.** Decided on 2026-11-30: yes, for now. It follows from what he says to a run's session sending nothing on, and the answer may be to the other message. The node waits for Use Latest Response.
- **D13. A message beginning with `/` is held and not sent to a Claude Code node.** Decided on 2026-11-30: yes, for now. The alternative changes the message, by putting something before it.
- **D14. A final message with no text leaves its node stuck, though the transcript may hold earlier text of the turn.** Decided on 2026-11-30: yes, for now. Use Latest Response takes the earlier text when he wants it.

## 10. Decided in design

Jeff's decisions of 2026-11-30, which this plan is written to.

- A node points at a session profile. The run supplies the directory and the effort.
- Every node gets a fresh session.
- A run has one directory that all its nodes work in, picked at run start.
- A round that ends with the reviewer finding nothing to change ends the loop. There are at most N rounds on their own; after that the run pauses and asks, and he directs it by hand. This is how he works manually today, where late review feedback is often only nits.
- What decides whether a handoff goes is not baked into Slorp. The instruction is in the handoff's message, in his words. The rule and the limit are on the edge, not on the saved handoff, which stays a message and nothing more.
- A phrase is a named piece of text, shared by every workflow and by Send To, written `{{phrases.name}}`, and kept under Settings beside handoffs. That placement may change.
- A phrase counts when it is the last line of the response. A response that ends with none of the phrases asked for pauses the run and asks.
- An edge points at a saved handoff, as a node points at a profile.
- What he says to a run's session directly sends nothing on. To move a run on by hand he goes through Slorp.
- Both shapes of the deep review must work: the coordinator re-entered, and a separate aggregator that has seen nothing but the reviews.
- A run does not resume across a restart. It pauses.
- Nothing new for permissions. A session that stops at a prompt waits under Attention.
- The editor is hand-built, with no dependencies.

After another agent's review of this plan, the same day:

- A turn's end is told by each harness as a record, and not inferred from a session's status. This puts a small change in both plugins and in Codex's adapter, which he accepted once the size of it was known, and it means every Claude Code and OpenCode node needs the plugin at the new version.
- A turn that was interrupted, refused or failed, or that ended with no answer, is never handed on. Its node waits for him.
- A run copies the handoffs, phrases and profiles it uses when it begins. Changing a handoff's wording does not reach a run under way.
- Stop, and the pause at a restart, cancel what the run still has queued.
- The check refuses two gathering nodes that can each reach the other.
- The button that takes a session's last response as a stuck node's own is called Use Latest Response.

After the gates of Phase 0, the same day. He confirmed D12 to D14 as written, for now:

- A turn another message joined is not handed on; its node waits for Use Latest Response.
- A message beginning with `/` is held and not sent to a Claude Code node.
- A final message with no text leaves its node stuck.
- A run's turn is tied to its message by an id on all three harnesses, and never by matching text.
- The hub keeps a session's last eight turn ends, not one.

## 11. Deferred

Each of these was raised on 2026-11-30 and set aside to keep the first version simple.

### 11.1 A local-model judge

A condition written in plain words, which the local model answers yes or no over the response. Slorp already has the model and the log of what it did, but a run would then depend on the model being present and right. It would sit beside the phrase as another kind of `When`, still defined on the edge and not baked into Slorp.

### 11.2 Existing sessions

Designed on 2026-12-01 in §15, without a picker of sessions for each node at an ordinary start.

- Binding a node to a session that is already open, so a reviewer can be looped onto work in progress.
- Starting a workflow from a session's latest response, as a Send To target.

### 11.3 Permissions for unattended nodes

Designed on 2026-12-01 in §14, on the profile and not the node. Rules that let Slorp allow prompts itself stay deferred.

Slorp starts sessions without setting a permission mode, so an unattended implementer stops at its first edit prompt. A per-node setting would map to each harness's own: Claude Code's permission mode, an OpenCode agent's permissions, Codex's approval policy. Rules that let Slorp allow some prompts on a node's behalf are a further step.

### 11.4 Resuming a run after a restart

OpenCode sessions Slorp started close when Slorp exits, so resuming means reopening them. Codex sessions keep running. A reply waiting behind a prompt is dropped at restart, by an earlier decision, so a handoff in flight would need to be sent again. A launch in flight when Slorp stopped has an outcome nobody knows.

### 11.5 A cap on concurrent work

A limit on how many of a run's sessions work at once, across all runs. It matters for local models, which serve one or two requests at a time, and for provider rate limits. Toasters' lesson: per-fan-out limits multiply under nesting, so the cap belongs in one place.

### 11.6 A branch that never arrives

Letting the user skip a stuck or failed branch so a gather goes ahead with what arrived. In this plan the user answers the stuck session, uses Use Latest Response, or stops the run.

### 11.7 Parallel writers

Branches that write in parallel share the run's directory and can overwrite each other. In this plan that is the user's to avoid. Toasters gives each writing branch its own worktree and promotes one.

### 11.8 A worktree per run

Having Slorp create a git worktree of the picked directory on a new branch for the run, chosen at run start, with the workflow remembering its default.

- Working in the directory directly stays necessary for review workflows, which must see uncommitted changes.
- A new worktree keeps an unattended implementer out of the checkout in use, and keeps two runs apart.
- A new worktree does not carry uncommitted changes or installed dependencies.
- Where worktrees are put, and who cleans them up, is not settled.

### 11.9 The canvas

Auto-layout and zoom. Designed on 2026-12-01 in §16.

### 11.10 Found by the gates, outside workflows

Each of these is how Slorp behaves today, with or without a run. Only the second is fixed by this plan, in Phase 3.

- A Claude Code session in the background reads `working` between turns: its roster row keeps state `working`, which Slorp reads at its next poll after the plugin said `idle`.
- A reply beginning with `/` to a Claude Code session is claimed and never delivered or dropped, since the plugin does not report that Claude Code refused it.
- An OpenCode session's first turn can end before the plugin has connected, about two seconds in. Its end is then missed, and one that failed shows `idle`.
- OpenCode's `LastPrompt` is cut at 8,000 UTF-16 units and not runes, which can split a character.
- A Codex thread whose turn failed shows "Codex reported a system error" in place of the turn's own error.
- Two replies queued for a Codex session together join one turn, since the adapter sends the second as soon as the first is accepted.
- An interrupted OpenCode turn shows `idle` with the half-written answer as what it last said.

### 11.11 Export and import

Raised by Jeff on 2026-12-01, for later. Exporting and importing settings and what Slorp keeps for the user, such as handoffs, phrases and session profiles, so that his can be shared with coworkers in a simple way. Further off, an online registry of some kind that "packs" could be installed from.

Not designed. What a design will have to answer:

- What goes in an export, and whether workflows do. A workflow names its handoffs, phrases and profiles by id, so they travel together or not at all.
- What an import does with a name that is already taken.
- What is the machine's and not the user's to share: a profile's directory, an effort, a role.

## 12. Left out on purpose

- **Typed outputs and schemas between nodes.** Toasters validates structured output at every edge. Slorp's nodes are chat harnesses and their output is prose. Slorp is a harness of harnesses, not a harness.
- **Node configs that are their own copy.** A node points at a profile.
- **A rule on the saved handoff.** A handoff is a message. When it goes is the graph's to say.
- **An unlimited edge.** Every edge has a limit, which is what bounds every loop.

## 13. Ends

Designed with Jeff on 2026-12-01, after the nine phases. A run had one ending, `finished`, which meant only that nothing was left to do: an approval, an edge that stopped at its limit and a node with no way out all looked the same, and no response was the run's result.

### 13.1 Decided

- An **end** is a node with no session, of kind success or failure, drawn on the canvas and joined to like any node.
- A turn that ends with **nowhere to go**, in a workflow that has an end, is held, and the user says where it goes.
- Branches still at work when an end is reached finish. A failure end outranks a success end.
- An edge that stops at its limit loses its handoff, and a run that reaches no end is **incomplete**.
- A workflow with no end runs as before, and the check warns of it.

### 13.2 The workflow

```go
// Kinds of end.
const (
	EndSuccess = "success"
	EndFailure = "failure"
)

type Node struct {
	// ... as before ...
	// End is EndSuccess or EndFailure for an end, which has no session, and
	// empty for a node that has one.
	End string `json:"end,omitempty"`
}
```

- Kept shape: `End` is one of the three; an end's `Profile` and `Gather` are cleared when it is kept; an edge that starts at an end is refused ("a workflow's edge starts at an end"). Ends count toward the 24 nodes.
- An edge into an end goes always or on its phrase, as any edge. Its `Handoff` is optional: the **closing handoff**, which the response is wrapped in to make the run's result, with the variables of any edge; empty is the response as written. Its `Limit` and `Then` mean nothing and are kept as given.

### 13.3 The check

- Errors: "The entry is an end." An end is never asked for a profile, and an edge into an end never for a handoff (one that names a handoff that is gone is still an error). An end nothing leads to from the entry is an error as any node is.
- Warnings, after those there are, in this order:
  - once, on the workflow: "No end can be reached from the entry, so a run cannot say how it ended." Given when the workflow has an entry that is a node of it.
  - per node, in a workflow that has an end: `The node "X" is asked for the phrase "p", which no edge out of it waits on, so a response that ends with it will be held.` Given for each phrase a handoff into the node asks for that no edge out of it waits on, unless an edge out of it goes always.
  - per node, in a workflow that has an end: `The node "X" has no edge out of it, so its response will be held.` Not given of an end.

### 13.4 The run

```go
// Outcomes of a finished run of a workflow that has an end.
const (
	OutcomeSuccess    = "success"
	OutcomeFailure    = "failure"
	OutcomeIncomplete = "incomplete"
)

// Kinds of Lost.
const (
	LostLimit   = "limit"   // its edge had gone as often as it may, and stops after
	LostDropped = "dropped" // the user dropped what was held
)

const HeldNowhere = "nowhere"

type Run struct {
	// ... as before ...
	// Reached are the ends the run has come to, in order, and Lost the
	// responses and messages that went nowhere.
	Reached []Reached `json:"reached,omitempty"`
	Lost    []Lost    `json:"lost,omitempty"`
	// Outcome is how a finished run of a workflow that has an end ended, and
	// End the end that says so, empty when it is incomplete.
	Outcome string `json:"outcome,omitempty"`
	End     string `json:"end,omitempty"`
}

// Reached is an end a run came to.
type Reached struct {
	End  string    `json:"end"`            // the end's node
	Node string    `json:"node"`           // the node whose response it is
	Edge string    `json:"edge,omitempty"` // empty when the user sent it there
	Text string    `json:"text"`           // the result
	At   time.Time `json:"at"`
}

// Lost is a response or message of a run that went nowhere.
type Lost struct {
	Kind string `json:"kind"`
	Node string `json:"node"`
	Edge string `json:"edge,omitempty"`
}
```

Rules, all in the pure core:

- **An edge into an end** that goes with the phrase reaches the end: a `Reached` with the response, wrapped in the edge's handoff when it has one. It does not count toward the edge's limit, `Sent`, `Delivered` or the ceiling, and nothing is delivered. A cut response is held as `HeldCut` on that edge as on any other, and sending it reaches the end with the text sent.
- **Nowhere to go.** When a node's turn is handed on and no edge out of the node goes with its phrase (none that goes always, none that waits on it), and the workflow has an end, it is held: `Held{Kind: HeldNowhere, Node, Turn}`. In a workflow with no end nothing is held, as before. An edge that goes and is held, lost or sent is not nowhere.
- **Route.** `Route(r, held, edge, end, now)` answers a `HeldNowhere` with exactly one of an edge out of its node, which the turn then goes along (filled in through the edge's handoff, to its node or its end; it counts toward `Delivered` when it goes to a node, and not toward the edge's limit), or an end of the workflow, which is reached with the response as written and no edge. It is refused for any other kind of held, for an edge that is not out of the node, and for a node that is not an end.
- **Lost.** An edge past its limit whose `Then` is stop records `Lost{LostLimit, node, edge}` where it sent nothing before. Dropping anything held records `Lost{LostDropped, node, edge}`.
- **Outcome.** A run finishes as before: no node busy, nothing waiting, nothing held. When its workflow has an end, it then takes its outcome: failure with the last failure end reached, else success with the last success end reached, else incomplete with no end. A workflow with no end leaves both empty. A stopped or paused run has no outcome.
- `Brief` blanks each `Reached`'s text.

### 13.5 The service

- `POST /api/runs/{id}/held/{held}` takes `{do: "route", edge}` or `{do: "route", end}` beside the three it has.
- Under Attention, a `HeldNowhere` is an item as any held is: "X's response has nowhere to go. Say where to send it."
- A finished run's item says how it ended: "The run ended at "Approved"." whenever for a success; awaiting, for a failure, with the same words; awaiting for an incomplete run, "The run ended without reaching an end."; and as before, "The run has finished.", for a workflow with no end.

### 13.6 The page

- **Editor.** Add End beside Add Node. An end is a smaller card with a tick or a cross, its label and its kind; it has no handle to draw an edge from, can be drawn to, and cannot be the entry. Its panel has its label, Success or Failure, and Remove. An edge into an end has When and Closing Handoff ("None, the Response as Written"), and no limit; its chip has no count.
- **A run.** An end's card says whether it was reached, and is marked in its kind's colour when it was. The panel says how the run ended, shows the result (read whole from `GET /api/runs/{id}`) with Copy, and lists what was lost in sentences. A `HeldNowhere` is a row with a button for each edge out of its node and each end, and Drop. The list of runs says how each ended.

### 13.7 As built

- An end keeps a `NodeRun` that stays `fresh`, since the engine and the page read one for every node of the graph. Nothing is ever delivered to it.
- `Lost` is recorded for every workflow, with an end or without. The page lists it only for a run that failed or is incomplete, so the re-entrant coordinator's edges that stop at their limit, which is how that shape is meant to finish, are not shown as losses.
- A response held with nowhere to go offers each edge out of its node to another node, then each end once: along the node's own edge into it when it has one, so that its closing handoff is used, and straight otherwise.
- The edge that reached a failure end is tinted in the error's colour, and one that reached a success end as the edge of a node at work is.
- The page sends an end with `id`, `label`, `end`, `x` and `y` alone. The service gives `profile` and `gather` back empty, and the page does not send them again.
- A route to a node counts toward the handoffs sent, and is not checked against the ceiling or the edge's limit.

### 13.8 Left for later

- A response that could not be read whole and has nowhere to go is held as nowhere, and nothing says it is only the end of the response. Routing it sends what there is.
- An end that is reached does not stop the branches still at work, as decided. Stopping them at a failure was not built.
- An edge cannot name an end to go to at its limit; it asks or stops.

## 14. Permissions on the profile

Designed with Jeff on 2026-12-01. Slorp sets nothing about permissions on a session it starts, so an unattended implementer stops at its first edit.

### 14.1 Decided

- The setting is on the **session profile**, in each harness's own terms, as the model and the effort are. A node has no settings of its own (§12).
- Claude Code offers **Accept Edits** and **Auto Mode**. Nothing that turns permission checks off is offered, by any harness: not `bypassPermissions` or `--dangerously-skip-permissions`, and not Codex's `danger-full-access`.
- The modes that go on without asking are offered now, and a profile that has one is marked wherever it shows.
- Slorp answering prompts itself, by rule, is not built.

### 14.2 The profile

```go
type Profile struct {
	// ... as before ...
	// PermissionMode is Claude Code's: empty for as configured, or
	// "acceptEdits" or "auto". A local profile takes "acceptEdits" alone.
	PermissionMode string `json:"permissionMode,omitempty"`
	// CodexSandbox is empty for as configured, or "read-only" or
	// "workspace-write".
	CodexSandbox string `json:"codexSandbox,omitempty"`
	// CodexApprovals is empty for as configured, or "ask", "auto-review" or
	// "never".
	CodexApprovals string `json:"codexApprovals,omitempty"`
}
```

- Any other value is refused when the profile is kept, so a request written by hand cannot name a mode the page does not offer. A field that is not its engine's is cleared.
- Empty is today's behaviour: the harness's own configuration decides.
- OpenCode gets no field. Its profile names an agent, and the agent carries its permissions.

### 14.3 What each harness is told

- **Claude Code:** `--permission-mode acceptEdits` or `--permission-mode auto`, beside `--bg`. The flag outranks `defaultMode` in the user's settings.
- **Codex,** on `thread/start`, where what is set holds for the thread's later turns:
  - `sandbox`: `read-only` or `workspace-write`.
  - `ask` is `approvalPolicy: "on-request"` with `approvalsReviewer: "user"`.
  - `auto-review` is `approvalPolicy: "on-request"` with `approvalsReviewer: "auto_review"`, Codex's own reviewer in the user's place.
  - `never` is `approvalPolicy: "never"`: what the sandbox refuses fails back to the model and nobody is asked.
- `thread/start` answers with the policy, reviewer and sandbox the thread has. A start whose answer is not what the profile asked for fails, with both named.
- `hub.Launch` and the start request carry the three values. The New Session dialog has the fields too, filled from the profile it starts from, since it sends its own fields and not the profile.

### 14.4 What to know of each mode

From the harnesses' documentation, read on 2026-12-01.

- **Accept Edits** allows edits, and `mkdir`, `touch`, `rm`, `rmdir`, `mv`, `cp` and `sed`, inside the working directory. Any other command still asks unless the user's own allow rules cover it.
- **Auto Mode** has a classifier allow or block each action. What it blocks is refused and the model told why. After 3 blocks in a row or 20 in all it goes back to asking, and the node then waits as a stuck node does today.
  - It needs a model that supports it. Where it is not available Claude Code starts the session asking, and says nothing of it.
  - While it is on, Claude Code sets aside the user's broad allow rules, such as `Bash(*)`.
- **Codex's `workspace-write`** allows writes in the directory. Network access, and any other folders it may write to, are as Codex's own configuration has them, since `thread/start` takes the mode alone.
- **Codex's auto-review** reviews only what would have asked. After 3 denials in a row it interrupts the turn, which leaves the node stuck as an interrupted turn does.

### 14.5 To be shown before it is built on

- G1. A background Claude Code session started with `--permission-mode acceptEdits` edits a file in its directory with no prompt, and a hook's input names that mode. On a loopback model.
- G2. `thread/start` on the Codex in use takes `sandbox`, `approvalPolicy` and `approvalsReviewer`, answers with them, and they hold on the second turn. On a loopback model, in a home of its own.
- G3. What a reopened session of each harness keeps of its mode.
- **Not shown by a gate:** Auto Mode and Codex's auto-review deciding anything, since neither works against a loopback model. Jeff tries each once by hand on a real session.
- Codex's launch gate asserts that Slorp's policy equals a terminal's or is stricter. It becomes: equal when the profile says nothing, and what the profile says otherwise.

### 14.6 The page

- The profile's editor: for Claude Code, **Permission Mode** (As Configured, Accept Edits, Auto Mode); for Codex, **Sandbox** (As Configured, Read Only, Workspace Write) and **Approvals** (As Configured, Ask You, Auto-review, Never Ask); for a local profile, Permission Mode without Auto Mode.
- A profile's summary line names what is set. A profile with Auto Mode, Auto-review or Never Ask carries a mark, on its card and on the card of every node that points at it, in the editor and in a run.

### 14.7 Phases

1. The gates of §14.5.
2. The profile, the start request, `hub.Launch`, the two adapters, and the check of Codex's answer.
3. The page.
4. The smoke: a node on Accept Edits and a node on `workspace-write` with `never` each change a file with nothing asked.

### 14.8 What the gates found

Run on 2026-12-01 with Claude Code 2.1.333 and Codex 0.172.0, on loopback models in homes of their own.

- **A background Claude Code session with no flag, in a home whose settings name no mode, ran in `auto`,** and its write went through with nothing asked. The premise of this section, that an unattended implementer stops at its first edit, did not hold there. Whether it holds on a real account and model was not shown.
- With the settings naming `default`, the same write asked, and with `--permission-mode acceptEdits` over those settings it did not. The flag outranks the setting, and a hook's input names the mode.
- Codex's `thread/start` took every combination of the two fields and answered with it, and what was set held on the thread's second turn. `read-only` with `never` refused a patch back to the model and asked nothing.
- **A sandbox alone can be loosened by a repository.** In a directory Codex does not trust, whose own `.codex/config.toml` says `approval_policy = "never"`, a start naming only `workspace-write` was answered `never`, where a terminal there gets `on-request`. Approvals alone met no such exception under the seven configurations tried.
- **A reopened session:** Claude Code keeps its mode. Codex's `thread/resume` with nothing named keeps the approval policy and reviewer and takes the configuration's sandbox, so `workspace-write` came back `read-only`. Named on `thread/resume`, each is answered as asked.
- As Configured takes the user's own configuration, whatever it is, as a terminal does.

### 14.9 As built

- **A Codex sandbox is never set without approvals.** A profile, a start request and a launch that name a sandbox alone are refused. On the page, choosing a sandbox sets approvals to Ask You where they were As Configured.
- **A Codex session is reopened with what it was started with.** The sandbox and approvals are kept with the session's filing in the knowledge base, beside its effort and role, and sent on `thread/resume`. An answer that is not what was asked fails the reopen, with both named, before any prompt. A session with nothing kept reopens as before.
- Values are exact, with no trimming. A value that is not offered is refused on a profile of any engine, and not silently cleared; `auto` on a local profile is refused.
- The start request refuses a field that is not its agent's. Each adapter keeps its own closed list and refuses what is outside it, so nothing reaches a harness that the profile's check let through by mistake.
- `never` sends no reviewer, and the answer's reviewer is then not compared. Only what was asked for is compared. A granular approval policy in the answer is a mismatch when approvals were asked.
- A start whose answer does not match lets the thread go before `turn/start` and fails with no session.
- **Only the sandbox's type is compared.** An answer of `workspaceWrite` with network access or other writable folders is taken, those being the configuration's to say. The page says so, and no longer says "no network".
- **What a Codex session was asked for is kept when its thread's id is known, before its first prompt,** at the launch checkpoint, so a start that fails after that and leaves a session behind has it kept.
- **A closed Codex session's terminal and resume commands name what was kept,** as `--sandbox` and `--ask-for-approval`. Codex's command line cannot name who reviews approvals, so for a session kept as Ask You or Auto-review both are refused, with the reason, and it is reopened from Slorp. Copy Resume Command on such a session that is still open is refused the same way; Open in Terminal on one still attaches.
- A start request's three fields are left out when empty, so a start journaled before they existed still replays what it recorded.
- A journaled start or reopen replays under every shape its request has had since starts were first journaled (four for a start, two for a reopen), and one retried with anything changed, or with something an old shape could not hold, is refused under each. A test fails when an unchanged start would be fingerprinted anew, so the next field cannot repeat this.
- What the launch checkpoint kept for a session is not written again when the start is filed, so a start with nothing else to file makes one write.
- **The service says what it takes:** `capabilities.claude.permissions`, `capabilities.codex.permissions`, and `runsFrom` beside them. The page offers a permission, or a run from a session, only where the service says so, since the page can be newer than the service it is served by. **A choice the service does not take is never left out quietly:** the New Session dialog starts nothing and says which choice it is, with a button that sets it back to As Configured; a change to a profile's permission is refused and not shown as made; Send To with the session as a node sends nothing and says so. As Configured goes ahead. Where a field is held back the profile's editor says the service needs restarting.
- `CODEX-PLAN.md`'s rule that Slorp never overrides a sandbox or an approval no longer holds once a profile sets one.
- Claude Code calls the asking mode `manual` on its command line and `default` in settings and hooks. It is not offered.
- The gates: `turn-gate.py --only permissions`, `protocol-gate.py --only permissions`, and the launch policy gate across its seven configurations.
- **The page:**
  - The mark is drawn for a profile's own engine alone: Claude Code on Auto Mode, Codex on Auto-review or Never Ask. A node whose session was the user's carries none.
  - The line of help under a field says what the choice made does.
  - The New Session dialog sends the three only when they are set, and has the same rule for a sandbox.
  - A Claude Code profile on Auto Mode made local is sent with its mode cleared in the same change, since the service refuses the two together.
  - A test holds the page to naming no mode that turns permission checks off.

### 14.10 Left for later

- Slorp allowing prompts itself, by rule.
- Claude Code's `dontAsk`, which refuses what is not already allowed and never asks.
- Codex's network access inside `workspace-write`, and its permission profiles.
- Telling the user when a session asked for Auto Mode did not get it. A hook's input names the mode a session is in, so the plugin could report it.
- Showing the mode each session is in, since one started with nothing set may already be in Auto Mode.
- Forgetting what was kept for a Codex session once the session is gone.

## 15. A run begun from a session

Designed with Jeff on 2026-12-01. A run started only from an input, and every node started a session of its own, so a session already at work could not be reviewed in a loop without starting over.

### 15.1 Decided

- Send To offers **a workflow** as where a session's latest response goes, in one of two ways.
  - **As its input:** the response, in the handoff chosen, is the run's input. Every node starts fresh.
  - **As a node:** the session is one of the workflow's nodes for this run, and its latest response is that node's turn.
- The saved workflow does not change. Which session is a node is said when the run begins.
- An ordinary start does not offer a session for each node.

### 15.2 The run

```go
type NodeRun struct {
	// ... as before ...
	// Bound is whether the node's session was open before the run and was
	// given to it, and not started by it.
	Bound bool `json:"bound,omitempty"`
}
```

- `POST /api/runs` takes `from: {node, session}` in place of an input. `input` may still be given, and is `{{input}}`; without it `{{input}}` is empty. (As built this is `POST /api/runs/from`, with the node's label: §15.5.)
- The run begins with that node resting, bound to the session, and with the session's latest response, the one Send To shows, taken as the node's turn. The service reads it from the session and not from the page, whole where the hub keeps only its end. It goes along the node's edges as any turn does. The entry is sent nothing.
- What follows needs nothing new:
  - An edge that waits on a phrase holds the response and asks which it was, since the session was never asked for one.
  - A later handoff to the node is queued to its session, as to any resting node.
  - The session asks for the user only when stopped while the run runs, as the run's other sessions do.
- A bound node is judged by its session's harness and not its profile's: the rule on a message beginning with `/`, and what the harness must be able to tell.
- Refused when the run begins, each with its reason:
  - the session is not open, is at work or waiting, or cannot be replied to;
  - its harness's plugin is too old to tell how a turn ended;
  - it has no response;
  - it is a node of a run that is running;
  - the node is an end, or not of the workflow.
- The directory is the user's to pick, and the dialog offers the session's own.
- **Stop** stops a bound session that is at work when Slorp can, as any node's. A session in a terminal cannot be stopped from Slorp; the run stops, and the page says the session is still at work.

### 15.3 The page

- Send To's list of where to send gains a group, **Workflows**. With one picked, a second choice: **As Its Input**, or **As the Node …** for each node that has a session.
- As its input: Send opens the run's dialog with the drafted text as the input, the session's directory and its effort.
- As a node: the handoff choice goes away, since the node's own edges say what is sent. Send opens the run's dialog, which names the session and the node where the input would be.
- A bound node's card names its session and says it was the user's.

### 15.4 Phases

1. As its input, which is the page alone.
2. The run, the engine, the route and their tests.
3. As a node, on the page.
4. The smoke: a session started by hand, then a loop begun from it as its implementer, which the reviewer's findings come back to.

### 15.5 As built

- `workflow.BeginFrom` is beside `Begin`, which is unchanged. The bound node rests with nothing entered and no message, and its turn is handed on as any turn is.
- A node's record also says which harness its bound session is on (`agent`), since the rule on a message beginning with `/` is applied later with nothing seen.
- **A response that already ends with a phrase one of the node's edges waits on goes along that edge,** and is not held. One that ends with none is held as a missing phrase is, and Attention words it as though the session had been asked.
- **At work is told from how the session's turns ended, and not its status alone,** since a Claude Code session in the background reads `working` between turns. One that reads `working` is at work unless it has an end no earlier than when it was last told something.
- A session waiting on the user is refused as "The session is waiting on you."
- Whether a harness tells how a turn ends is asked through `Checker.UntoldEnds`, which answers with the sentence to refuse with. **It is answered of the session's own bridge, and not of the plugin installed.** Claude Code's plugin gives no version, so a Claude Code session passes once it has told how a turn of its ended, and until then is refused as "Slorp has not seen this session end a turn, so it cannot tell that it says how one ended. Let it finish a turn first." An OpenCode session passes on the version its bridge gave.
- A session that failed is not refused.
- The other nodes' profiles must be ready to start, and the bound node's need not be.
- A session counts as in a running run by its id, or by its job while a node knows only that. **A run holds a session it is starting from the checkpoint its launcher calls when the session's id is known, before the session can be seen,** and until the run has been saved with it; a save that fails is tried again at each pass. Claude Code's id is not known before its prompt is sent, so **a Claude Code session that a launch still unnamed had not seen listed when it began is held out of what the hub is given** until that launch has reported its job, or its command has exited naming none. The list itself is never held back. A session the adapter has handed over before is never held. A launch that names a session another node or launch already names is refused it: "The session its launcher named is another run's." **A run accepts the session its launch returned, and is saved naming it, before anything of the session is filed** (`hub.AcceptLaunch`), so a launch refused leaves the owning session's effort, role and permissions as they were. A start known only by its job fails where the roster lists that job as a session another node has. A paused or stopped run does not hold a session, and **lets go of one that is given to a later run**: its node forgets the session, so that it can never stop it or cancel anything of it, then or after the later run has ended. The new run and the older runs letting go are saved in one write, or none is.
- **One place decides whether a stopped run stops a session,** and only on seeing that the run's message reached it, that no end of the turn it began has been heard, and that Slorp has been hearing that session's ends since the message went. A status of `working` is never enough. A turn end the run has already kept settles it, whatever the hub has since forgotten, and the hub counts a session's ends as heard only since it last began keeping the session. A session's status, the time its ends have been heard since, and its ends are read at one moment (`Hub.Observe`). A session told something else since the run's message went is no longer the run's to stop: what it was told is the run's message only when it is one of the forms the session's agent hands the hub for that message, whole or as that agent cuts it (`hub.PromptsAs`, beside the one cutter `hub.PromptHead`). Nor is one whose bridge told a turn began since with no prompt (`Session.TurnUntold`); a turn's start also counts the session as at work (`Session.TurnAt`), and one heard before the session is listed is kept until it is.
- **At work, more exactly:** only a Claude Code session in the background is allowed to read `working` between turns; any other session that reads `working` is at work, an OpenCode one compacting included. An end is tied to the turn it closed where the bridge named it (`ClosedTurn`), so the end of one turn arriving after the next has begun does not make the session read as free. Where Slorp cannot tell, as after a restart, it does not stop, and the node says so: "left alone".
- A stop names the job the run kept for the node, whatever the hub lists then, and goes to the agent the node's profile starts on, so a node on the local model is stopped through Claude Code. The session cannot be a node of another run until it is seen gone or idle: "A run that was stopped is still stopping the session."
- **A run names each reply before it queues it,** and is saved with that name first, so Stop and a restart can always take it back. What came of every act is kept until the run is saved with it, and until then the session is refused to another run: "A run has not yet kept what came of what it last did with the session." A reply whose taking back could not be saved is tried again at each pass. On opening, before any bridge can claim, every reply a paused or stopped run sent that is still queued is taken back. No bridge is handed a reply a paused or stopped run sent (`Hub.Withhold`), from before the engine has opened and before the run is shown stopped. **The hub knows which run sent each reply and which run holds each session** (`Reply.FromRun`, `Hub.Hold`), and under its own lock neither moves a reply to a continuation another run holds nor hands it to that run's session. **A session is judged free and taken for a run in one act under the hub's lock** (`Hub.Take`), which the move of a reply to a continuation and a bridge's claim also take, and is let go where the run cannot be saved (`Hub.Release`). On opening, a reply kept without the run that sent it is given the run whose node names it (`Hub.Adopt`). A run with a reply still queued or claimed is not trimmed. A session such a reply may still reach, queued or claimed, wherever a continuation has moved it, is refused: "A message a run sent the session is not yet known to have reached it or been taken back."
- **A run is saved naming the session it is starting as soon as the launcher names it,** and a launch whose run cannot be saved goes no further. A paused run keeps a session it was starting: "A paused run was starting the session. Stop that run first." A start that comes back with a session and an unsure outcome keeps the session, and is not offered again; so does one whose launcher named its session or job and then failed, Claude Code's included, and the doubt is kept until the run is saved with it. A launch that failed before naming a session stays one to try again, as does one whose permissions could not be kept before its first prompt went (`hub.ErrNotDispatched`); a start tried again keeps nothing of the last one's doubt. The session an unsure launch returned is held for its run while what came of the launch is not yet kept. A session a launch has started is kept, and not started again, though the run cannot yet be saved accepting it; the save is tried again. A run with a start under way is not trimmed, and a launch whose run is gone is refused. A stopped run gives up on a start a minute after it returned with its session never listed, and the node reads "left alone"; the engine works out its next wake after everything it does, from the earliest due time no pass has begun at or after, so a due time already past brings a pass at once.
- A Claude Code roster read keeps a session's prompt, its reply, and what it is doing, each only where its bridge has told of that one since the read began: a turn's start tells the status, and the prompt where it carries one; its end tells the status and the reply, though the reply is the same as the last; an answered tool tells the status. A bridge heard from with no such event leaves the read's newer values to stand. A permission request posted since a read began outlasts that read, whatever its age. An idle kept from the end of a turn gives way to the read's status where the read shows a prompt told since that turn began and not that turn's own, so the end of one turn heard while a read of the next is under way does not leave the session free; it needs the bridge to have named the turn, and a prompt the same as the ended turn's keeps the idle until the next read.
- A job Claude Code names on a last line with no end is read once the command exits, whether it then failed or not.
- **A run is begun from a session at `POST /api/runs/from` alone,** which a Slorp without it answers 405, with `from: {node, session, label}`. The label is the node's as it was chosen, and is checked against the workflow the run begins with: "That node has changed since it was chosen." `POST /api/runs` refuses a body naming `from`. The page never falls back to it, and says "This Slorp is older than its page and needs restarting to begin a run from a session."
- A node the page makes has an id of `n` and sixteen hex characters drawn at random, so one deleted and made again, in any tab, is never the one a dialog was told to use. Ids already saved are kept.
- A response the hub keeps only the end of is read whole first. The run cannot finish while it is read, and Stop sends the node nothing.
- Whether the session is at work and what it last said are taken from one sight of it.
- A reply a bridge may have cut is kept as it was sent, and an answer an agent marked as cut is kept as marked, so that each is still known to be cut whatever space it begins or ends with.
- A run that is finished the moment it begins is trimmed, and told under Attention, as any that finishes.
- The refusals, in the order given: "The node is not one of the workflow's that has a session." / "The session is not open." / "The session is waiting on you." or "The session is at work." / "The session cannot be replied to from Slorp." / the sentence for not having seen a turn end, or "The session's plugin is too old to say how a turn ended." / "The session has no response." / "The session is a node of a run that is running."
- The smoke's `begun` scenario binds a Claude Code session. A bound OpenCode or Codex session, a response read whole, and the `/` rule for a bound node are shown by the Go tests alone.
- **The workflow smoke passes on `daaaa1c`,** all thirteen scenarios, `begun` on the new route included. On 2026-12-02 the pins were moved to OpenCode 2.4.3 and Codex 0.173.0, after Homebrew moved this machine to them, and every gate and smoke of both was run again on those versions and passed with no change to an adapter or the plugin. Codex 0.173.0 says a `thread/resume` asking for full history is deprecated; the adapter never asks for one, but the protocol gate's streaming section does.
- **The page:**
  - With a workflow picked, Send To's button reads **Continue…**, since it opens the run's dialog, as A New Session does.
  - The second choice is called **Send It**: As Its Input, or As the Node, for each node that is not an end.
  - As a node, nothing of the handoff is remembered for the session.
  - When a run begins from Send To, the page goes to the run.
  - A bound node's card reads "Your session", with its name, and the run's panel has a section for it that opens the session.
  - The line saying a stopped run's bound session is still at work goes by the session's status alone, so it can show for a moment after Slorp did stop it.
  - With no handoffs kept, the note offering to write one still shows when sending as a node, where no handoff is chosen.

### 15.6 Left for later

- A session for each node, picked at an ordinary start.
- Beginning from a response other than the latest.
- Saying in the check that a workflow begun this way uses `{{input}}`.
- **After Slorp restarts, an idle Claude Code session cannot be a node until one of its turns ends,** since how its turns ended is not kept across a restart. It is refused as at work where it reads `working` (§11.10), or as not yet seen to end a turn. Having Claude Code's plugin give its version, as OpenCode's does, would lift the second.
- **Windows that are still open:**
  - A Claude Code launch's job cannot be refused as a checkpoint can, so if saving it fails and Slorp restarts, the paused node names nothing while the session lives. Having the adapter choose the session's id before it runs the command would close this, and make holding sessions out unnecessary.
  - Stop decides from one sight of a session and stops it a moment later, so a turn that ends in between has its idle session stopped.
  - What holds a stopped session back from another run is kept in memory alone, so a restart before the session is seen gone lifts it.
  - A job the run kept can go stale where the session was resumed under another, and the stop then reaches nothing.
  - Where a stop could not be confirmed and the session reads `working` for good, the hold never lifts.
  - A node saved before a run kept its job is stopped by what the hub lists then, and its start's minute is counted from when its message went.
  - A reply a bridge claimed and never said it sent or dropped keeps its session refused until the session closes. Only queued replies are taken back on opening.
  - A reply's taking back is tried again only at a pass, so with nothing happening it waits.
  - A launch refused a session another run holds, or whose run could not be saved accepting it, leaves whatever it did start with no run naming it, and unfiled.
  - A turn typed by hand with the very words of the run's message is taken as the run's, and a session that gives no time for its prompt is not protected by the later-prompt rule.
  - Two prompts alike in their first 8,000 runes are one once cut, so a prompt the transcript holds cut can still be taken for a longer message of a run's with the same head. OpenCode's cut is mirrored in Go and not shared with its plugin.
  - An end that names no turn, and one filed late or by a snapshot, still closes the turn by when it was heard.
  - A reply not moved because the continuation is another run's stays queued on the closed session, and its run cannot be trimmed.
  - A running run's reply that a continuation moved is still delivered to the new session.
  - A node's id is unlikely to come again, and nothing at the service refuses one that does.
  - A Codex launch that refuses its first prompt after its thread is listed is kept as unsure, and is not offered again.
  - A session someone opens by hand while a Claude Code launch is unnamed is hidden for as long. A launch that names no job holds for about twenty seconds at most; one that names its job holds until the run is saved with it, which nothing bounds.
  - While a session is held out, what its bridge reports is dropped.
  - A Claude Code command stopped at its time limit before naming a job is a plain failure, though a session may have started.
  - The roster's keeping of a bridge's newer prompt and reply takes Claude Code to write its transcript before it runs the hook. That was not checked against the real command. A session's status and counts are not kept the same way.
  - Runs passed over by the trim for a result not yet saved stay above the limit until another run ends.

## 16. The canvas: zoom, pan and arrange

Designed with Jeff on 2026-12-01. The canvas was 1800 by 1100 at one size, with native scrolling and nothing that placed nodes but the user.

### 16.1 Decided

- The canvas stays a fixed size, and grows to **4000 by 2400**. An edge's label can be 380 wide, so 1800 held about three columns.
- **Zoom** by buttons, and by pinch or scroll with ⌘ or Ctrl held.
- **Dragging empty canvas pans.** A click there still clears the selection.
- **Arrange** places every node, when pressed and never on its own, and can be undone.

### 16.2 Zoom and pan

- A workflow's zoom is the browser's to remember, for each workflow, and is not part of the workflow. A run is shown at its workflow's. A workflow never zoomed opens at 100%, scrolled as today.
- Steps from 25% to 150%. Everything on the canvas scales together, text included.
- The buttons sit in a corner of the canvas's pane and do not scroll with it: out, the percentage (which returns to 100%), in, and **Fit**.
- **Fit** shows every card and label with a margin, at no more than 100%.
- A pinch or a scroll with the key held zooms about the pointer, so what is under it stays under it. The buttons zoom about the middle of the pane.
- Positions stay in the canvas's own units at every zoom: a card dragged at 50% stays under the pointer and is saved where it was dropped.
- Zoom and pan work on a run's canvas. Nothing else there changes.

### 16.3 Arrange

- Left to right from the entry. A node's column is the longest way to it from the entry, with the edges that close a loop set aside.
- Within a column, nodes are ordered to cross fewer edges, and otherwise keep the order they had top to bottom.
- A column is as far from the last as the widest label between them needs. A row leaves room for a node's loops on itself.
- Nodes the entry does not lead to go in a row below.
- When the columns do not fit the canvas their gaps tighten. When they still do not fit, nothing moves and a toast says so.
- It is one change and one save. The toast offers **Undo**, which puts every node back where it was. The canvas then fits the result.
- Not offered on a run, or with fewer than two nodes.

### 16.4 Testing

- The canvas tests there are pass at 100% with the new size in place of the old.
- New in the browser:
  - a drag at 50% and at 150% keeps the card under the pointer and saves canvas units;
  - a pinch keeps the point under the pointer;
  - Fit shows every card;
  - a drag of empty canvas scrolls and does not clear the selection, and a click does;
  - Arrange on both example workflows leaves no card over another and no label over a card, with the entry leftmost;
  - Undo puts every node back;
  - a run's canvas zooms and pans and saves nothing.

### 16.5 As built

- **Zoom goes down to 20%,** not 25%, so that Fit can show the widest arrangement in a window 1500 wide. In a narrower window it may not.
- The canvas is scaled inside a wrapper of its scaled size, so the scroll bars are native. The pane can be scrolled 64 pixels past the canvas's bottom, at every zoom, so that the buttons never cover a card in the corner.
- The buttons step through 20, 25, 33, 50, 67, 75, 100, 125 and 150%. A pinch and Fit take any whole percent between.
- Zooming on a run changes its workflow's remembered zoom.
- Safari's pinch, which is its own kind of event, is handled, and was tried only with events made up in the tests. Touch is left to scroll natively.
- A pan starts on anything that is not a card or a label, an edge's curve included, and works on a run. The click that ends a pan is not heard, so the selection stays.
- Fit measures the cards and labels as drawn and leaves 56 pixels round them. A card at the canvas's edge gets no margin, since there is nothing to scroll to.
- A run's canvas sits 16 pixels higher than it did, a stray margin having been removed.
- **Arrange:**
  - An edge that passes over a column holds a place in it, level with the edge, and the column moves for that. Without it a "start over" edge laid its label on the card between.
  - Rows tighten to fit as columns do.
  - Nodes the entry does not lead to keep their order left to right, but for each being followed by the first later one it is joined to. One still joined to a card that is not beside it is set lower, so that the label between them is over no card.
  - **Arranging what is arranged moves nothing and saves nothing.** A place held for an edge that passes over a column takes nothing from where the nodes are but the order they had top to bottom; the orders are tried from three starts and fed back until one stays as it is, or, where they go round, the one with the fewest crossings is taken.
  - An arrangement that changes nothing says "The nodes are arranged already" and saves nothing.
  - Undo puts back positions alone, so a rename made in between survives. It does not fit the canvas again.
- **Arrange looks at what it would draw.** It works out the labels of the layout it has made and moves any card a label is over just clear of it, up or down, keeping each column's order, until none is. Where moving a card down leads nowhere it goes back and moves it up. Where moving only the cards labels are over finds nothing, it also tries moving the card at either end of the label's edge. After Arrange no label is over a card and no card over another, for every edge. **"The nodes do not fit the canvas" is said only where the layout is larger than the canvas at its tightest,** before any label is looked at. Where the layout fits and no way of clearing the labels was found within the bounded search, it says "Slorp could not find an arrangement that keeps every label clear of the cards, and left the nodes where they were". A handful of tangles built to be hard still get that sentence; none in some 43,000 made at random did.
- **Not guaranteed:** a label over another label, and an edge's curve passing under a card.
- A pinch made of steps too small to show adds up, and keeps the point it began on under the pointer. That point is one pinch's alone: it ends when the pinch goes quiet for a quarter of a second, the pointer moves, the pane is scrolled, a button is pressed, or Fit is. Each press of a button zooms about the middle of the pane as it is then.
- Not tried: a real trackpad pinch, Safari, and scroll bars that take room.

### 16.6 Left for later

- A canvas that grows with what is on it.
- Scrolling on its own when a drag nears the edge.
- Arranging top to bottom.
