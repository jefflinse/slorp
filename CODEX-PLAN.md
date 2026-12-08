# Codex support for Slorp — implementation plan

Status: implemented. Phase 0 is closed: both native gates pass on `codex-cli 0.172.0` on macOS, against Slorp at `1c7f22a`, and `fixture-check.py` covers the gates' cleanup. Phases 1 to 5 are built: `internal/codex`, the hub, server and page changes, Go tests against a fake app server, browser tests, and `slorp-smoke.py`, which runs Slorp against a real daemon in an isolated home. Where the build departs from this plan: the prompt flags are opt-out (`NoDismiss`, `NoDenyNote`, `NoDeny`, `DenyLabel`) so the bridge's prompts keep today's behaviour unchanged; the page reads whether Codex's app server is running from the live `plugins.codex.running` rather than a capability; the initial release left Codex questions to the terminal (U4). The December follow-ups below cover the subsequent work.

Every claim about Codex below is marked **[verified]** (I ran it against the real CLI on this machine), **[schema]** (read from `codex app-server generate-json-schema`, not exercised), or **[unverified]** (inferred, or from docs/third parties). A claim marked **[gate]** is asserted by one of the Phase 0 gates on every run. Unverified items are collected in §9.

## Follow-up priorities for terminal users (2026-12-07)

The team's primary client is the interactive terminal. The native gates and Slorp smoke were rerun on macOS with Codex 0.173.0 on December 2. The proposed order below builds on that baseline.

1. **Answer Plan-mode questions from Slorp (U4).** Start in the real terminal, enter Plan mode there, and capture a question and the answer the model receives. Exercise a question with multiple prompts, a terminal answer while Slorp has the question open, and a reconnect while an answer is pending. Use the observed protocol to decide which question forms Slorp can answer. The acceptance check is that either client can answer once, the other clears the question, and the turn continues with the intended answers.
2. **Show the reason a turn failed.** The session currently shows “Codex reported a system error.” Exercise a failed terminal turn with the loopback model, show Codex's error for that turn when available, and check that it clears when a later turn succeeds. Keep the generic message for failures without details.
3. **Check the team's managed CLI configuration (U13, U20).** Confirm a plain terminal session appears in Slorp. Compare its effective sandbox and approval reviewer with a Slorp Start and Reopen in the same directory, including what happens when a managed requirement restricts the requested choice. If Linux is a regular terminal environment, run the existing native gates there in this batch (U23).

Revisit desktop and IDE discovery (U6) or a hooks bridge (§8) if a client the team relies on runs outside the shared daemon.

### Development plans

**1. Plan-mode questions**

- Extend the isolated Codex terminal fixture to produce a real Plan-mode question. Record how question IDs, choices, free text and multiple questions map to a reply. Exercise an answer from a second client, a terminal answer first and resubscription with a question pending.
- Map the verified forms through the existing Slorp question UI, hub decision and Codex request queue. Preserve question identity and validate all answers before delivery. Keep unsupported forms in the terminal.
- Verify the protocol against the pinned CLI, the request lifecycle against the adapter and the form through the page. Acceptance is one complete answer reaching the turn and the question clearing on both clients.

**2. Failed-turn details**

- Trace the terminal's failed turn from the loopback model through the turn and thread status events to the session card. Prefer the failed turn's own message when present, with the current generic text as fallback.
- Cover both event orderings, a failure without a message and a later successful turn. Verify that a stale error cannot override the next turn and that workflow outcome classification is preserved.

**3. Managed terminal configuration**

- Reuse the isolated policy tests to check a representative supported managed restriction if the CLI provides an isolated way to supply it. Compare effective policy, reviewer and sandbox on terminal creation, Slorp Start and Reopen. Check the outcome when a requested setting conflicts with a requirement.
- Provide a short work-machine acceptance procedure covering discovery of a plain terminal, effective settings on Start and Reopen, and a restricted choice. Record what is proven by fixtures and what requires the actual deployment. Include the existing Linux gate commands for teams using Linux.

### Implementation results

