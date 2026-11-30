# slorp - organize your slop

Slorp helps make sense of the dozens of agent sessions running on your machine. Try the demo at [slorp.dev](https://slorp.dev).

![Slorp's Attention view: the sessions that need you on the left, one of them open with its question, suggested replies and timeline](docs/slorp-screenshot.png)

## Getting Started

You need [Go](https://go.dev/dl/) 1.27 or later and [Claude Code](https://claude.com/claude-code), [OpenCode](https://opencode.ai) 2.x, or [Codex](https://developers.openai.com/codex) 0.172.0 or later.

1. Install Slorp.

   ```sh
   go install github.com/jefflinse/slorp@latest
   ```

2. Run it and open <http://127.0.0.1:4747>.

   ```sh
   slorp
   ```

3. Slorp detects missing agent plugins and offers to install them on the page or under **Settings → Integrations**. Claude Code sessions load their plugin after `/reload-plugins` or a restart. OpenCode reloads its configuration automatically; use `/reload` if needed. Codex needs nothing installed: Slorp connects to the app server Codex's terminal runs on whenever one is running.

To try Slorp without installing it, `go run github.com/jefflinse/slorp@latest` does the same as steps 1 and 2.

Once a day Slorp asks Go whether a newer release is out. When one is, the page says so and offers to install it under **Settings → General**: that runs `go install`, then restarts Slorp, which stops any OpenCode sessions Slorp started. Codex sessions keep running. The offer is made to a Slorp that `go install` put in Go's bin directory and that still runs from there; one running from anywhere else is told a release is out and left to be upgraded the way it was installed. `-go ""` keeps Slorp from looking.

Slorp lists Claude Code sessions with or without the plugin. The plugin is what lets you reply to a session and answer its permission prompts from the page. See [its README](integrations/claude-code/README.md) to install it by hand or configure it.

Summaries, suggested replies, automatic filing and the journal are written by a local model. Slorp looks for an OpenAI-compatible LLM server, such as LM Studio, Ollama or llama.cpp, at `http://localhost:1234` and uses the model it has loaded. Settings on the page points it at another server, names the model where a server offers several, turns it off, and checks that it answers. `-llm` and `-model` do the same when Slorp starts, and stand over what Settings holds for as long as it runs. Without a model Slorp still lists your sessions and lets you answer them, and the page marks what is missing. `slorp -h` lists the other options.

The [OpenCode plugin](integrations/opencode/README.md) is bundled in the Slorp executable, so installation needs no repository checkout. It discovers opened and resumed conversations in local terminals and `opencode attach` even before you send a message, reports model and usage information, and lets you answer permissions and structured questions from Slorp. Settings offers updates when the installed plugin differs from the bundled copy.

For [Codex](integrations/codex/README.md), Slorp is one more client of the app server that every interactive `codex` session runs on, beside your terminals. It lists those sessions, follows their turns, delivers replies and answers command and file-change prompts, and starts, stops and reopens sessions of its own. Sessions started with `codex --no-daemon` or `codex exec` do not run on that server and are not shown. `-codex ""` or the switch under **Settings → Integrations** keeps Slorp from connecting.

## Features

- **Every session on one page.** Each open Claude Code, OpenCode and Codex session with what it is doing, what it last said, its model, how full its context is, and what it has used.
- **A turn as it happens.** A session's page shows what you last said to it as soon as it is taken up, then each thing its agent says on the way to its answer, as it is written, and that it is still working until the answer is in. What it said along the way stays above the answer. A Claude Code or OpenCode session shows the text as it is written once its Slorp plugin is up to date; without the plugin, each thing said appears when it is complete.
- **Attention.** The sessions that need you, whether for a question, a permission prompt or finished work to look at, each summarized by a local model.
- **Answer from the page.** Reply to a session, or allow or deny a permission prompt, without finding its terminal.
- **Send to another session.** **Send To**, beside a session's latest response, sends it on to another open session as your next message there, or to a new session as its first prompt. A handoff, written under **Settings → Handoffs**, wraps it in words of yours, with `{{response}}` where what the session said goes; `{{prompt}}`, `{{session}}`, `{{directory}}` and `{{branch}}` are filled in the same way. A response longer than Slorp keeps is read in full from the session's own record. The message is shown first and can be changed, and nothing goes until you press Send.
- **Efforts and roles.** Sessions are filed under the efforts they belong to, by a directory rule, by you, or by the model's guess. Efforts sit on a board of cards that you drag into the order you want. Each card lists what needs you in its effort, and then the rest of its open sessions. Opening one makes it a large card beside a column of them all collapsed, where clicking another opens that one instead. The large card is the effort's home: where it stands, what needs you, its open and closed sessions, its pull requests, the days of the journal it moved on, and what its sessions have used. Each effort has a colour and a glyph that mark it wherever it is named, and its card says when it was last active. A session is filed by dragging its row onto an effort, from the unsorted sessions listed beside the open effort or from another effort's sessions. An effort can be renamed and described again, lose a directory, be merged into another, be shelved, which takes it off the board and out of the model's choices while keeping everything filed under it, or be deleted. A role marks a kind of session, such as a reviewer on a loop, and how much of your attention it may ask for.
- **Timelines.** What you asked each session and how it came out. For open Claude Code, OpenCode and Codex sessions, **Fill In Earlier History** reads earlier exchanges from the local session record and has the local model summarize them, preserving timestamps and existing summaries. Under a session's latest exchange, **Load More** reads the one before it from the same record: a card with the local model's summary of it, which opens onto all that was said.
- **Journal.** A page for each day: what moved in each effort, with each thing done tied to the sessions it came from and the pull requests they were working on. The local model writes a day when you ask, and the day after if you did not. Days are tagged by the model and by you, and can be searched and narrowed to a tag.
- **Closed sessions and search.** Sessions are kept after they close, and `⌘K` searches all of them.
- **Start, stop and reopen.** Claude Code and OpenCode sessions can be started from Sessions or under an effort, stopped, and reopened from the page. Claude sessions use your chosen model and effort level, or the local model with thinking and temperature settings. OpenCode offers its directory-specific agents, provider/models and reasoning variants. Reopening an OpenCode conversation preserves its ID, effort, role and timeline; an empty prompt simply opens it. Resume commands are ready to copy. Slorp owns the headless OpenCode runtimes it starts, which close when Slorp exits; their conversations remain available to reopen. Codex sessions start on the app server your terminals use, with Codex's models and reasoning efforts to choose from; when no app server is running, starting one is a choice the page asks you to make. Stopping a Codex session interrupts its turn and lets go of it: a terminal attached to it keeps it open.
- **One conversation, one session.** A Claude Code conversation keeps its name, effort, role and timeline when it is cleared, handed off or moved to the background.
- **Subagents.** The agents a Claude Code, OpenCode or Codex session starts to do parts of its work: nested tasks, live status, when each ran, what it used, and what it was asked and reported. OpenCode and Codex task records and reports are retained in Slorp after the session closes.
- **Pull requests.** With the GitHub integration turned on, your pull requests, the ones you are asked to review and the ones you have reviewed are listed, matched to the sessions working on them, and raised when one needs you. Each has a page of its discussion, where the local model says where it stands and sorts what waits on you: a question, pushback on your review, a request, or word that something was done. Questions and pushback are raised under Attention as well. On a pull request you have reviewed, the model also says what the code pushed since does, and whether it is what you asked for.
- **What the local model did.** The model's name in the top bar opens onto the last five things it did for Slorp, and from there onto the whole log: each description, filing, role guess, effort note, pull request brief, wrap-up and filled-in history, with what came of it and the sessions, efforts, pull requests and workspaces it was about. The last thousand are kept, and work that fails over and over is listed once.
- **Prompts.** What the local model is told for each kind of work it does, from session summaries to wrap-ups, can be replaced with your own under **Settings → Prompts**, and a prompt of yours can go ahead of them all. A change takes effect with the next thing the model writes. Whether what it already wrote for open sessions, efforts and pull requests is then written again is yours to set: never, always, or asked of you each time. **Rewrite All**, under **Settings → Local Model**, has it written again whenever you like.
- **Usage.** Tokens, estimated cost and provider-reported usage limits. OpenCode can report Codex subscription windows, finite GitHub.com Copilot allowances, and OpenCode Go subscription windows. Codex reports its account's usage windows itself; it gives no cost. Each reading identifies its source session and freshness.
- **Themes.** Slorp's own look, light or dark, or The Matrix or Hot Dog Stand, chosen under Settings.
- **Local.** Slorp listens only on this machine and keeps what it knows in `~/.slorp`.
