# Slorp for Claude Code

A Claude Code plugin that connects each session to the local [Slorp](../../) service.

- Reports each turn as it starts and ends, so Slorp can show what the session is doing and what it last said, and how each turn ended: answered, interrupted, refused or failed, which reply of Slorp's began it, and whether another prompt joined it. This is from plugin 0.1.8, and a workflow's Claude Code nodes need it: a run does not start while the plugin is older.
- Sends on the text of each response as the model writes it, so the session's page in Slorp shows the response while it is being written. For this the plugin sits in the path of every response of the session's own loop: it reads each piece and passes it on exactly as it came. A subagent's responses are passed through unread.
- Delivers replies written in Slorp to the session as your own prompts. A reply Claude Code will not take, such as one beginning with `/`, is reported to Slorp as dropped, with Claude Code's reason.
- Reports how the session's subagents stand: which are running, waiting or have failed, what each says it is doing, and its latest token readings and cost.
- Offers each permission prompt, a subagent's included, to Slorp as well as the terminal. Whichever you answer first decides it. Slorp can allow or deny a single call; questions and plan approvals are shown in Slorp but answered in the terminal.

A session Slorp starts from a profile with a permission mode, Accept Edits or Auto Mode, is started with `--permission-mode acceptEdits` or `--permission-mode auto` beside `--bg`, which outranks `permissions.defaultMode` in your settings; a profile on the local model offers Accept Edits alone. With no mode the session runs in whatever your settings give a background session; in the gates' own home on Claude Code 2.1.333, with no mode set, that was `auto`. The session's transcript keeps its mode, and a session reopened from Slorp keeps it. Slorp never sends, takes or offers a mode that turns permission checks off; a session started with no mode takes whatever your own settings say.

Slorp finds the sessions themselves with `claude agents --json`, so a session without the plugin is still listed. It just cannot be replied to or answered from Slorp.

## Install

Slorp's page offers to install the plugin when Claude Code doesn't have it, and to update it when a newer version is out. Slorp looks for one when it starts and once a day after, by having Claude Code refresh the plugin's marketplace. To install it by hand:

```sh
claude plugin install slorp --marketplace https://github.com/jefflinse/slorp.git
```

Then restart Claude Code, or run `/reload-plugins` in an open session.

To update it by hand:

```sh
claude plugin marketplace update slorp
claude plugin update slorp@slorp
```

## Config

| Key | Default | Notes |
|---|---|---|
| `url` | `http://127.0.0.1:4747` | Where the Slorp service listens. Env: `SLORP_URL`, which wins when set. |
| `terminalOnly` | empty | A JavaScript regular expression matched separately against the tool name and the command (or JSON input for tools with no command). Matching prompts appear in Slorp and can only be answered in the terminal. An invalid pattern makes every prompt terminal-only. |

Set it at install time with `--config url=...`, or later with `/plugin configure slorp@slorp`.

## Develop

```sh
claude --plugin-dir ./integrations/claude-code
```

The folder is watched, so saving `hooks/register.ts` reloads the plugin in that session. `claude plugin validate ./integrations/claude-code` checks the manifest and the hooks module. Run the hook tests with `node --test integrations/claude-code/hooks/register.test.mjs`.

## Slorp smoke

```sh
python3 -B integrations/claude-code/slorp-smoke.py
```

The smoke needs Python 3, Go and Claude Code 2.1.333 on macOS or Linux. It uses no account: Claude Code runs with a home of its own under the temporary directory and a loopback model that answers from directions written in the prompt, so nothing leaves this machine and the real home's settings, sessions and plugins play no part. Set `SLORP_SMOKE_KEEP=1` to keep a run's files, among them Slorp's log, every request the model was sent and what each terminal showed, and `TMPDIR` to choose their parent. Claude Code reads a `CLAUDE.md` in any folder above the one it works in, so keep `TMPDIR` out from under one.

It builds Slorp from this checkout, runs it in that home, and drives real sessions that carry this checkout's plugin by `--plugin-dir`, asserting everything through Slorp's HTTP API:

- an answer typed for in a terminal, and one of a session started from the page, are shown as far as they are written and said once when they end;
- a message ahead of a tool call is said once while the answer after it is still being written;
- an interrupted answer leaves nothing being said;
- a subagent's answer is never shown as its session's;
- a session without the plugin is read from its transcript as before, with nothing shown as it is written;
- the transcript holds what the model sent, byte for byte, with the plugin as without.

## Turn gate

```sh
python3 -B integrations/claude-code/turn-gate.py
python3 -B integrations/claude-code/turn-gate.py --trace
python3 -B integrations/claude-code/turn-gate.py --only permissions
```

The gate needs what the smoke needs and, like it, uses no account: the same home of its own and loopback model. It answers, for sessions Slorp starts, whether a turn's end and its answer can be tied to the message Slorp delivered. Slorp runs a wrapper in Claude Code's place that adds a probe plugin to each `claude --bg` by a second `--plugin-dir` and changes nothing else. One session is started by the wrapper directly, with Slorp's arguments, to see a first prompt Slorp has not trimmed. The probe posts what `prompt.submit`, `turn.start`, `turn.complete` and the session's own events carry to a loopback listener. The gate asserts:

