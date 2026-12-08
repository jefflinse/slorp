# Slorp and Codex

Slorp has no Codex plugin. Every interactive `codex` session runs on one shared background app server, which `codex` starts on first use and which takes any number of clients. Slorp connects to it as one more client, beside your terminals, and speaks the same protocol they do. Nothing is installed into Codex.

## What Slorp does

- **Lists sessions.** A session opened in a terminal appears within a few seconds, with its title, directory, branch, model, reasoning effort and status, and each thing Codex says during a turn, shown on the session's page as it is written. A message Slorp joins part-way through, having started or reconnected while it was being written, is shown once it is complete. Its context, token use and the account's usage windows are shown as Codex reports them; Codex gives no cost. It leaves Slorp about a minute after its terminal quits, when Codex unloads it.
- **Tells how each turn ended.** From `turn/completed`: answered, interrupted or failed, or refused when it failed for one of Codex's policies, with the client ids of Slorp's messages the turn took and whether more than one prompt entered it. A failed session shows the turn's error message when Codex provides one, including when Slorp first sees the session after the failure. The next successful turn clears the failure from the session card. Nothing is installed into Codex for this, and a workflow's Codex nodes need nothing more.
- **Replies.** A reply is sent the moment you press Send. If the session is working, it joins the turn under way, as a message typed into the terminal would. A reply waits in Slorp while the session has a prompt open, and goes once the prompt is answered.
- **Permission prompts.** Slorp can allow or deny a plain command, and a file change whose diff it holds, when the page shows everything the answer would allow. Anything else is shown and answered in the terminal: commands that ask for network access or more permissions, writes outside the workspace for the rest of the session, and any request with a field Slorp does not know. Slorp never offers "always", and sends no message with a deny. Codex offers to stop the turn rather than continue without the command, so for a command the button reads **Deny and stop the turn**, which is what the terminal's "No" does. When a session has several prompts open, they are shown one at a time.
- **Plan-mode questions.** When a terminal session pauses for a choice, you can answer on its Slorp page or in the terminal. Pick one option per question, add a note where offered, then choose **Send Answer**. Codex takes the first answer. Secret, timed and unrecognized forms are left to the terminal.
- **Starts sessions** on the same app server, with a model and reasoning effort from those Codex offers. A session started from a profile that sets a sandbox (Read Only or Workspace Write) or approvals (Ask You, Auto-review or Never Ask) is started with them on `thread/start`, where they hold for its later turns: Ask You is approval policy `on-request` reviewed by the user, Auto-review is `on-request` reviewed by Codex's `auto_review`, and Never Ask is `never`, under which what the sandbox refuses fails back to the model and nobody is asked. Slorp checks Codex's answer, and a session Codex started with another sandbox, approval policy or reviewer than the one asked for is let go of before its first prompt, and the start fails naming both. Of the sandbox only its type is compared: `thread/start` takes the mode alone, and whether `workspace-write` has network access or writable roots beyond the workspace is your own configuration's, so an answer with either is taken as asked. What the profile leaves open, or all of it, is Codex's own configuration: a session started with nothing set in a directory Codex does not trust is read-only, and cannot write or use the network without asking. A profile, or a start, that sets a sandbox sets approvals too: Codex asked for `workspace-write` alone, in a directory it does not trust whose own `.codex/config.toml` asks for approval policy `never`, gives `never`, though a terminal there does not, so a repository's configuration could turn asking off. Slorp keeps the sandbox and approvals a session was started with beside its effort and role, and Reopen asks `thread/resume` for them and checks the answer as Start does: a session Codex reopens with others is let go of before any prompt, and the reopen fails naming both. Without that, Codex would reopen it with its approvals but the configuration's sandbox. A session Slorp keeps nothing for, such as one started in a terminal, reopens as Codex's configuration says. A closed session with a sandbox and approvals kept, opened in a terminal or with its resume command copied, has them named on `codex resume` with `--sandbox` and `--ask-for-approval`; the command line has no option for the reviewer, so for one on Ask You or Auto-review both are refused, saying why, and it is reopened from Slorp instead. Slorp never sends a sandbox or approvals that turn Codex's checks off; a session started with none set takes whatever your own configuration says, as a terminal's does. When no app server is running, starting one is a choice the page asks you to make, because the first client to connect to a fresh app server names it, and every session on it, terminals opened later included, carries that name until it restarts. Settings shows the name the app server goes by.
- **Stops** a session it started by interrupting its turn and letting go of it. A terminal attached to the session keeps it open, and it returns to Slorp as that terminal's. When Slorp cannot confirm the interrupt, it says so.
- **Reopens** a closed session, with or without a prompt. For about a minute after a Stop, Codex may still have the session loaded, and Reopen is refused until it is clear whether a terminal has it.
- **Opens** a session in a terminal with `codex resume <id>`, which attaches to a session Slorp is running.
- **Reads history** for Fill In Earlier History, Load More and Send To from Codex's own record, through the app server or, when none is running, a short-lived `codex app-server` on stdio that creates nothing.

