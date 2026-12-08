# What? — ask Slorp about your sessions

**First-release development plan.** On the live dashboard, press `?`, ask a question, and get a short answer with sources you can open. The first release tests whether this is a faster way to find your next action, catch up on yesterday, or locate a discussion you remember.

## Three questions to build around

| Question | What Slorp should do | Acceptance example |
|---|---|---|
| “What’s waiting on me?” | Read all open sessions with status `waiting`, including unfiled sessions. Give the total, name the sessions and their waiting reasons where known, and say when the list is shortened. | An unfiled session needs permission. An idle session mentions “waiting” in its last prompt. Only the first belongs in the answer. |
| “What moved yesterday?” | Read yesterday’s journal entry using Slorp’s local date at submission. Summarize a ready entry and cite the day. Distinguish an unwritten, pending, failed, or empty entry. | Just after midnight UTC, local time is still the previous evening. Choose the correct local day. A pending rewrite that retains yesterday’s text must be described as pending. |
| “Where did I discuss X?” | Search session and journal passages for topical terms. Return the strongest available matches with a label, date, and short excerpt. Tell the user when the search found nothing or the results were clipped. | For “Where did I discuss SQLite checkpoints?”, find a passage containing both terms among several sessions that only mention SQLite. Include matches from closed sessions. |

Follow-ups use the current page’s conversation. For example, after a search returns two sessions with the same label, “Which of those is still open?” rechecks both by ID. If one has since closed, the answer reflects that change.

## One dialog, one request

Keep a single conversation in the page’s JavaScript state. Esc closes the dialog and returns focus. Reopening it restores the conversation, including a pending answer. Reloading the page starts fresh. Bind `?` under the existing keyboard guard and show it in live keyboard help. Keep the input focused on open, support Enter to submit, and disable repeat submission while a question is pending.

Use one synchronous `POST /api/ask`. Send the question and up to three recent successful question/answer pairs with their source IDs and labels. Return the answer and its validated sources. Keep the fetch alive when the dialog closes and update page state when it completes. Use the HTTP request context for inference so a page disconnect cancels the work. Each tab owns its own conversation. A model-off page points to **Settings → Local Model**. An inference error leaves earlier turns readable and lets the user retry.

## How an answer is made

1. **Look up the evidence.** Add `Enricher.AnswerQuestion`, wired through the server alongside `Probe`. Resolve the model and server once per question. Give the model the local date, the question, recent turns, and four small read-only tools. Allow one planning request to choose the tools it needs.

   | Tool | Implementation |
   |---|---|
   | `list_waiting()` | Filter a `Hub.Sessions()` snapshot by live status. Count before capping rows. |
   | `get_journal_day(day)` | Validate the date and read `Hub.Wrapup(day)`. Surface its state. Only a ready entry supplies a fresh summary. |
   | `search_records(terms)` | Pass short topical terms to `Hub.Search` and `Hub.SearchJournal`. Return labeled passages, stable source IDs, and an indication when more matches may exist. |
   | `session_status(ids)` | Resolve the bounded list of session IDs from the prior answer against the live snapshot and `Hub.Archive(id)`. Return open with status, closed, or unavailable for each. |

2. **Answer from the results.** Preserve the assistant’s tool-call IDs and pair each result with its `tool_call_id`. Make one final request with tools disabled and structured output. Give each displayed record a short reference that Go maps to its session ID or journal day. Accept only references offered in this turn and return their labels with the answer. Prior citations establish what the user meant by “those.” Fresh reads establish current state. Render escaped plain text and reuse existing session and journal navigation. If a source is outside the visible archive or has disappeared, show its label as text.

3. **Keep failures understandable.** Zero waiting sessions is an answer. An unwritten journal day or an empty topical search has its own plain explanation. If the model skips tools, asks for an unsupported operation, or returns unusable output, say the lookup could not be completed. Keep failed attempts out of follow-up context. Treat retrieved text as data. Start with four tool calls per question, six cited sources, a 2,000-rune question limit, and one overall deadline. Bound the serialized input, trim complete records and oldest prior turns first, and reserve output tokens for the final answer with reasoning disabled. Tune the deadline and budgets on the target runtime.

Use the existing **Settings → Prompts** and **What the local model did** surfaces. Register Ask in the prompt list and action filter. Log the model, duration, cited subjects, and a short outcome or failure. Keep question and answer text in page memory. Exempt Ask from repeated-failure grouping so two different failed questions remain distinct. These integrations need no thread store.

## Build and try it

1. **Check the target model first.** With synthetic records on the intended local model and serving runtime, get two tool calls from one planner response, return both results by ID, and obtain a valid cited answer. Try a missing journal day as well. Record what worked and the elapsed time before building the UI.
2. **Implement the reads, model call, and route.** Turn the three examples above and the follow-up into fixtures. Use a fake model server to verify call IDs, rejection of invented citations, graceful failure when tools are ignored, and consistent model selection if Settings changes mid-question.
3. **Connect the dialog.** Add a browser test that submits a question, closes and reopens the pending dialog, follows a citation, and asks a follow-up. Check reload, model-off, and demo behavior. Update the prompt fixtures, log filter, keyboard help, and README. Run the Go and browser suites plus the race detector on the affected Go packages.
4. **Use it for a few days.** Try the three questions against real work. Compare the answers with the underlying views and note when opening Ask saved a manual lookup, missed a source, or took longer than navigating. Use those observations to choose the next addition.

### Local model check, December 7

Tested the implemented HTTP endpoint with `recursivesi/flint` in LM Studio and a temporary database of synthetic sessions and journal entries. Flint looked up waiting sessions and yesterday’s journal in one planner response and cited both in its answer (12.7 seconds). The separate ready-day lookup took 10.0 seconds, topical search took 9.8 seconds, and a follow-up correctly identified a session that had since closed (13.6 seconds). The unwritten-day lookup returned the journal’s state directly in 3.0 seconds. The everyday-use trial remains open.

## After the first release

Defer durable threads and a history browser, restart recovery, cross-session usage rankings and costs, dedicated effort queries, and a separate retrieval path for models that ignore tools. Revisit each when actual use shows what it would solve.