- once a turn has ended the roster row reads status `idle`, state `working`, and each reply queued then is delivered and begins a turn of its own;
- a reply comes back as its turn's `turn.start` text byte for byte, and a first prompt likewise once Slorp has trimmed the space round it, which Claude Code itself keeps; a reply beginning with `/` is never delivered and is acknowledged dropped with what Claude Code said, and a first prompt `/x` runs as a command;
- every turn has one turnId from `turn.start` to `turn.complete`, the first prompt's included, and what `reason` and `answer` are for an answer, a tool call then an answer, an empty response, an API error, a refusal and an Esc from an attached terminal; a refused session's roster row reads state `blocked`;
- Slorp's Stop ends the session with no `turn.complete`; a reply never joins a running turn, and a prompt typed into one from an attached terminal joins it with no `turn.start` of its own;
- the end Slorp files of each turn, as `GET /api/sessions` shows it: a turn a reply began names that reply and is `answered`, `failed` or `refused` as its reason says, a session's first turn names none, a turn typed into is joined, and an Esc is `interrupted`;
- a first prompt of 200,000 bytes starts its session and reaches the model whole. Linux caps one argument at 128 KiB, so expect this to fail there; it has been run on macOS only;
- a session keeps its id across every turn and an automatic compaction, brought on by a response that reports a nearly full context;
- `permissions`: with `permissions.defaultMode` `default` in the home's settings, a background session's Write of a file in its directory stops at a permission prompt, and the same session started with `--permission-mode acceptEdits` writes it with nothing asked, the hooks naming the mode each time; so the flag outranks the setting. A session started through `POST /api/sessions` with `permissionMode` `acceptEdits` does the same, and one naming `bypassPermissions` is refused. A session reopened with `--bg --resume`, while the roster lists it and after it has been removed, keeps `acceptEdits`, which its transcript records. It also shows, without asserting, that a background session in a home whose settings name no mode runs in `auto` on Claude Code 2.1.333, and that `--permission-mode auto` starts a session on the loopback model. Whether Auto Mode decides anything is not shown.

The home's settings cap Claude Code's retries of a failed request at one. `--only` runs the scenarios named: `session`, `first`, `stop`, `attached`, `large` and `permissions`. `--trace` prints every probe event and Slorp's reading of each session in order. Set `SLORP_SMOKE_KEEP=1` to keep the run's files, among them every event the probe heard and every request the model was sent.

## Workflow smoke

```sh
python3 -B integrations/workflow-smoke.py
python3 -B integrations/workflow-smoke.py --only loop limit
```

The smoke runs whole workflows across real sessions of all three agents through one Slorp. It needs Python 3, Go, git, and Claude Code 2.1.333, OpenCode 2.4.3 and Codex 0.173.0 installed, whichever scenarios `--only` chooses. It uses no account: each agent runs in a home of its own against a loopback model, so nothing leaves this machine and the real homes and the Slorp on port 4747 play no part. Set `SLORP_SMOKE_KEEP=1` to keep a run's files and `TMPDIR` to choose their parent, which must be short enough for a Unix socket path and, as for the Slorp smoke, out from under a `CLAUDE.md`. `SLORP_SMOKE_PATIENCE=0.3` waits a third as long for a run to move, to see a failure sooner. A failure prints the run, the sessions of its nodes, what each model was asked and the tail of Slorp's log.

It builds Slorp from this checkout and drives everything through its HTTP API: profiles, phrases, handoffs and workflows are saved, runs are started and answered, and each session's turn ends are read back. Each scenario asserts:

- `single`: a one-node run starts a Claude Code session and finishes, and its first message is tied to the session's first turn;
- `loop`: an implementer on Claude Code and a reviewer on OpenCode go round once with changes and finish on an approval, unattended, each handoff arriving as rendered;
- `limit`: a reviewer that never approves holds the loop at its edge's limit, sending what is held delivers it, and dropping the next one finishes the run;
- `phrase`: a response that ends with none of the phrases asked for is held, and answering it with one moves the run on;
- `deep`: three reviewers, on Claude Code, OpenCode and Codex, hand to a gathering node that is started once, after all three have ended, with all three reviews in the order of the edges;
- `end`: the loop with a success end and a failure end finishes as a success at the end its approval leads to, with the reviewer's last response wrapped in the closing handoff as its result, and reaching the end counts as no handoff sent;
- `end-incomplete`: a reviewer that never approves, whose edge back stops at its limit, finishes the run as incomplete, with that edge named as lost;
- `nowhere`: a response no edge out of its node waits on is held with nowhere to go, cannot be sent as a held handoff is, and is routed to the failure end, which finishes the run as a failure with the response as written;
- `interrupt-claude`, `interrupt-opencode`, `interrupt-codex`: a turn interrupted the agent's own way is not handed on, its node is stuck as interrupted, and Use Latest Response moves the run on with what the session last said;
- `stop`: a run stopped while a node works delivers nothing afterwards, stops the working session and leaves a resting node's session open;
- `begun`: a Claude Code session started by hand is refused as a run's node while a turn is under way in it, and once the turn has ended the loop begun from it as its implementer hands its latest response to the reviewer, sends the entry nothing, brings the reviewer's findings back to that same session, and finishes.

## Stream gate

```sh
python3 -B integrations/claude-code/stream-gate.py
python3 -B integrations/claude-code/stream-gate.py --only terminal --trace
```

The gate needs Python 3 and Claude Code 2.1.332 on macOS or Linux, and unlike the other integrations' gates it uses the account Claude Code is signed in to: it makes eight small requests to Haiku. Nothing runs it automatically.

It loads a probe plugin with `--plugin-dir`, drives one session in a pseudoterminal and one started with `--bg`, and compares what the probe's `turn.step` hook heard with the sessions' transcripts as Slorp reads them. It checks that a response's text reaches the hook as it is generated, that a text block's chunks joined are one transcript entry's text, what an interrupt does to a step and its turn, and what a prompt typed into a running turn does to the turn's events and to what Slorp reads as said. The sessions have the Read tool alone and work in a folder of the gate's own; their transcripts are removed at the end. Set `SLORP_SMOKE_KEEP=1` to keep them and the gate's files.