When Slorp exits, the turns it started carry on. A session Slorp started with no terminal attached closes about a minute after it goes idle.

## Limits

- Sessions started with `codex --no-daemon` or `codex exec` never touch the app server and are not shown. Whether the IDE extension and desktop app use it is not known.
- A session Slorp has closed could be open in one of those, and Reopen would then load a second live copy of it; Slorp cannot tell.
- Reopening a session at the same moment a terminal does is caught when the terminal is first; when it is a moment later, both have it open and a prompt from Slorp goes to it as a message.
- Everything here has been run on macOS against Codex 0.173.0.

`-codex ""` keeps Slorp from connecting, as does **Turn Off** under **Settings → Integrations**. `-codex` names another Codex executable, and `CODEX_HOME` is honoured.

## Native gates

The gates need Python 3 and Codex 0.173.0 on macOS or Linux. They run Codex in an isolated home against a loopback model: no account is used, no paid call is made, and the real `~/.codex` is never read or written.

```sh
python3 -B integrations/codex/protocol-gate.py
python3 -B integrations/codex/protocol-gate.py --only protocol
python3 -B integrations/codex/protocol-gate.py --only policy
python3 -B integrations/codex/protocol-gate.py --only permissions
python3 -B integrations/codex/protocol-gate.py --only permissions --record-permissions internal/codex/testdata/permissions-0.173.0.jsonl
python3 -B integrations/codex/protocol-gate.py --record internal/codex/testdata/protocol-0.173.0.jsonl
python3 -B integrations/codex/protocol-gate.py --record-stream internal/codex/testdata/stream-0.173.0.jsonl
python3 -B integrations/codex/turn-gate.py
python3 -B integrations/codex/questions-gate.py
python3 -B integrations/codex/daemon-smoke.py
python3 -B integrations/codex/daemon-smoke.py --self-test
python3 -B integrations/codex/slorp-smoke.py
python3 -B integrations/codex/fixture-check.py
```

Run these from the repository root. Set `SLORP_SMOKE_KEEP=1` to keep a run's files and `TMPDIR` to choose their parent, which must be short enough for a Unix socket path.

