# Slorp for Claude Code

A Claude Code plugin that connects each session to the local [Slorp](../../) service.

- Reports each turn as it starts and ends, so Slorp can show what the session is doing and what it last said.
- Sends on the text of each response as the model writes it, so the session's page in Slorp shows the response while it is being written. For this the plugin sits in the path of every response of the session's own loop: it reads each piece and passes it on exactly as it came. A subagent's responses are passed through unread.
- Delivers replies written in Slorp to the session as your own prompts.
- Reports how the session's subagents stand: which are running, waiting or have failed, what each says it is doing, and its latest token readings and cost.
- Offers each permission prompt, a subagent's included, to Slorp as well as the terminal. Whichever you answer first decides it. Slorp can allow or deny a single call; questions and plan approvals are shown in Slorp but answered in the terminal.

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

Set it at install time with `--config url=...`, or later with `/plugin configure slorp@slorp`.

## Develop

```sh
claude --plugin-dir ./integrations/claude-code
```

The folder is watched, so saving `hooks/register.ts` reloads the plugin in that session. `claude plugin validate ./integrations/claude-code` checks the manifest and the hooks module.

## Stream gate

```sh
python3 -B integrations/claude-code/stream-gate.py
python3 -B integrations/claude-code/stream-gate.py --only terminal --trace
```

The gate needs Python 3 and Claude Code 2.1.332 on macOS or Linux, and unlike the other integrations' gates it uses the account Claude Code is signed in to: it makes eight small requests to Haiku. Nothing runs it automatically.

It loads a probe plugin with `--plugin-dir`, drives one session in a pseudoterminal and one started with `--bg`, and compares what the probe's `turn.step` hook heard with the sessions' transcripts as Slorp reads them. It checks that a response's text reaches the hook as it is generated, that a text block's chunks joined are one transcript entry's text, what an interrupt does to a step and its turn, and what a prompt typed into a running turn does to the turn's events and to what Slorp reads as said. The sessions have the Read tool alone and work in a folder of the gate's own; their transcripts are removed at the end. Set `SLORP_SMOKE_KEEP=1` to keep them and the gate's files.