- Plan-mode questions use the existing Slorp answer form and permission setting. The adapter pairs each selection with Codex's question ID, including when two questions have the same display text. The native question gate, browser tests and Slorp smoke cover the path from a terminal question to the model's answer.
- Failed sessions use the most recent failed turn's message. A client joining after failure reads one summary turn to recover it. The terminal smoke checks that the session shows the reason and that a later success clears it.
- The macOS daemon smoke on 0.173.0 checks both a plain terminal and a session started with no overrides. In the test directory, the terminal used workspace-write with granular approvals, and Start used read-only with on-request approvals. Both used the user as reviewer and retained their respective values on Reopen in this configuration. Company-managed settings and Linux remain deployment checks. See [the work-machine procedure](integrations/codex/README.md#managed-work-machine-acceptance).

## Phase 0 results

The two gates are in `integrations/codex/`: `protocol-gate.py` (0a) and `daemon-smoke.py` (0b). Both run Codex in an isolated home against a loopback model, with no account and no paid call, and both pass repeatedly. The frames 0a records are in `internal/codex/testdata/protocol-0.172.0.jsonl` (109 frames, 63 shapes). Everything below is **[gate]** unless marked.

Two reviews of the gates found faults in their cleanup and places where a passing check proved less than this section said. All are fixed, and the claims below are worded to what the gates now assert. Cleanup acts only on what is shown to be a run's own: terminals it spawned, by process group; a daemon stopped through its own isolated home; processes whose executable, named by an absolute path, is a file inside the run's directory; and socket files that did not exist when the run began, compared by normalized path and by inode. `daemon-smoke.py --self-test` checks both that a failed run leaves nothing and that cleanup refuses a socket that was there first. The comparison of launch policy had only looked at the sandbox's type and whether approval was `never`; it now compares whole objects, and that turned up a difference the looser check had hidden (the permission profile, below).

What the gates found that changes the plan:

| Finding | What it changes | Where |
|---|---|---|
| Another client cannot subscribe to, or page, a thread before its first turn: `thread/resume` fails "no rollout found", `thread/turns/list` "not materialized yet". It can be read, and `turn/start` from an unsubscribed client works | A fresh session is listed from its broadcast and a read alone. A reply to it needs no subscription. Those two errors mean "not yet", not failure | §4.4 |
| Approval requests carry `availableDecisions`, an experimental field sent to clients that did not ask for experimental fields. For a plain command it lists accept, the amendment, and **cancel — not decline**. `decline` is honoured all the same | D6, decided: Deny follows the offered decisions, `decline` when offered and otherwise `cancel` as "Deny and stop the turn". And the "unknown field means terminal-only" rule would have made every command terminal-only | §4.7, D6 |
| A file change's diff is on its `fileChange` item's `item/started`, which precedes the approval request; the request carries none (U8) | Answerable when Slorp was subscribed as the item started. A replayed request whose item Slorp never saw needs a read to find it | §4.7 |
| A goal echo is broadcast to **every** client, subscribed or not, whenever any client calls `thread/resume`; a client's own echo always follows its own response (U22) | Reopen can tell a competing resume: a goal echo ahead of its own response is someone else's. Slorp also sees a terminal attach to a session | §4.9 |
| The server sends messages above 16 MiB as fragments: an 18 MB response arrived whole. The 16 MiB figure is a frame size, not a cap. A command's output is whole on its live event (200 KB seen) and cut near 64 KiB when read back | There is no server-side limit to lean on. Catch-up pages items instead of reading whole turns, and the client never fails a connection over one message's size | §4.2, §4.5 |
| A plain terminal sets a policy of its own on its session (a granular approval object, workspace-write even in a directory not marked trusted). `thread/start` with no overrides takes the configuration's defaults: there, `on-request`, reviewed by the user, read-only with no network. A write in the directory from that thread did not happen and asked for nothing | "The same as the terminal" is the wrong description, and the two policies are not of a kind that can be ranked whole. What the gate establishes is the restriction itself: a session started from the page in a directory Codex does not trust cannot write or use the network without a person saying so | §4.9, U20 |
| The terminal's handshake lands about 0.2 s after the daemon's socket appears. A client that connects at once names the daemon (2 runs of 2); at 0.25 s and later the terminal had (5 of 5) | D1's delay is measured, not guessed: five seconds is a wide margin on this machine | D1 |
| A subagent's task prompt is `collabAgentToolCall.prompt` (U3); its usage is **not** in its parent's total (U2); it has no `thread/started` and sits in the loaded list with `parentThreadId` | Session usage is the root's plus each descendant's. Report prompts have a source | §4.8 |
| A compaction is a turn of its own: `contextCompaction` in the full view, and a turn with **no items** in the summary view (U7) | History must expect empty turns, and read a compaction's marker from the full view | §4.10 |
| `request_user_input` is refused with "unavailable in Default mode" | Questions exist only in Plan mode. Not exercised; they stay terminal-only (U4) | §4.7 |

Settled as the plan assumed, and now asserted on every run:

- **U1.** Subscribing and unsubscribing leave a thread's goal exactly as it was. **U14.** The terminal draws nothing when another client subscribes.
- **U9.** A turn that reaches an approval **after** its last subscriber has gone — the model's response held back until the unsubscribe was done — raises the request anyway, waits, stays loaded past the unload delay, and offers the request to whoever subscribes next. So does a request already made when its subscriber leaves. This is the case that matters when Slorp exits mid-turn. **U17.** A replayed request has the same id and the same params.
- **U11.** A thread is saved by its first turn and not before; unloaded without one, it is gone.
- **U15.** `turn/start` while an approval is pending joins the turn and leaves the request pending.
- **U18.** A resume that loads a thread broadcasts a status change, not `thread/started`, and replays usage to the client that loaded it.
- **U10.** `daemon stop` and `daemon restart` end a client's connection as end of stream, with no close frame; the socket path is the same afterwards; the replacement has nothing loaded; a terminal stays up, "Reconnecting to server".
- **U16.** A managed daemon belongs to one Codex home. Gate 0b runs its own, and checks at the end that the real one was not touched.
- `thread/unsubscribe` tells a client whether it holds a thread. Client message ids round-trip; the terminal gives its own prompts ids of its own. A prompt that joined a turn is read back with its own time in the full view and is absent from the summary. `thread/items/list` pages newest first, an item at a time. First answer wins; `serverRequest/resolved` names no winner. `daemon start` and `daemon version` are not clients. Plain `codex resume <id>` attaches to a turn a headless client started and is still running. `thread_unload_delay_secs` is a real setting, which the gates use to run in seconds.
- **U20, for the cases tried.** Against a `--remote` terminal's session in the same directory, `thread/start` had the identical approval policy, reviewer and whole sandbox object (type, writable roots, network access and the rest) under seven configurations. One field differs, and the gate asserts its expected value case by case: the terminal's session never names a permission profile, and Slorp's names the built-in one for its sandbox (`:read-only`, `:workspace`) in the three cases where the configuration sets no sandbox, and none in the four where it does. The cases include a user configuration of `never` with no sandbox, which Slorp's launch inherits as the terminal does, and a project configuration asking for no sandbox, which neither honours in a directory not marked trusted. 0.172.0 no longer accepts `approval_policy = "untrusted"` or `profile =`; an approval policy is `on-request`, `never`, or a granular object.

Carried forward from the review of draft 4, and now in the design:

| Review point | Outcome | Where |
|---|---|---|
| A large transcript could put every session into a reconnect loop | Catch-up reads page `thread/items/list` and stop when they have what they need; a message over the client's limit is drained and dropped without closing the connection, and that read is not repeated | §4.2, §4.5 |
| Roster reconciliation needs a progress guarantee | Only lifecycle and metadata events invalidate a metadata read, not a turn's traffic; the barrier lifts on the scan's own reads; re-reads are one at a time per thread | §4.2 |
| Releasing ownership does not prove the subscription was released | The release clock starts only when the daemon confirms Slorp no longer holds the thread, or the connection closes; an unanswered unsubscribe replaces the connection | §4.9 |
| The accepted Reopen race is not limited to an idle terminal | Reworded, and narrowed by the goal-echo check. The late case is stated and tested | §4.9 |

---

## 1. Summary

Codex can be integrated **without a plugin**. Since the terminal UI moved onto a shared background app server ("the daemon"), every interactive `codex` session on the machine lives in one process that speaks a documented JSON-RPC protocol over a Unix socket and accepts any number of clients. Slorp becomes one more client of that daemon, sitting beside the user's terminals.

Verified live against a session open in a real terminal:

| Capability | How | Result |
|---|---|---|
| Discover sessions | `thread/loaded/list`, plus `thread/started` / `thread/status/changed` / `thread/name/updated` / `thread/closed` broadcast to every client | **[verified]** an unsubscribed client sees a terminal's session start, work, idle, get titled and close |
| Read the transcript | `thread/read`, `thread/turns/list` | **[verified]** including for closed (unloaded) threads, without loading them |
| Follow a turn live | `thread/resume` subscribes; then `turn/started`, `item/started`, `item/completed`, `turn/completed` | **[verified]** |
| Reply as the user | `turn/start` from Slorp | **[verified]** the terminal shows it as the user's own prompt and the answer under it |
| Answer a permission prompt | server request `item/commandExecution/requestApproval` is sent to every subscriber; first response wins; others get `serverRequest/resolved` | **[verified]** declined from the second client; terminal's dialog cleared; command did not run |
| Recover a pending prompt after restart | pending requests replay to a client that subscribes later | **[verified]** |
| Tokens, context window | `thread/tokenUsage/updated` (`total`, `last`, `modelContextWindow`) | **[verified]** |
| Account usage limits | `account/rateLimits/read`, `account/rateLimits/updated` | **[verified]** works with no session open |
| Start a session | `thread/start` + `turn/start` on the daemon | **[verified]** |
| Open a Slorp-started session in a terminal | `codex resume <id>` attaches to the live thread | **[verified]** terminal then follows prompts sent from Slorp |
| Stop | `turn/interrupt` | **[verified]** |
| Subagents | parent's subscriber receives `subAgentActivity` items and the child thread's turn/item events | **[verified]** |
| Launch choices | `model/list` → models with `supportedReasoningEfforts` | **[verified]** |

The plan is a third adapter, `internal/codex`, that is neither Claude's shape (roster CLI + transcript tailing + plugin bridge) nor OpenCode's (plugin bridge + private runtimes). It is an **in-process protocol client** that drives the hub directly. There is no `integrations/codex` plugin, no install step, and nothing for the `/api/bridge/*` routes to do.

What is different from the other two adapters, and where most of this draft's design effort goes: Slorp does not own these sessions and is not their only client. A terminal can answer the same prompt, start a thread at the same moment, or hold a session Slorp has let go of. §4 is organised around that.

The one coverage gap: sessions that do not run on the daemon (`codex --no-daemon`, `codex exec`, probably the IDE extension) are invisible. §8.

---

## 2. What Codex is, as found

### 2.1 Processes and transport

- `codex` (TUI) connects to a shared daemon by default and auto-starts it **[verified]**. The daemon is `codex app-server --listen unix:// --managed-daemon`, installed under `$CODEX_HOME/packages/app-server-daemon/` on first use.
- Control socket: `$CODEX_HOME/app-server-control/app-server-control.sock` (a symlink into `/tmp/codex-daemon-<uid>/`). Directory mode is `0700`; there is no other authentication on the socket **[verified]**. `codex app-server daemon version` prints `socketPath`, `cliVersion`, `appServerVersion` as JSON.
- Wire format on the socket: **WebSocket over the Unix socket** (HTTP/1.1 upgrade, one JSON-RPC message per text frame, `"jsonrpc"` omitted). The server advertises `x-codex-websocket-max-unfragmented-message-bytes: 16777216` **[verified]**. `codex app-server proxy` forwards raw bytes, so it does not remove the need to speak WebSocket.
- `codex app-server` with no flags speaks the same protocol as newline-delimited JSON on stdio, with no daemon involved **[verified]**. Useful for read-only calls when no daemon is running.
- Handshake: `initialize {clientInfo:{name,title,version}, capabilities}` → response with `userAgent`, `codexHome`; then an `initialized` notification.
- Everything this plan uses works **without** the `experimentalApi` capability **[verified]** except listing children by `parentThreadId`, which is refused without it. Slorp does not declare it, nor `requiredHumanApproval`.

### 2.2 Threads

A session is a *thread*; its id is a UUIDv7 and is what `codex resume <id>` takes. `Thread` carries `id`, `name` (title), `preview` (first user message), `cwd`, `model`, `reasoningEffort`, `gitInfo{branch,sha,originUrl}`, `createdAt`/`updatedAt` (seconds), `status`, `ephemeral`, `parentThreadId`, `source`, `threadSource`, `path` (rollout file, marked unstable), `cliVersion`.

- `status` is `notLoaded | idle | systemError | active{activeFlags:[waitingOnApproval|waitingOnUserInput]}`.
- `thread/loaded/list` returns ids only, and includes helper threads. Titling runs in a short-lived **ephemeral** thread with `threadSource:"thread_title"`, and subagents are threads with `parentThreadId` set. Both must be filtered from the session list **[verified]**.
- `source` is `"vscode"` for every daemon thread, a terminal's included **[verified]**. It must not be used to filter.
- Lifetime: a thread stays loaded while any client is subscribed to it. Sixty seconds after the last subscriber leaves, the daemon unloads it and broadcasts `thread/status/changed{notLoaded}` and `thread/closed` to all clients **[verified]** (`thread_unload_delay_secs`, default 60). A thread with a turn in progress does not unload, subscribers or not **[gate]**.
- A terminal quitting produces **no notification** to other clients **[verified]**. There is no call that reports who else is subscribed.
- `thread/resume` on a loaded thread subscribes without changing it, and echoes goal state to all subscribers **[verified]**; on an unloaded one it loads it from disk.
- `thread/unsubscribe` answers `unsubscribed | notSubscribed | notLoaded`. For a thread the caller is not subscribed to it answers `notSubscribed` and changes nothing; for one the caller started and never explicitly subscribed to, `unsubscribed` **[verified]**. A closing connection takes its subscriptions with it.
- The client that calls `thread/start` is subscribed to the new thread, and also receives the `thread/started` broadcast. In both runs I recorded, the response came before the broadcast; nothing promises that order.
- A thread with no turn is not written to disk and is not in `thread/list`. Once unloaded it is gone: `thread/read` fails with "thread not loaded" **[verified]**.

### 2.3 Turns and items

- `turn/start {threadId, input:[{type:"text",text}], effort?, model?, clientUserMessageId?}` starts a turn. Called while a turn is already running it **steers that turn**: it returns the running turn's id and the text is injected mid-turn **[verified]**. The server decides which, so there is no check-then-send race for Slorp to lose.
- `clientUserMessageId` is returned as `clientId` on the resulting `userMessage` item, live and in history, for a first prompt and for a steer **[verified]**.
- `turn/interrupt {threadId, turnId}` ends the turn as `interrupted` **[verified]**, for every client attached to the thread. A shell command the turn had started was left running as a "background terminal"; cleaning those is an experimental call.
- Items in a turn: `userMessage`, `agentMessage` (with `phase`: `commentary` or `final_answer`), `reasoning`, `commandExecution`, `fileChange`, `mcpToolCall`, `webSearch`, `plan`, `contextCompaction`, `collabAgentToolCall`, `subAgentActivity`, and others. Every item has an `id`. Items carry nullable `startedAtMs`/`completedAtMs`, present live, in both views of `thread/turns/list`, in `thread/items/list` entries and in `thread/read` **[verified]**.
- `thread/turns/list {itemsView}`: `full` has every item, including a steered `userMessage`; `summary` has the first prompt and the final answer only **[verified]**.
- `turn/completed` carries the turn's `status` (`completed|interrupted|failed`), `error`, and the final `agentMessage`.
- `thread/tokenUsage/updated` is **not** replayed on subscribe **[verified]**.

### 2.4 Server requests (prompts)

| Request | Params that matter **[schema]** | Decisions |
|---|---|---|
| `item/commandExecution/requestApproval` | `kind` (`command`, `writeStdin`, `humanCommand`; absent means `command`), `command`, `cwd`, `reason`, `approvalId` (non-null when several callbacks share one `itemId`), `networkApprovalContext{host,protocol}`, `proposedExecpolicyAmendment`, `proposedNetworkPolicyAmendments` | `accept`, `acceptForSession`, amendments, `decline`, `cancel` |
| `item/fileChange/requestApproval` | `itemId`, `reason`, `grantRoot` ("allow writes under this root for the remainder of the session", marked unstable) | `accept`, `acceptForSession`, `decline`, `cancel` |
| `item/permissions/requestApproval` | a permission profile, scope `turn` or `session` | grant or not |
| `item/tool/requestUserInput` | `questions[{id, header, question, options[{label,description}], isOther, isSecret}]`, `isBlocking` | `{answers:{<id>:{answers:[...]}}}` |
| `mcpServer/elicitation/request` | a form | form values |

A command approval also carries `availableDecisions`, "the decisions the client may present", though the field is marked experimental and Slorp does not ask for experimental fields **[gate]**. A request goes to every subscriber; the first response decides it; the rest receive `serverRequest/resolved {threadId, requestId}`, which names the request and **not** who answered or how. Requests still pending replay to a client that subscribes later, under the same id. Command and file-change approvals are exercised by the gate; the rest are **[schema]**.

### 2.5 An identity quirk that matters

The **first** client to `initialize` after the daemon starts names the whole process. With a terminal first, every client's `userAgent` begins `codex-tui/0.172.0` and threads record `originator:"codex-tui"`. With my probe first, the terminal's own threads were recorded as `originator:"slorp-probe"` and the user agent sent to OpenAI began `slorp-probe/…` **[verified]**. `codex app-server daemon start` and `daemon version` do not count as clients; any ordinary CLI client command does. Upstream's README says `clientInfo.name` identifies the client in OpenAI's compliance logs **[unverified, from memory of upstream docs]**. A client learns the daemon's name only from its own `initialize` response, by which time it has given its own if it was first; I found no way to ask without connecting. See D1.

### 2.6 Other surfaces, and why they are not the plan

- **Hooks** (`hooks.json`; events `sessionStart`, `userPromptSubmit`, `preToolUse`, `permissionRequest`, `postToolUse`, `stop`, `subagentStart/Stop`, `preCompact`, …) **[schema + docs]**. A `permissionRequest` hook can return allow/deny. Hooks cannot deliver a reply, every hook must be trusted by hand in `/hooks` and re-trusted when it changes, and they would be a second, weaker channel beside one that already does everything. Their one advantage is that they fire in sessions off the daemon (§8).
- **Plugins** can bundle hooks, skills and MCP servers; same limits as hooks.
- **`codex queue --thread --message`** uses the experimental `thread/queue/add`; `turn/start` is stable and does the job.
- **Rollout files** (`$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl`) are an internal format. Used only for the usage bootstrap in §4.5.
- **`notify`** is a single user-level command, already taken on this machine by Codex's own computer-use client.

---

## 3. Gaps against the Claude Code and OpenCode integrations

| Slorp feature | Claude Code | OpenCode | Codex (this plan) |
|---|---|---|---|
| Sessions listed without any setup | yes, via `claude agents --json` | no, plugin required | **yes** for daemon sessions; none for `--no-daemon` / `exec` / IDE |
| Plugin to install and update | yes | yes (embedded) | **none** |
| Status, title, cwd, model, reasoning | yes | yes | yes |
| Branch | transcript | bridge | `gitInfo.branch`, captured at thread creation; may go stale |
| A turn as it happens | yes | yes | yes, while subscribed; catch-up read otherwise |
| Reply from the page | yes; arrives when idle | yes | yes. A reply sent mid-turn **joins the running turn**; the reply box says so (§4.6) |
| Allow / deny a permission prompt | yes | yes | plain command approvals, and file changes whose diff Slorp holds. Everything else is shown and answered in the terminal (§4.7). Never "always". Denying a command may end the turn (D6) |
| Tell it why when denying | yes | yes | **no** in this version (§4.7) |
| Several prompts at once | n/a | n/a | queued, shown one at a time |
| Structured questions | shown; answered in terminal for plan approval | yes, with Dismiss | Plan-mode choice questions can be answered in Slorp or the terminal (U4) |
| Tokens and context | yes | yes | yes; none for a session first seen idle until it works again, unless bootstrapped from the rollout |
| Estimated cost | yes | yes | **no** — Codex reports none |
| Usage limits | via plugin | per-provider collector | yes, account-wide, read directly |
| Compaction markers | yes | yes | `contextCompaction` item; auto vs manual not reported |
| Fill in earlier history / Load more | open sessions | open sessions | yes; one exchange per turn, so a prompt that joined a running turn is folded into that turn (§4.10) |
| Copy a long response in full | yes | yes | yes |
| Subagents: live status | yes | yes | yes |
| Subagents: task prompt and report | yes | yes | yes |
| Start from Slorp | yes | yes | yes; prompt required; needs the daemon running, or an explicit choice to start it (D2). Read-only in a directory Codex does not trust |
| Launch options | fixed lists | per-directory catalog | models + reasoning efforts from `model/list` |
| Local model | yes | no | no (deferred; Codex has `--oss`) |
| Stop | ends the job | ends the runtime | **interrupts the turn and releases the session**; a terminal attached to it keeps it (§4.9) |
| Reopen a closed session | yes | yes | yes, once Codex has unloaded it: up to about a minute after a Stop (§4.9) |
| Resume command / open in terminal | yes | yes | yes — and attaching a terminal to a *running* Slorp-started session works |
| Survives Slorp restart | background jobs do | managed runtimes do not | a running turn finishes; the session lapses to closed about a minute later unless a terminal has it |
| One conversation across clear/handoff | lineage | same id | same id; forks are new sessions |

---

## 4. Design

### 4.1 Shape, ordering and ownership

```
main.go ──► codex.Adapter ──► conn (WebSocket over unix socket) ──► Codex daemon ◄── user's terminals
                │
                └──► hub.Hub   (Apply, Left, Ask/Await/Done, Claim/Ack, OpenManaged/CloseManaged,
                                SetLimits, UpsertSubagent, SetPlugin)
```

`codex.Adapter` implements `server.Launcher`, plus the optional `launchCatalog`, `resumeCommander` and `attachCommander`, and supplies a `server.History`. It does **not** implement `server.PluginManager` or `server.Delegates`, and `"codex"` is **not** added to the bridge's `agents` map.

**One loop, wire order.** One goroutine owns all adapter state. The reader goroutine hands it *every* inbound frame — responses, notifications and server requests alike — in the order the daemon sent them. A response is matched to its call inside the loop, and the call's continuation runs there, before the next frame is looked at. So the adapter's view of "which came first" is the daemon's. The loop's other inputs are a `hub.Subscribe()` tick, timers, and commands from HTTP handlers, which post a command and wait for its outcome.

**Only the loop writes.** Every hub mutation the adapter makes — `Apply`, `Left`, `Ask`, `Done`, `Claim`, `Ack`, `CheckpointLaunch`, `OpenManaged`, `ReportLaunchJob`, `FenceManaged`, `CloseManaged`, `UpsertSubagent` — is called by the loop goroutine itself, at the moment it decides to. These are in-memory changes and small local writes, the same calls the HTTP handlers make inline today; what the loop never does is wait on the daemon or on the user. Goroutines exist only to **compute or wait** — a catch-up read, the rollout tail, `hub.Await`, a call's timeout — and they post what they found. Draft 2 let goroutines call the hub and checked their results on return, which discards a stale result but not the stale write that produced it. With every write in the loop, a write and the ownership check that allows it are one step: no `Apply` can land after `CloseManaged`, because both are the same goroutine doing one thing at a time.

**Stale results.** Every connection has a generation, and every thread record has an epoch. The epoch changes only when the thread's ownership or lifetime does: when it is admitted, reserved, taken as managed, released, or closed. A routine refresh leaves it alone, because a decision the user is still making on the page has to survive a 30-second roster. Each posted result carries the pair it was computed under, and the loop drops one that no longer matches before acting on it. A read answered after `thread/closed`, or by a previous connection, cannot bring a card back.

**One operation per thread.** Each thread record has one operation slot. A Start, a Reopen, a reply delivery and a Stop each hold it from their first request to the daemon to the outcome of their last, and a second operation on the same thread waits for it. Every call has a timeout, so the wait is bounded. A launch holds the slot **through the outcome of its first `turn/start`**, so Stop cannot release a session in the window between Slorp taking ownership and the prompt being sent.

**Ownership.** The loop keeps one record per thread id, in exactly one state. It is the only place that decides who a thread belongs to.

| State | Meaning | Hub writes |
|---|---|---|
| `candidate` | first heard of while a Slorp `thread/start` is unaccounted for | none; held |
| `reserved` | a Start or Reopen owns this id and has not finished | only that operation's |
| `managed` | `OpenManaged` succeeded; Slorp started or reopened it | `Apply` and the rest |
| `observed` | someone else's session, on show | `Apply` and the rest |
| `releasing` | Stop is under way | only the release's own |
| `released` | Slorp let go of it; see §4.9 for when this ends | none |
| `child` / `helper` | a subagent's thread, or an ephemeral one | none of its own; children feed their root |

`hub.Apply` creates a session when none exists, so one stray `Apply` for a thread in any state but `observed` or `managed` would resurrect it as an unmanaged session, and the hub cannot catch that. The table, consulted in the same step as the write, is what prevents it.

### 4.2 Connection

- Socket path: `$CODEX_HOME` or `~/.codex`, then `app-server-control/app-server-control.sock`. Try every `Interval` (2s). Absent socket or refused connection is the normal "Codex is not running" state, not an error. When the socket first appears Slorp waits a few seconds before connecting (D1).
- **On connect**, in this order, each step complete before the next begins:
  1. `initialize` → `initialized`, under a new generation.
  2. A roster scan: `thread/loaded/list` to its last page, then `thread/read {includeTurns:false}` for **every** id on it, whether Slorp has a record of it or not.
  3. Reconcile records against the scan, by the rules and table below.
  4. Only then: subscriptions by §4.4, catch-up reads, and heartbeats.

  `account/rateLimits/read` runs beside these and is best-effort. If it fails, the Settings card says limits could not be read and nothing else waits for it: not being able to read the account must not stop Slorp seeing local sessions.
- **The roster is authoritative, but a scan is not a snapshot.** Slorp is not told whether it has reconnected to the same daemon or to a replacement, and does not need to be: it trusts what the daemon lists over its own records. But a scan is one call followed by many, and the daemon does not stand still between them. Draft 3 reconciled at the end as if it did, so a thread that started after the list was answered could be removed for not being on it. Three rules:
  - **Something happening to a thread outranks the scan.** From the moment the list is requested, the loop notes every thread id whose lifecycle or metadata changes: `thread/started`, `thread/closed`, `thread/status/changed` or `thread/name/updated` for it, or an ownership change made by one of Slorp's own operations. The scan decides nothing for those ids — it does not remove them, admit them or refresh them. The events are handled as they always are, and each such thread is read again on its own afterwards. A turn's own traffic does not count: a thread streaming items all through the scan is, by that fact, loaded, and what the read says of its title and model is still good.
  - **A record created after the list was requested is never removed by that scan.**
  - **A read applies only if nothing of that kind happened to its thread between sending it and its answer.** Otherwise it is discarded and asked again. This holds for every `thread/read`, in a scan or not.
  - **The scan always finishes.** It is complete when its own reads have answered, and step 4 begins then, for every thread it could decide. A thread left to a re-read keeps what its events have said about it, which is enough to list it and heartbeat it: something just happened to it, so it is there. Re-reads are one at a time per thread, a new one only after the last has answered, and no more often than once a second. One busy thread cannot hold the others back or turn into a stream of reads.

  For a thread nothing happened to:

  | Record | Thread is on the list | Thread is not |
  |---|---|---|
  | `observed` | refreshed from the read: status, title, model. Same epoch | `hub.Left` |
  | `managed` | refreshed, then subscribed again if it is not — safe, it was just confirmed loaded | `hub.CloseManaged`. It is closed and can be reopened from the page. Slorp does **not** `thread/resume` it, which would load it from disk with nothing running |
  | `released` | kept, its clock unchanged | record dropped; it closed |
  | none | admitted by §4.3 | — |

  No record sends a heartbeat on a new connection until it has been refreshed there, by the scan or by an event, so a card that went stale while Slorp was disconnected cannot be replied to.
- The 30s roster on a live connection follows the same rules and table.
- **On disconnect:** fail in-flight calls and the operations holding slots. A record that was `reserved` or `releasing` becomes `released`, timed from the disconnect, after `CloseManaged` for a release already fenced: whatever subscription Slorp held went with the connection, so the same rules decide what becomes of the thread. Stop all heartbeats, so `CanReply` lapses within the hub's 10s; `hub.Done` the prompt on show for each session and discard the queues (§4.7). Managed sessions are kept for the 30s the hub already allows a silent session; if no connection has reconciled them by then, `CloseManaged`. Observed sessions go by `hub.Retire` as they would for any silent bridge.
- Slorp never answers a server request it did not put in front of the user and get a decision for. A request it does not understand is left unanswered: an error response could be taken as the answer, and other clients may be about to answer properly.
- Version: parse the Codex version from `initialize.userAgent`; record it, and the name the daemon carries, for Settings.
- Transport: see D3. The server's 16 MiB figure is the size above which it fragments a message, not a limit on messages **[gate]**, so Slorp sets its own: a message larger than 32 MiB is read to its end and thrown away, and the connection carries on. The call it answered times out and is not repeated until its thread next changes. Slorp never asks for something unbounded in the first place (§4.5).
- Off switch: `-codex ""` and a switch under Settings → Integrations. Off means Slorp never opens the socket.

### 4.3 Roster: which threads are sessions

A thread is a Slorp session when it is loaded, not `ephemeral`, and has no `parentThreadId`. A roster is `thread/loaded/list` → `thread/read {includeTurns:false}` for every id on it → apply the filter → reconcile by the table in §4.2. Between rosters the broadcasts keep things current (`thread/started`, `thread/status/changed`, `thread/name/updated`, `thread/closed`); a roster is taken on connect and every 30s as a net for a missed frame. Admitting a thread Slorp has no record of, by either route, goes through the launch gate in §4.9.

Children found this way are attached to their root as subagents (§4.8), walking `parentThreadId` to the root.

Hub mapping: `hub.Apply(codex.Agent, id, fn)` on every change, and once per `Interval` as a heartbeat, which keeps `bridgeSeen` fresh and so `CanReply` true. On `thread/closed` an observed session is dropped at once through one new hub method (§5.1); `hub.Retire(codex.Agent, 30s)` remains as the net for a lost connection. An `Apply` function never assigns `s.Pending`, and leaves `Status` and `WaitingFor` alone while a prompt is on show, as the bridge's snapshot does today.

### 4.4 Subscription policy

A thread stays loaded as long as anyone is subscribed, and Slorp cannot see whether a terminal is still attached, so **a Slorp that subscribed to everything would keep every session alive forever** — along with each one's MCP servers and tool processes. Subscribing has no effect on the thread itself: U1 is settled, the goal echo is the only thing it emits.

Slorp **wants** a subscription to a thread while any of these holds:

- it is `active`, with or without a waiting flag;
- it has a native request unresolved (§4.7);
- it is `managed`;
- a reply is ready to deliver to it (§4.6), or a catch-up read is in flight.

When none holds, Slorp lingers five seconds and unsubscribes. While unsubscribed it still hears status, title and close broadcasts, which is all an idle session needs.

**One operation at a time per thread.** Each thread's subscription is a small state machine: `unsubscribed → subscribing → subscribed → unsubscribing → unsubscribed`. At most one `thread/resume` or `thread/unsubscribe` is in flight for a thread. When it completes, the loop compares what it wants *now* with what it has and issues the next operation. So an unsubscribe that lands after the next turn has started is followed at once by a subscribe and a catch-up read, and the gap is filled by the merge in §4.5, not by hoping the order came out right.

**A thread cannot be subscribed to before its first turn.** Until then `thread/resume` from another client fails with "no rollout found" and `thread/turns/list` with "not materialized yet" **[gate]**. Neither is an error to Slorp: a session that has not run a turn is idle, has nothing to follow, and is listed from its `thread/started` broadcast and a `thread/read`. A reply to it is delivered by `turn/start` without subscribing, which works **[gate]**; the turn that starts makes the thread `active`, and the subscribe that follows succeeds.

`thread/resume` is only sent for a thread the loop believes is loaded (it has a record and has not seen `thread/closed`), so Slorp does not reload a session that has closed. The narrow race that remains — the thread unloads between the last broadcast and the resume — loads it for one linger-plus-unload period and then lets it go.

Consequences: a session whose terminal has closed leaves Slorp within about a minute; pending prompts replay on subscribe, so none is missed; the start of a turn can be missed between the status broadcast and the subscribe landing, which the catch-up covers.

### 4.5 Session fields, and reconciling reads with live events

| `hub.Session` | Source |
|---|---|
| `ID`, `Agent`, `Kind` | thread id; `"codex"`; `interactive`, or `background` for managed |
| `Title` | `thread.name`; updated by `thread/name/updated` |
| `Cwd`, `Branch` | `thread.cwd`; `thread.gitInfo.branch` |
| `StartedAt`, `ActiveAt` | `createdAt`; latest item or status time |
| `Status`, `WaitingFor` | `idle`→Idle; `active`→Working; `waitingOnApproval`→Waiting "permission prompt"; `waitingOnUserInput`→Waiting "question"; `systemError` or a failed turn→Failed with the error's message |
| `LastPrompt`, `PromptAt` | the latest `userMessage`, first prompt or steer, and its time (below) |
| `Said`, `SaidEarlier` | `agentMessage` items after that prompt, through `Kept` |
| `LastReply` | the `final_answer` `agentMessage` after it, through `Tail` |
| `Model`, `Reasoning` | `thread.model`, `thread.reasoningEffort`; refreshed from resume responses and `thread/settings/updated` |
| `ContextTokens`, `ContextWindow` | `tokenUsage.last.totalTokens`, `tokenUsage.modelContextWindow` |
| `Used` | from `tokenUsage.total`: `In = inputTokens − cachedInputTokens`, `CacheRead = cachedInputTokens`, `CacheWrite = cacheWriteInputTokens`, `Out = outputTokens`. OpenAI counts cached tokens inside `inputTokens` **[verified]** |
| `Compacted` | a completed `contextCompaction` item: its id and time |
| `CostUSD` | not set |

**One model, two feeders.** Each thread record holds the items of its latest two turns, keyed by item id. Live `item/started` / `item/completed` notifications and catch-up reads both write into that one structure, and the session fields above are computed from it by a single pure function after every change. Nothing writes `LastPrompt` or `Said` directly.

Catch-up read, on first sight of a thread and on each subscribe: `thread/items/list {threadId, sortDirection:"desc", limit:20}`, newest first, following `nextCursor` until it has passed the latest `userMessage`, and for at most five pages. Each entry carries its item, its turn and its times, and a steered prompt is there like any other item **[gate]**. Draft 4 read the last two turns whole, which bounds the number of turns and not the bytes: two long answers made an 18 MB response in the gate. A page of twenty items is bounded in practice — a command's kept output is cut near 64 KiB when read back **[gate]** — and a page that is too large all the same is dropped by the transport rule in §4.2, after which the thread is followed from live events only.

Live events are not cut: a command's `item/completed` carried all 200 KB of its output in the gate. The adapter decodes the fields it shows and lets the output go; nothing of that size is kept.

Merging a read into the model:

- it is dropped unless its connection generation and thread epoch still match (§4.1);
- an item the model lacks is added;
- an item the model holds unfinished is replaced by a finished copy; a finished item is never replaced;
- an item the model holds that the read lacks is kept when it arrived after the read was requested, or belongs to a turn at least as new as the newest in the read. A late read cannot erase newer commentary;
- within a turn the read's order stands for the items it has; live-only items follow in arrival order.

**Times.** An item's time is its `startedAtMs`. That field is nullable, so where it is null: a turn's first `userMessage` takes the turn's `startedAt`; a later one takes the time Slorp saw it arrive live, or failing that the nearest earlier recorded time in the same turn. The time of the read is never used. `PromptAt` never moves backwards.

**Usage bootstrap** for a session first seen idle: read the tail of `thread.path` for the last `token_count` event. This leans on an internal format, so it is optional, every field is optional, and any failure just leaves the reading empty, as Claude's transcript tail already does.

`claude.Kept` and `claude.Tail` are already used by the bridge for both existing agents; a third importer is the moment to move them to `hub` (§5.1).

### 4.6 Replies

On a hub change tick, for each Codex session that can take one: `hub.Claim(id)`; for each reply, ensure subscribed, `turn/start {input, clientUserMessageId: <reply id>}`, then `hub.Ack(replyID, Delivered)`, or `Dropped` on an error response. `Claim` already saves a reply as claimed before handing it out, so a reply whose response was lost is never sent twice — the existing at-most-once contract, unchanged. The client id adds one thing: when a response was lost, the catch-up read after reconnecting shows whether a `userMessage` with that `clientId` exists, and if it does the reply is acknowledged as delivered. If it does not, nothing is resent.

Replies are **not claimed while the session has a native request unresolved**. Codex would take one — `turn/start` then joins the turn and leaves the request pending **[gate]** — but a terminal cannot type past its own dialog, and a reply that sits unseen behind a prompt is easier to understand as waiting in Slorp's queue than as sent. It goes when the prompt is answered.

The terminal gives its own prompts client ids too (UUIDs) **[gate]**, so a `clientId` being present says nothing; Slorp looks for its own reply ids exactly.

**The reply box must say what will happen.** Today it reads "Arrives as your next message once the session is idle" (`index.html:2943`), which is false for Codex. For a Codex session it reads "Sent as soon as you press Send; if the session is working, it joins what it is doing." The wording comes from a per-agent entry in the page (§5.6), so it is right at the point of use and not only in the README.

### 4.7 Permission prompts and questions

**The hub holds one prompt per session.** `hub.Ask` overwrites `Session.Pending`, and `hub.Apply` then settles the one it replaced, whose waiter resolves to `Terminal` (`hub.go` `Ask`, `Apply`, `Await`). A parent and a child asking at once would leave a headless run blocked on a request the page had stopped showing. The hub does not change; the adapter queues.

**The queue.** Per root session the adapter keeps its unresolved native requests in arrival order. Each entry is keyed by **connection generation and JSON-RPC request id** — never by `itemId`, which one command can share across several approval callbacks (`approvalId`). An entry holds the request's params, whether Slorp may answer it, and, once shown, the `Pending.ID` that `hub.Ask` **returned**.

- At most one entry per root is on show. The one shown is the oldest answerable entry, or the oldest of all when none is answerable, so a prompt only the terminal can answer does not hide one the page could.
- Showing an entry: `hub.Ask(codex.Agent, rootID, pending, canAnswer)`, record the returned id, and start a goroutine that loops on `hub.Await` for it.
- `serverRequest/resolved` for the entry on show: `hub.Done(pendingID)`, remove it, show the next. For an entry not on show: remove it. For an id not in the queue: ignore.
- A decision from `hub.Await` for the entry on show: send the JSON-RPC response for *that entry's* request id, remove it, show the next. A decision arriving for an entry already removed is discarded and nothing is sent.
- `Await` resolving to `Terminal` (answering turned off, or the session's run fenced): the entry stays queued and unanswered until the daemon resolves it; the next answerable entry may be shown.
- Disconnect: `hub.Done` the entry on show and discard the queue. The daemon replays what is still pending when Slorp subscribes again, and those arrive as new entries under the new generation.

**What Slorp may answer.** "Allow Once" is offered only when the page shows everything the answer authorizes.

| Request | Answerable when | `Pending` | Allow | Deny |
|---|---|---|---|---|
| command approval | `kind` absent or `command`; `command` non-empty; `approvalId`, `networkApprovalContext`, `additionalPermissions` null; `accept` among `availableDecisions` when that is sent | `Tool:"Bash"`; the command, its `cwd`, and `reason` | `{"decision":"accept"}` | `decline` or `cancel`, whichever is offered; see below |
| file change approval | `grantRoot` null, **and** Slorp holds the matching `fileChange` item with a non-empty diff | `Tool:"Edit"`; the diff and `reason` | `accept` | `decline` |
| user input | not until U4 is verified; then when every question has options or `isOther`, and none is `isSecret` | `Question:true, Ordered:true`, `Input` in the shape `questionsIn` reads; `isOther`→`custom` | `{answers:{id:{answers:[labels]}}}` from `Decision.Selections` | not offered |
| `writeStdin`, `humanCommand`, a network approval, a subcommand callback, a `grantRoot` request, a file change with no diff in hand, permission profiles, MCP elicitation, secret questions | never | shown with what Slorp knows, `canAnswer:false` | — | — |

Two more rules keep that table honest as Codex changes:

- A request whose params carry **any field Slorp does not know, with a non-null value**, is terminal-only. Known, and not a reason to refuse: `environmentId`, `commandActions`, `availableDecisions`, and the two `proposed…Amendment` fields, which are extra choices the terminal offers and plain `accept` does not take. The gate found two fields the stable schema does not list, `availableDecisions` and `additionalPermissions`; the recorded frames are decoded in the adapter's tests so that the next one shows up as a failure, not as every prompt quietly becoming terminal-only.
- Never sent: `acceptForSession`, any amendment, or any decision a request's `availableDecisions` leaves out.

**The diff for a file change** is on the `fileChange` item, whose `item/started` arrives before the request **[gate]**. Slorp has it when it was subscribed as the turn reached that point, which is the usual case since it subscribes when a thread turns active. For a request replayed to a later subscribe, the item is looked for in the catch-up read; if it is not found, the prompt is shown without buttons.

**What Deny sends** follows what the request offers (D6, decided). With `decline` among `availableDecisions`, Deny sends `decline`. Without it but with `cancel`, the button reads **"Deny and stop the turn"** and sends `cancel`. With neither, there is no deny action and the prompt is denied in the terminal. A request that sends no list at all — a file change — is denied with `decline`, as its schema documents. For a plain command 0.172.0 offers `cancel` and not `decline`; the gate sends `cancel` and asserts that the command did not run, the turn ended as interrupted, and the model was not asked for its next step.

**No message with a deny.** `decline` has no message field, and draft 1 followed it with a steer saying the user had denied the request. But `serverRequest/resolved` does not say who won, so if the terminal answered a moment earlier that steer would tell the model something untrue. In this version the adapter ignores `Decision.Message` and the page does not offer the box.

Two controls on the page are wrong for Codex as they stand, and are corrected there, not in prose:

- every answerable ordered question gets a **Dismiss** button (`index.html:3046`), which posts a deny. Codex has no dismissal Slorp can send;
- every answerable permission prompt gets an "If you deny, you can tell it why…" box (`index.html:3057`).

Both become properties of the prompt. `hub.Pending` gains `Dismissable` and `DenyNote`, and the page reads them in place of `p.ordered` and the unconditional textarea. The Codex adapter leaves both false. At the bridge's one `Ask` call site (`server.go:1341`) they are **derived from the rules the page applies today**, so nothing changes for Claude Code or OpenCode: `Dismissable` is true for an ordered question and for nothing else, `DenyNote` for a prompt that is not a question.

**The hub enforces it; the page only reflects it.** Hiding a button does not stop a stale page or another client posting a deny, and today `Hub.Decide` accepts a deny for any answerable prompt and clears it — which for Codex would remove from the page a question the daemon is still waiting on, with an HTTP success. `Decide` therefore refuses a deny for a question that is not `Dismissable`, **before** anything is cleared or any waiter is signalled, and the route answers as it does for a request that is no longer waiting. It also drops the message from a decision on a prompt without `DenyNote`, so Slorp never records a note that was not delivered. One existing behaviour tightens as a result: a deny posted for an unordered legacy question, which the page has never offered, is now refused.

**What the page records versus what happened.** Slorp records what the user chose. In the rare race where the terminal's answer landed first, the two can differ; the item's final `status` (`completed`, `declined`) is the truth and is what the turn's live view shows.

The `AnswerPermissions` setting is honoured by `hub.Ask` as it is today. A managed thread with no terminal attached and a prompt Slorp cannot answer waits indefinitely; it shows as Waiting, and the page's open-in-terminal action attaches one.

### 4.8 Subagents

Child threads stay under their root and never become session cards. From the parent's stream: `subAgentActivity{kind:started|completed, agentThreadId, agentPath, model, reasoningEffort}` and `collabAgentToolCall`. From the child's own events, which arrive on the parent's subscription **[verified]**: turns, items, usage, and its approval requests, which join the root's queue with `AgentID` set to the child thread id.

`hub.Subagent`: `ID` child thread id; `Type` `agentRole` or `"agent"`; `Description` nickname and path; `ParentID` for nesting; `Depth`; `Status`; `Doing` the latest commentary; `Model`, `Effort`; `Tools` a count of tool items; `Used`; timings. Live state goes through `Session.Delegated` inside `Apply`; durable records and reports through `hub.UpsertSubagent`, which OpenCode already uses, so reports survive the session closing. `Report.Report` is the child's final answer. `Report.Prompt` is the spawning `collabAgentToolCall.prompt` **[gate]**.

Session usage is the root's `total` plus each descendant's: a child's usage is not in its parent's **[gate]**. A child thread gets no `thread/started`; it appears in the loaded list with `parentThreadId` set, and in its parent's `collabAgentToolCall`.

### 4.9 Start, stop, reopen

**Start** (`Launcher.Start`), in order:

1. **Daemon.** If Slorp is connected, go on. If it is not, the consent contract below decides.
2. **One native Start at a time.** `thread/start` calls are serialized across the adapter: a second Start is not sent until the first is *accounted for* — its thread id is known, or it is known to hold nothing. Draft 2 let two be outstanding, and the first response would have admitted the second's thread as someone else's. From the moment a `thread/start` is sent until it is accounted for, a thread id the loop has no record of — from a `thread/started` broadcast or a roster — becomes a `candidate` and is held, not admitted. The request carries `cwd` and `model` and no sandbox or approval override, ever; Slorp never writes a trust entry.
3. **The response, handled in the loop.** Its thread id becomes `reserved`. With only one Start outstanding, every other candidate is necessarily someone else's and is admitted as `observed`, exactly as it would have been. Either order of response and broadcast gives the same result, and an unrelated terminal starting a thread at that moment is delayed by one round trip and nothing else. In the same step the loop takes ownership: `hub.CheckpointLaunch(ctx, id)` → `hub.OpenManaged(codex.Agent, id, job, token, …)` → `hub.ReportLaunchJob(ctx, id, job)` → the record becomes `managed`. `job` and `token` are opaque random values as in OpenCode. `ReportLaunchJob` is what lets `POST /api/sessions` stop the session if filing it under an effort fails (`server.go:456`).
4. **Name and prompt:** `thread/name/set` when a name was given; `turn/start {input, effort?, clientUserMessageId}`. A prompt is required: a thread with no turn is never saved. The launch holds the thread's operation slot until that `turn/start` has an outcome.

**A Start whose response does not come.** If the connection drops, the Start is accounted for at once: the daemon releases a connection's subscriptions with it, and reconnecting reconciles from the roster (§4.2). If the response is merely late on a live socket, the Start stays unaccounted for and the gate stays shut while Slorp finds out:

- for each held candidate, `thread/unsubscribe`. `notSubscribed` means it is someone else's, and it is admitted. `unsubscribed` means it was this launch's thread — and the same call has just let go of it; the record becomes `released`;
- one `thread/loaded/list`, and the same question for any id on it with no record, in case the broadcast was the frame that went missing;
- if a late response arrives meanwhile, its id is unsubscribed and `released` the same way;
- if none of that finds the thread, Slorp closes the connection and reconnects. That releases whatever the lost call may have subscribed, including a thread Slorp cannot name.

Either way the launch fails, and its failure is **definite**: a launch that never learned its id sent no prompt, so no turn ran and nothing was saved. One residue is accepted: a thread the daemon creates only after Slorp has stopped looking can show as an empty session for up to a minute before it unloads.

Other failures: `OpenManaged` refused — `thread/unsubscribe`, `released`, error. `turn/start` refused after ownership — release as Stop does, and return the error with the id. `turn/start` cut off — `ErrLifecycleUnknown` with the id; the session stays managed, and the client id shows on reconnect whether the prompt landed.

**Stop** (`Launcher.Stop(job)`) means **interrupt and release**. It does not mean "close the session", because Slorp cannot close a terminal. As one operation in the loop:

1. Wait for the thread's slot. A launch still sending its first prompt, or a reply in flight, finishes first.
2. The record becomes `releasing` under a new epoch. From here the loop writes nothing to the hub for this thread but the release itself, and anything computed for the old epoch — a catch-up read, a decision from `hub.Await` — is dropped when it arrives. `hub.FenceManaged(token)`.
3. `turn/interrupt` when a turn is running; `thread/unsubscribe`. With no connection nothing can be sent, and the release is timed from the disconnect.
4. `hub.CloseManaged(token)`; the record becomes `released`. Its clock starts when the daemon has **confirmed** that Slorp no longer holds the thread — `thread/unsubscribe` answered `unsubscribed`, `notSubscribed` or `notLoaded` — or when the connection closes. If the unsubscribe goes unanswered on a live socket, Slorp may itself be what keeps the thread loaded, and timing from the request would end in calling its own subscription a terminal's. So, as for a lost Start, it replaces the connection, which releases the subscription for certain, and the clock starts there.

Because only the loop writes and the slot is held, there is no earlier mutation still on its way when step 4 runs. That is the fence and the drain.

**Stop reports what it knows.** Releasing is local and always happens. Whether the turn was interrupted is a separate fact, and Slorp does not claim it without evidence:

- *Interrupt confirmed*: the daemon answered the `turn/interrupt`, or, on a live connection, the thread had no turn running. `Stop` returns nil and the route answers 204, as today.
- *Released, interrupt not confirmed*: there was no connection, or the interrupt was refused or went unanswered. `Stop` completes the release and returns `hub.ErrStopUnconfirmed`. The route answers `200 {"outcome":"released","interrupted":false}`, and the page says so in place of "Stopped": Slorp has let go of the session but could not confirm Codex stopped its turn; if it is still working it will appear as an open session, and can be stopped from a terminal.

Slorp keeps no intention to interrupt later. If the turn is still running when Slorp reconnects, the thread is `active` and is admitted as someone's open session, where the user can see it; a turn that started after the Stop is not Slorp's to end.

Two things follow from "release", and the Stop control and README say both:

- The interrupt ends the turn for a terminal attached to the same thread too. It is one thread.
- A terminal still attached keeps the thread loaded. A `released` record ends in one of three ways: `thread/closed` arrives, or a roster no longer lists it (nobody else had it; the record is dropped and the session stays closed); the thread turns `active` (someone is using it; it is admitted as `observed` at once); or it is still loaded once the unload delay plus a margin has passed since Slorp unsubscribed, which can only mean another client holds it, and it is admitted as `observed`. The delay is read from Codex's configuration when it can be, and taken as 60s otherwise.

**Reopen** (`Launcher.Resume`) is meant for a closed thread. Slorp checks that as well as the protocol lets it, which is not completely:

- It is refused with `ErrLifecycleConflict` when the thread has a record in **any** state. That includes `released`: for up to the unload delay after a Stop, Slorp does not know whether an idle terminal still holds the thread. The refusal says so — "Codex is still closing this session; if a terminal has it open it will appear here" — and resolves by itself within about a minute, into a closed session that can be reopened or an open one that can be replied to.
- With no record, the id is `reserved`, and `thread/read {includeTurns:false}` must report it `notLoaded`. A thread that turns out to be loaded is refused and a roster scan is run.
- `thread/resume {threadId}` is sent in the same loop step as that answer. On its response, in the loop: `OpenManaged` → `ReportLaunchJob` → `turn/start` when a prompt was given, holding the slot until its outcome. An empty prompt gives an idle, replyable session.

**This narrows a race; it does not close it.** `thread/resume` in 0.172.0 has no "only if still unloaded" condition **[schema]**, so a terminal can resume the same thread between the daemon answering Slorp's read and acting on Slorp's resume. Phase 0 found no atomic operation, but it found a signal: every `thread/resume`, by any client, is broadcast to all clients as a goal echo for that thread, and a client's own echo always comes after its own response **[gate]**. So:

- **A goal echo for the thread ahead of Slorp's own resume response is another client's resume.** The Reopen is abandoned: unsubscribe, no ownership, no prompt, `ErrLifecycleConflict`, and the thread is admitted as that client's session. The same for a turn Slorp did not start showing up before its response.
- **What is left is a client that resumes after Slorp's response.** Before Slorp's `turn/start` is acted on, that is a late race: the terminal may be idle, and Slorp's prompt goes into a session it now also has open; or it may already have started a turn, and Slorp's prompt **steers that turn**. After it, it is simply a terminal attaching to a session Slorp started, which is supported. Slorp cannot prevent the late case — the resume response is where it takes ownership and sends the prompt, in one step, so there is no gap on its side to check in — and does not claim to. It is the same person, in the same instant, reopening a session in two places. The README says what happens, and Stop still only interrupts and releases.

This is separate from the off-daemon limitation in §8, which no check can close.

**Consent to start the daemon** — one contract for Start and Reopen:

- Both `POST /api/sessions` and `POST /api/archive/{id}/resume` accept `startRuntime: true`. It is valid for Codex only and refused with 400 for any other agent, as the other per-agent fields are.
- Consent reaches the launcher in the context, by `hub.WithRuntimeStart(ctx)`, beside `WithLaunchJob` and `WithLaunchCheckpoint`. The `Launcher` interface does not change, which is why Reopen needs no new argument.
- **There is one place that refuses, and it is inside the journaled operation.** The launcher, finding no connection: with consent it runs `codex app-server daemon start` (which does nothing if one is running), connects, reconciles the roster, and goes on; without consent it returns the new typed error `hub.ErrRuntimeAbsent`, which `lifecycleError` maps to `409 {"code":"runtime_absent", …}`. Both routes journal a Codex request that carries an id *before* calling the launcher, so the refusal is recorded as that id's outcome. Draft 3 refused ahead of the journal, which showed only that one HTTP call had done nothing: a delayed duplicate of the same request could still have launched once the daemon came up, and the consenting retry would have launched again. Now the duplicate replays the refusal.
- `hub.LifecycleResult` gains `Code`. `journalLifecycle` decodes every response into that type and writes it back out, so without the field `"code":"runtime_absent"` would be stripped from the first response and from every replay, and the page could not tell this refusal from any other 409.
- **Request ids.** `startRuntime` is part of the operation's fingerprint. The page sends the consenting request under a **fresh** request id, and only in answer to a response that carried `runtime_absent`. That is safe because the refused id is spent. An `unknown` outcome is still never retried under a new id; that rule is unchanged.
- The agent's capabilities gain `runtime: "ready" | "absent"`, so the dialog can show the choice before the first attempt. It informs the page; it enforces nothing.

**The rest:**

- **Hand-over**: a managed session a terminal is attached to goes on when Slorp releases it, and returns as a terminal-owned session by the rules above. The reverse needs nothing.
- **`ResumeCommand(id, dir)`**: `cd -- <dir> && codex resume <id>`. **`AttachCommand(job)`**: the same command; the daemon attaches the terminal to the live thread.
- **Launch options** (`launchCatalog`): `model/list` → `hub.LaunchOptions{Models: [{ID, Name, Variants: efforts}], Defaults}`, no `Agents`. Directory-independent, cached per connection, and read through a short-lived stdio `codex app-server` when no daemon is running so the dialog can be filled in before one is started.
- **Idempotency**: Start and Reopen use the existing journaled request ids. `thread/start` is not idempotent natively; the journal plus `CheckpointLaunch` gives the same recovery OpenCode has.
- **Slorp exiting**: turns are not interrupted. Managed threads lose their only subscriber and unload a minute after going idle. A Slorp back inside that minute sees them as ordinary loaded threads and lists them as it would a terminal's. Re-adopting them as managed after a restart is deferred.

### 4.10 Limits, history, Settings

- **Limits**: `rateLimits.primary` / `secondary` → `hub.SetLimits("codex", now, …)`. `Kind` from `windowDurationMins`: 300→`five_hour`, 10080→`seven_day`, which the page already labels; anything else as a plain duration. This account reports one weekly window and no secondary.
- **History**: `Exchanges` pages `thread/turns/list` in the summary view: one exchange per turn, its first prompt and its final answer, timed by the prompt's `startedAtMs` or the turn's `startedAt`. A turn with no items in that view is not an exchange; a compaction is one such turn **[gate]**, and its marker is read from `thread/items/list` for that turn. A prompt that joined a running turn is therefore part of that turn's exchange and not one of its own; the full view would show it but carries every command's output, which is too much to page through. `Reply` walks turns newest-first for the `agentMessage` ending with the given text. When the daemon is not connected both fall back to a short-lived `codex app-server` on stdio, which reads the same store and creates no threads. Neither call needs the thread loaded, so closed-session history is possible; exposing it in the page is a follow-up.
- **Settings → Integrations**: a Codex card fed by `hub.SetPlugin("codex", hub.Plugin{Installed: binary found, Enabled: connected, Version, Error})`, with states *not installed*, *off*, *installed, daemon not running*, *connected*. It shows the name the daemon carries, says so plainly when that name is Slorp's, and carries a standing note that sessions started with `--no-daemon` or `codex exec` are not shown. The on/off switch lives here. No install, update or uninstall buttons.

---

## 5. Changes by file

### 5.1 `internal/hub`

- `hub.go`: new `Left(agent, id string)` — drop one unmanaged session now, as `Retire` does for a silent one. Move `Kept`, `Tail`, `ReplyLimit`, `SaidLimit` here from `internal/claude`.
- `hub.go` `Pending`: `Dismissable`, `DenyNote`; `Decide` refuses a deny for a question that is not dismissable and drops a message where there is no deny note (§4.7).
- `launch.go`: `ErrRuntimeAbsent`, `ErrStopUnconfirmed`; `WithRuntimeStart(ctx)` and its reader, beside `WithLaunchJob` (§4.9).
- `lifecycle.go`: `LifecycleResult.Code`, kept in the journal and replayed (§4.9).
- No change to replies, waiters, managed runs, subagents or limits.

### 5.2 `internal/codex` (new)

| File | Holds |
|---|---|
| `codex.go` | `Agent = "codex"`, `Adapter`, `Run`, the loop, connection supervision, Settings status |
| `wire.go` | transport over the Unix socket (D3) |
| `rpc.go` | wire-order dispatch, call correlation inside the loop, generations |
| `protocol.go` | the subset of protocol types used; every field optional; unknown fields kept where §4.7 needs to see them |
| `threads.go` | ownership table, roster sync, subscription state machine |
| `turns.go` | the item model, the merge, the function from model to session fields; usage; compaction |
| `requests.go` | the request queue, the answerable rules, decisions |
| `replies.go` | claim, deliver, acknowledge |
| `subagents.go` | child threads → subagents and reports |
| `history.go` | `Exchanges`, `Reply`, stdio fallback |
| `launch.go` | `Start`, `Resume`, `Stop`, serialized Starts and the launch gate, operation slots, `RuntimeReady`, starting the daemon, `LaunchOptions`, `ResumeCommand`, `AttachCommand` |
| `testdata/` | frames recorded from 0.172.0, scrubbed of account details |

### 5.3 `internal/server`

- `server.go` `POST /api/sessions`: the branches written as "OpenCode or not" become per-agent. Journaling applies to OpenCode and Codex; `variant` is accepted for both, `agentName` for OpenCode only; `effortLevel` and `local` stay Claude-only. The rollback when filing fails (`agent == opencode.Agent` at `server.go:456`) applies to any agent that reports a launch job.
- `server.go` `POST /api/archive/{id}/resume`: the two `opencode.Agent` conditions generalise the same way.
- Both routes: `startRuntime`, validated per agent and passed on with `hub.WithRuntimeStart` (§4.9). No gate of the server's own: the launcher refuses, inside the journal.
- `POST /api/sessions/{id}/stop`: `ErrStopUnconfirmed` answers `200 {"outcome":"released","interrupted":false}`; nil still answers 204.
- `lifecycle.go`: `lifecycleError` maps `ErrRuntimeAbsent` to 409 with its code; the agent capabilities gain `runtime`.
- The bridge's `Ask` call site derives `Dismissable` and `DenyNote` (§4.7). No bridge route changes.

### 5.4 `internal/kb/profiles.go`

`EngineCodex`, `CodexModel`, `CodexEffort`, with the validation message updated.

### 5.5 `main.go`

`-codex` flag (default `codex`; empty turns Codex off); construct the adapter with `Hub`, `Bin`, `Home` (honouring `CODEX_HOME`), `Interval`; `go cx.Run(ctx)`; add it to the history and launcher maps; shut it down with the others.

### 5.6 `index.html`

- `KINDS.codex`, a `--k-codex` colour, and per-agent wording kept beside them: the reply box's hint (§4.6) and what Stop does (§4.9).
- The prompt view reads `p.dismissable` and `p.denyNote` (§4.7).
- `START_ENGINES` and the start dialog's engine switch; Codex model and reasoning-effort pickers reusing the launch-options loader, generalised from its OpenCode-only form; the "Codex is not running" choice in the start dialog and on Reopen, sent as `startRuntime` under a fresh request id (D2, §4.9); the "still closing" refusal on Reopen; what Stop says when the interrupt was not confirmed.
- Profiles; the Settings card and its switch; resume and attach commands through the existing capability flags; the upgrade notice's wording about which sessions stop.

### 5.7 Docs and tests

`README.md` (requirements, Features, Getting Started step 3); `integrations/codex/README.md`, which today covers the gates, extended to describe behaviour and limits, with no plugin to install; `e2e/` fixtures and specs.

---

## 6. Phases

Each phase leaves `main` working and is useful on its own.

**Phase 0 — two native gates. Done.** Results are at the top of this document; what follows is what the gates are. Both are opt-in scripts in the style of `integrations/opencode/*-smoke.py`, and both point Codex at a loopback model provider serving scripted responses, so no account is touched and no paid call is made. Neither ever runs against the user's real Codex home.

- *0a, the protocol gate.* An isolated `CODEX_HOME`, a real `codex app-server --listen unix://<tmp>`, and `codex --remote unix://<tmp>` in a pseudoterminal as the second client. Repeatable and fast. It asserts the protocol behaviour the adapter depends on: the §1 table; the goal echo and unchanged goal after subscribe and unsubscribe (U1); no persistence before a first turn (U11); `clientUserMessageId` round trip; a steered prompt and its time read back by a fresh client; `thread/unsubscribe` as the test of whose thread it is; first-answer-wins and replay; and it records the frames for `testdata/`.

  For launch policy (U5) it asserts a **comparison, not a constant**: for each configuration in a small matrix, it starts one thread from the terminal client and one with Slorp's `thread/start`, in the same directory, and requires Slorp's effective `approvalPolicy`, `sandbox` and permission profile to equal the terminal's or be stricter. The matrix: an untrusted directory; a trusted one; a user configuration that sets a laxer approval policy and sandbox; a project-level configuration in a trusted and in an untrusted directory; a named profile. The claim the README makes is then exactly as wide as the matrix.
- *0b, the managed-daemon smoke.* What 0a cannot show, because it replaces the very thing under test: a plain `codex` in a pseudoterminal finding or starting the daemon and its thread appearing to a second client; who names a fresh daemon, in both orders; plain `codex resume <id>` attaching to a turn that a headless client started and is still running; a terminal quitting unseen and the thread unloading after the delay; an attached idle terminal holding a released thread; what a connected client sees on `daemon stop` and `daemon restart` (U10). This gate stops and restarts a daemon, so it needs one of its own. A separate `CODEX_HOME` gives it that (U16, settled), and the gate ends by checking that the real home's daemon, socket and processes are as it found them.

*Hard gates.* Automatic subscription (Phase 1) does not ship on a Codex version for which 0a has not asserted U1. Starting from the page (Phase 4) does not ship without 0a's policy comparison and 0b's attach and attribution checks. All of these pass on 0.172.0. The IDE and desktop question (U6) and the subagent task prompt (U3) block nothing.

**Phase 1 — see sessions.** Transport, wire-order dispatch, loop-only hub writes, ownership table, the roster scan rules and reconnect, subscription state machine, the item model and merge, usage, limits, `hub.Left`, the Settings card and switch, `KINDS`.
*Done when:* a session opened in a terminal appears within a poll, shows its title, directory, model, status and each thing said during a turn; it leaves within about a minute of its terminal closing; Slorp restarting mid-turn recovers the turn, including a prompt that joined it; reconnecting to the same daemon, and to a replacement with nothing loaded, leaves the page matching the daemon; the reconciliation and reconnect tests in §7 pass.

**Phase 2 — answer from the page.** Replies; the request queue; command and file-change approvals within the answerable set; questions; the hub's dismissal rule; the page's reply hint, Dismiss and deny-note corrections.
*Done when:* a reply appears in the terminal as the user's prompt; allow and deny from the page decide a prompt and clear the terminal's dialog; answering in the terminal clears it from the page and shows the next; two prompts at once are each answered; a prompt outside the answerable set shows with no buttons; a deny posted for a Codex question is refused and the question stays; a prompt outstanding across a Slorp restart is offered again; a reply is never delivered twice.

**Phase 3 — history and subagents.** `Exchanges`, `Reply`, stdio fallback; subagent rows, usage and retained reports.
*Done when:* Fill In Earlier History and Load More work on an open Codex session; Send To copies a long response in full; a spawned agent shows live, and its report is readable after the session closes.

**Phase 4 — start, stop, reopen.** Launcher, serialized Starts and the launch gate, operation slots, Stop's two outcomes, the consent contract on both routes, launch options, profiles, resume and attach commands, journaled request ids, the start dialog and its daemon choice.
*Done when:* a session started from the page runs and can be replied to; opening it in a terminal attaches to it live; Stop interrupts its turn and closes it when nothing else holds it; with a terminal attached and idle it returns as that terminal's session, and cannot be reopened in the meantime; a closed session reopens with and without a prompt; with no daemon running, Start and Reopen are each refused until consented to and then produce exactly one session or one resumed turn; a retried start does not create a second thread; the launch and release tests in §7 pass.

**Phase 5 — docs and browser tests.**

---

## 7. Testing

**Fake app server** (Go, in `internal/codex` tests): accepts connections on a temp Unix socket and plays scripted frames in a chosen order, holding any response until told to send it. It exists for orderings the real CLI will not produce on demand. Three of these separate a design that handles one client from one that handles a shared daemon, and are written first: **two Starts interleaved, Stop during the first prompt, and reconnect to an empty replacement daemon.**

- *Launch.* Response before `thread/started`, and after. An unrelated thread's `thread/started` between the request and the response: it is admitted as observed, the launched one as managed. **Starts A and B issued together:** B puts no frame on the wire until A is accounted for, whatever is scripted to arrive in between, including an unrelated terminal's `thread/started`; each ends managed. `thread/start` refused. **A response withheld on a live socket:** the held candidates are asked by `thread/unsubscribe`; the launch's own thread is never admitted and ends `released`; an unrelated candidate is admitted; with no candidate found, the connection is replaced. A late response after the timeout. A disconnect mid-launch. `OpenManaged` refusing. In every case no unmanaged session is ever created for a thread Slorp launched, and `ReportLaunchJob` is called exactly when ownership was taken.
- *Release.* **Stop issued while the first `turn/start` is unanswered:** nothing of the Stop is sent until the prompt has an outcome, and no session remains afterwards. **Stop issued while a hub write for the same thread is paused** (a test hook blocks inside an `Apply`): `CloseManaged` runs after it and nothing recreates the session. A catch-up read and an `Await` decision that arrive after the release are dropped and send nothing. Nothing else attached: closed and stays closed. A terminal attached and active. A terminal attached and idle: returns as observed after the unload window. **Stop with no connection, and Stop whose interrupt goes unanswered:** the session is released, the route answers `released` with `interrupted:false`, the page shows that wording and not "Stopped", and on reconnect no interrupt is sent for a turn then running. **Interrupt answered, unsubscribe unanswered, no terminal attached:** the connection is replaced, the release clock starts at the close, and the thread is never listed as a terminal's.
- *Reopen.* Refused while `released`, then allowed once `thread/closed` has arrived. Refused when `thread/read` reports the thread loaded. Refused for a thread on show. **With a second client on the fake daemon** resuming the same thread between the read's answer and Slorp's resume: when that client starts a turn first, the Reopen is abandoned, nothing is sent to the thread and it is listed as that client's; when its resume's goal echo precedes Slorp's response, the same; when it resumes only after Slorp's response, the session ends managed with the prompt delivered, and if it has started a turn by then the prompt joins that turn — the accepted residue, asserted so that it cannot change unnoticed.
- *Roster scan.* Between the list's answer and the last read's: **a thread starts** (it is not removed, and is admitted by its event); **a managed thread is launched** (it stays managed and its queued replies are not dropped); **a thread closes** (its late read is discarded and brings nothing back); **the user decides a prompt** on a thread the scan refreshes (the decision is delivered: the epoch did not change). A read overtaken by an event is asked again. **A thread that streams items all through the scan:** its read applies, the scan finishes, the other threads' subscriptions and heartbeats start, and no read of it repeats.
- *Reconnect.* To the same daemon: records refreshed, a status that changed while disconnected shown, managed threads subscribed again, a prompt replayed. **To a replacement with an empty roster:** observed sessions leave, managed ones are closed, `thread/resume` is never sent, nothing is replyable in between. A thread that closed while disconnected. A thread new since. `account/rateLimits/read` failing: sessions appear regardless. A disconnect longer than the grace period.
- *Requests.* Two at once for one root, one from a child. The terminal resolves the one on show; the terminal resolves the one behind it. Slorp decides the first and the second appears. Two callbacks sharing an `itemId`. A decision arriving after its request was resolved sends nothing. A disconnect with a queue, then replay under new request ids. A terminal-only request ahead of an answerable one. `AnswerPermissions` off.
- *Answerable set.* A table test over every field in §4.7, including an unknown field with a value.
- *Reconciliation.* An unsubscribe that lands after the next turn starts. A catch-up read that returns after newer live items. A read answered after `thread/closed`, and one answered by the previous connection. Reconnect after a mid-turn steer: both prompts present, each with its own recorded time, neither invented. Items with null times.
- *Replies.* A lost response whose prompt is then found by client id is acknowledged; one not found is not resent. A reply is held while a request is unresolved. Stop waits for a reply in flight.
- *Transport.* Fragmented messages, pings, a close mid-message. **One thread whose read is over the adapter's limit, and a healthy thread with an approval waiting, on the one connection:** the oversized message is dropped, the connection stays up, the approval is answered on it, and the oversized read is not sent again. The gate shows the server side of this (an 18 MB response and a waiting approval on one connection); the discard is the Go client's and is tested there.

**Recorded frames**: decode every frame in `testdata/` so a protocol type drifting shows as a test failure, not a silent zero value.

**Hub tests**: `Left`. `Decide` refusing a deny for a question that is not dismissable, leaving it pending and its waiter unsettled; accepting it for one that is; dropping the message where `DenyNote` is false. The bridge's prompts carrying the same two values the page acts on today.

**Server tests**: Start and Resume validation per agent; journal replay and the filing rollback for Codex. The consent path on **both** routes, against a fake launcher and a fake daemon: runtime absent and no consent — refused with `runtime_absent`, journaled under that id with its code, no daemon started; **a delayed duplicate of that request after the daemon has come up** — the refusal replayed with its code, nothing launched; then consent under a fresh request id — one daemon start, exactly one session (or one resumed turn); that request replayed — the recorded outcome, nothing new; `startRuntime` sent for another agent. The stop route's two answers. A session managed before a Slorp restart listed as an ordinary one after it.

**Native gates**: Phase 0's two, rerun when the supported Codex version moves. **Recorded frames** from 0a are decoded by the adapter's tests, with unknown fields reported.

**Browser tests**: the reply hint per agent; a Codex question with no Dismiss; a Codex prompt with no deny note; the Stop wording; the daemon-not-running choice in the start dialog and in Reopen; the "still closing" refusal; Stop's unconfirmed outcome.

Mutation checks by hand on the ownership table, the launch gate, the request queue and the answerable rules, where a wrong branch means a duplicate session, a prompt sent twice or a command allowed that should not have been.

---

## 8. Sessions off the daemon

`codex --no-daemon` and `codex exec` sessions never touch the daemon: no notifications, and in `thread/list` they are indistinguishable from closed threads **[verified]**. The IDE extension and the desktop app are **[unverified]**; if they run their own app server they are in the same position.

Options: (a) leave them out and say so; (b) a hooks bridge — `sessionStart` / `userPromptSubmit` / `stop` / `permissionRequest` hooks that run a `slorp` subcommand to post to the existing bridge routes, giving listing, status and permission answers but no replies, at the cost of a hand-trusted hook and a second code path that must not double-report daemon sessions; (c) infer liveness from rollout file activity, which is guesswork.

**Recommendation: (a) for this work, (b) as a separate later effort if those sessions turn out to matter.**

A stated limitation follows from (a), with no guard: a thread Slorp has archived could be open in an off-daemon process, and Reopen from the page would then load a second live copy of it. Draft 1 proposed refusing Reopen when the rollout file was written recently; that is dropped, because an idle terminal's file can be as old as you like. Slorp cannot detect this case and the README says so.

---

## 9. Unverified

Phase 0 settled U1, U2, U3, U7, U8, U9, U10, U11, U14, U15, U16, U17 and U18, and U20 and U22 as far as described at the top. The December terminal question gate settled U4 for the forms in the implementation results. What is left:

| | Question | Why it matters | Blocks |
|---|---|---|---|
| U6 | Do the desktop app and IDE extension use the shared daemon? | Coverage statement | nothing |
| U12 | Minimum Codex version with the daemon | README requirement | Phase 5 |
| U13 | Managed or enterprise configuration that disables the daemon | The work machine, which cannot be tested here | nothing |
| U19 | A daemon started at login (`daemon bootstrap`) and never yet used by a terminal | The case where waiting does not stop Slorp being first (D1) | D1 |
| U20 | Launch policy under configurations the gate does not try: named profiles (`--profile`), managed requirements, permission profiles beyond the built-in ones. And whether naming a built-in profile where the terminal names none has any effect beyond the sandbox it matches | What Start from the page may claim. The README claims what the gate lists | Phase 4 |
| U21 | Does the daemon act on a request it reads from a connection that has since closed? | The one residue of a lost `thread/start` (§4.9) | nothing |
| U23 | Linux. Every result here is from macOS | The gates are written for both; nothing has run them on Linux | Phase 5 |

---

## 10. Decisions for Jeff

The reviewer gave a recommendation on each; where mine has moved I say so.

**D1 — What Slorp calls itself.** (§2.5) Slorp identifies honestly as `slorp`. The first client of a fresh daemon names it, for every session on it, until it restarts. Slorp can lower the odds of being first — never start a daemon merely to observe, wait a few seconds after the socket appears — but **cannot guarantee it**: a client only learns the daemon's name by connecting, and a daemon started at login with no terminal yet (U19) will be named by whoever arrives. So, as the reviewer says, a delay is not enough by itself. Proposal: the delay; the name shown in Settings, flagged when it is Slorp's; and an off switch (`-codex ""` and Settings) for a machine where the distinction matters. Gate 0b measured the window: the terminal's handshake lands about 0.2 s after the socket appears, a client connecting at once took the name both times, and one connecting a quarter of a second later never did. Five seconds is the delay. Not proposed: pretending to be the terminal.

**D2 — Where Slorp-started sessions run.** Revised to the reviewer's position. Use the shared daemon when it is running. When it is not, starting it is an **explicit choice**, in the start dialog and on Reopen alike, which says that sessions on that daemon, including terminals opened later, will carry Slorp's name until it restarts. §4.9 gives the contract: the refusal is journaled against the request that drew it, and the consenting request is a new one. No second, private runtime in this version: it would give exact attribution at the price of a second server to follow, `--remote` on every attach, and sessions that die with Slorp.

**D3 — WebSocket client.** Revised to the reviewer's position: `github.com/coder/websocket` (v1.8.15, which has no dependencies of its own) with a Unix-socket dialer. The library's own read limit closes the connection when a message exceeds it, which is the one thing this adapter must not do on a connection every session shares; so that limit is turned off and the adapter reads each message through a reader of its own, keeping up to 32 MiB and discarding the rest of anything larger (§4.2). Phase 1 tests that path in Go with a message over the limit, on the same connection as a waiting approval. A hand-written client keeps `go.mod` at one direct dependency, but its tests would run against a hand-written peer that shares its mistakes, and framing bugs here mean a missed approval. The cost is a second direct dependency; if that property matters more to you, the hand-written subset is still feasible and gate 0a would test it against the real server.

**D4 — Sessions off the daemon.** Leave them out, state the limitation, no rollout-recency guard (§8). Unchanged in substance; the guard is gone.

**D6 — What Deny sends for a command.** New from Phase 0. Codex tells clients which decisions they "may present", and for a plain command that list has `accept` and `cancel` and not `decline`. `cancel` denies the command and ends the turn; `decline` denies it and lets the agent carry on, and the daemon accepts it even though it was not offered **[gate]**. The terminal's "No" is `cancel`.
- *(a) Follow the list* — **adopted**, on the reviewer's recommendation and mine: Deny sends `decline` when it is offered; `cancel`, labelled "Deny and stop the turn", only when that is offered and `decline` is not; and nothing when neither is. Slorp then never sends a decision the daemon did not offer, and does what the terminal does. The gate exercises `cancel`.
- *(b) Always `decline`*, as drafts 1 to 4 had it: gentler, and it works on 0.172.0, but it relies on the daemon honouring a decision it said clients should not present. Say if you would rather have this.

**D5 — Subscriptions.** Subscribe while a thread is active, has a prompt unresolved, or is managed (§4.4), accepting up to about a minute before a closed terminal's session leaves the page. U1 no longer stands in the way.

---

## Appendix: reproducing the findings

```sh
codex app-server generate-json-schema --out /tmp/schema          # protocol types
codex app-server daemon start && codex app-server daemon version # socket path
```

Connect to the socket with a WebSocket upgrade, send `initialize` then `initialized`, and call `thread/loaded/list`. Open `codex` in a terminal and watch `thread/started`. Then `thread/resume {threadId, excludeTurns:true}` followed by `turn/start {threadId, input:[{type:"text",text:"…"}]}` puts a prompt in that terminal; a prompt asking for a write outside the workspace produces `item/commandExecution/requestApproval` on both clients.

For whose thread it is: `thread/start` from two clients, then `thread/unsubscribe` from one of them for each thread.

For U1: `thread/goal/set {threadId, objective, status:"paused"}` from one client, `thread/resume` from a second, `thread/goal/get` from the first. For the client id and steer: two `turn/start` calls with `clientUserMessageId` a few seconds apart on a turn that runs `sleep 5`, then `thread/turns/list` in both views from a new connection.

The gates in `integrations/codex/` now do all of this repeatably, in an isolated home.

Running the earlier hand probes installed the daemon package under `~/.codex/packages/app-server-daemon/` and let the TUI add a `[tui]` section to `~/.codex/config.toml`. Every test session, the scratch directory's trust entry and each daemon I started were removed afterwards.