The protocol gate runs a private `codex app-server` on a Unix socket with a `codex --remote` terminal as one of its clients. It checks discovery of a terminal's session by a client that never subscribed, replies, live turns, command and file-change approvals with first-answer-wins and replay, client message ids, a prompt that joins a running turn, paging, unloading and reloading, subagents, compaction, goals, an answer arriving piece by piece as it is written (for a subscriber, for a client that subscribes half-way, for one that opted out, and from a subagent), and a response larger than one WebSocket frame. `--only policy` compares the approval policy, reviewer and whole sandbox of `thread/start` with a terminal's session in the same directory under several configurations: with no overrides they are equal, and with a profile's sandbox, approvals or both, each answer is what the profile asked and, in what it leaves open, the terminal's. The one exception it asserts: in a directory not trusted whose project configuration asks for approval policy `never`, which the terminal's session does not take, a `thread/start` asking for `workspace-write` alone gets `never`. `--only permissions` checks what `thread/start`'s sandbox and approvals do: with `workspace-write` and `never`, in a directory not trusted, a patch and a shell command write in the directory with nothing asked, on the first turn and on a second that names neither; with `read-only` and `never` a patch is refused back to the model and nothing is asked; with `read-only` and `on-request` reviewed by the user a patch asks; `on-request` reviewed by `auto_review` is taken and answered, under either sandbox, though whether the reviewer decides anything is not shown. It also shows what a thread closed and reopened by `thread/resume` with no overrides keeps: its approval policy and reviewer, but not its sandbox, which becomes the configuration's, on the same app server and on a new one; and that `thread/resume` takes a sandbox, approval policy and reviewer as `thread/start` does, answers with them, and a write then goes as on a fresh start, on the same app server and, narrower, on a new one. `--record-permissions` writes every `thread/start` answer it saw, with what was asked, for the adapter's tests. `--record` writes a few frames of every message shape seen, with this machine's details removed, for the adapter's tests to decode. `--record-stream` writes every frame of one streamed turn as its subscriber received them, in order.

The turn gate checks what ties an ended turn, and its answer, to the message Slorp sent, on a private app server whose loopback model can also fail, refuse or say nothing. It covers where a prompt's client id comes back, for a new thread's first prompt and for replies, and that a prompt's text comes back and reaches the model exactly as sent; how `turn/completed` tells a completed turn from an interrupted and a failed one, and which agent message it carries; a prompt that joins a running turn, including one sent after the turn's final answer; a client that subscribes mid-turn; the largest first prompt Codex takes and its refusal of a larger one; and a thread's id across many turns, compactions, unloading and reloading, and a new app server.

The questions gate enters Plan mode in a plain terminal and follows a two-question prompt through its answer. It checks that a second client can reconnect and answer the pending questions, and that the model receives the terminal's choices and note once when the terminal answers first.

The daemon smoke covers what a private server cannot: a plain `codex` terminal starting the managed daemon, which client names that daemon, plain `codex resume <id>` attaching to a turn another client started, and what a client sees when the daemon is stopped and restarted. It stops and restarts a daemon, so it uses one of its own under the isolated home. Before each stop or restart it checks that the socket it is about to act on did not exist when the run began and is not the one the real home points at, and it ends by checking that the real home's daemon, socket and processes are as it found them. `--self-test` checks the cleanup itself: that it refuses a socket and lock that were there before the run, however their path is spelled, and that a run failing just after a terminal is up leaves no terminal, daemon, socket or file.

The Slorp smoke builds Slorp from this checkout and runs it with a home, data directory and Codex home of its own, against the daemon a plain `codex` terminal starts, and drives it through Slorp's HTTP API: the terminal's session listed with what was said, a reply shown in the terminal, an answer shown as it is written (to a prompt typed in the terminal and to a reply from the page), one interrupted half-way, one a restarted Slorp joins half-way, a command allowed and one denied, a session started from the page, a long response read back whole, a subagent and its kept report, earlier exchanges read back for history, Codex's models for the start dialog, Stop, the refusal to reopen while Codex is still closing a session, Reopen, and the terminal's session leaving once it quits.

