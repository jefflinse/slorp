# Browser tests

These tests load Slorp's real page in headless Chromium. Most use small fixture HTTP services. The library test uses Go to build Slorp and runs it with a temporary home, agent executables disabled and no model. They exercise question answers, plugin setup, history and subagent reports, a response growing on a session's page as it is written, effort cards, a session's side pane, the local model's log and prompts, handoffs and phrases, the permissions a session profile sets and the mark for one that goes on without asking, the workflow editor and its canvas's zoom, pan and Arrange, runs of workflows, runs begun from a session through Send To, and themes. Lifecycle tests cover starting from Sessions or an effort, directory-specific OpenCode choices, stopping/reopening, resume-command copying, and recovery from accepted-but-lost responses using journaled request IDs. They do not start agent sessions or use your Slorp database.

From this directory:

```sh
npm ci
npx playwright install chromium
npm test
```

Provider-limit tests cover source attribution, status text, stale readings and time-based expiry without new server events. The Go HTTP tests cover bridge-to-hub behavior; `integrations/opencode` contains the plugin's SDK, reconnect and provider-response tests.