`integrations/workflow-smoke.py` runs whole workflows across real sessions of all three agents, a Codex node among them, with Codex run as the Slorp smoke runs it, on the daemon a plain `codex` terminal starts. It uses no account and is described in the [Claude Code README](../claude-code/README.md#workflow-smoke).

`fixture-check.py` checks the gates' own cleanup without Codex.

Cleanup never matches processes by name or command line. It ends the terminals a run spawned, stops the run's daemon through its isolated home, ends processes whose executable, named by an absolute path, is a file inside the run's directory, and removes only socket files that did not exist when the run began. Anything it cannot show to be the run's own it leaves and reports.

Rerun them all when the supported Codex version changes.

## Managed work-machine acceptance

Use the team's deployed Codex CLI and Slorp in an approved scratch directory. Keep the deployed requirements in place. Use a harmless text-only prompt such as `Reply with POLICY CHECK` throughout, and record only the CLI version, effective permissions and pass or fail.

1. Enable the Codex integration and launch plain `codex` from the scratch directory. Confirm that the session appears in Slorp and that the prompt and reply appear on its card. If discovery fails, check **Settings → Integrations** and run `codex app-server daemon version` under the same Codex home Slorp uses. Record whether the deployed terminal runs on the shared daemon.
2. From Slorp, **Start** in the same directory with both permission selectors set to **As Configured**. Compare its effective approval policy, reviewer and sandbox with the terminal session. Then repeat with an explicitly allowed pair of choices. **Stop** each Slorp session, quit the test terminal session, and wait for them to close. **Reopen** each from the archive and compare the effective settings again. Expect the explicitly requested sandbox type and approvals to hold on both operations. Record any differences for sessions started from the terminal or **As Configured**.
3. Use `/debug-config` in the terminal to identify an enforced requirement that excludes a choice Slorp offers, such as **Workspace Write** when only **Read Only** is allowed. Request that choice in **Start**. If you already have an archived Slorp session whose saved choice conflicts with the deployment, also try **Reopen** with a harmless prompt. Expect Codex's error or Slorp's mismatch message, and verify that the prompt never runs. If the deployment has no applicable restriction or conflicting archive, mark the respective check untested.

To read the exact policy values, run this from the repository root after each test session has completed its first turn and is still open and idle. Get its UUID by inspecting the `data-id` attribute of **Copy Resume Command** in the browser. Use the same Codex home as Slorp. The probe briefly subscribes to the loaded thread and prints only its policy fields.

```sh
PYTHONPATH=integrations/codex python3 -B - '<test-session-uuid>' <<'PY'
import json
import sys
from fixture import Client, policy, real_control

thread = sys.argv[1]
client = Client(str(real_control()), 'slorp-policy-check')
try:
    record = client.call('thread/read', {'threadId': thread, 'includeTurns': False})
    if record.get('thread', {}).get('status', {}).get('type') != 'idle':
        raise SystemExit('Keep the test session open and idle before checking policy.')
    result = client.call('thread/resume', {'threadId': thread, 'excludeTurns': True})
    if 'thread' not in result:
        raise SystemExit('Codex could not inspect the test session policy.')
    print(json.dumps(policy(result), indent=2))
finally:
    client.close()
PY
```

On macOS with Codex 0.173.0, the daemon smoke discovers a plain terminal session using workspace-write and granular approvals. A `thread/start` with no overrides in that directory uses read-only and `on-request`. Both use the user as reviewer, and both keep their respective approval policy, reviewer and whole sandbox on closed-thread `thread/resume` under the fixture configuration. The Go permission tests verify that Slorp reports a sandbox, approval policy or reviewer substituted by Codex and releases the thread before sending a prompt.

Managed restrictions still need the deployed CLI. The pinned CLI loads system requirements from `/etc/codex/requirements.toml` on Unix and can load macOS managed preferences. The path overrides in its loader are Rust test hooks, and `CODEX_HOME` only isolates user-level configuration. [Pinned Codex configuration loader](https://github.com/openai/codex/blob/rust-v0.173.0/codex-rs/config/src/loader/mod.rs)

If the team uses Linux, run the native gates on a Linux test runner with Codex 0.173.0 on `PATH`, then run the acceptance steps above on the Linux work machine. The fixture results above are from macOS.

```sh
python3 -B integrations/codex/fixture-check.py
python3 -B integrations/codex/protocol-gate.py
python3 -B integrations/codex/turn-gate.py
python3 -B integrations/codex/questions-gate.py
python3 -B integrations/codex/daemon-smoke.py
python3 -B integrations/codex/daemon-smoke.py --self-test
python3 -B integrations/codex/slorp-smoke.py
```
