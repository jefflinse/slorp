# Workflow development plan

## 1. Run timeline

Implemented in **Workflows → Runs → Timeline**. Each visit to a step has an expandable row with its incoming handoffs, prompt, response, verdict and destinations. Parallel branches keep their originating visits. Human decisions and dropped handoffs appear in order. Available session activity after a run ends appears separately. Older runs show the messages and outcomes they retained.

## 2. Shared skills

Let teams author or reference a version-controlled skill directory. Show where Claude Code, OpenCode and Codex can discover it, reuse shared discovery paths, and provide harness-specific configuration where needed. Explore bundling a skill or pinning its revision when exporting a workflow. A profile chooses the agent, a skill carries a reusable method, and a step supplies the assignment.

## 3. Antigravity CLI

Defer full support until there is a concrete use case. Evaluate one reviewer lane that receives a handoff, streams progress, surfaces a permission request, reports its verdict and resumes the same conversation for a second pass. Google's CLI documents structured streaming and conversation IDs. [Headless mode](https://antigravity.google/docs/cli/headless/)

## 4. Local workflow assistant

Build on Ask Slorp. Start with an explicit **Analyze this run** action that cites turns, routing decisions and postmortem findings. Then explore **Propose a workflow change** for natural-language requests to add steps, change review budgets or revise handoffs. Preview the proposed edits, validate the graph, and show which other workflows use an affected component before applying them. Run analysis only when requested so it uses GPU time at the user's direction.

After the timeline, prioritize on-demand analysis. A useful first question is “Why did this run miss its postmortem?”

## 5. Resume workflow runs after a server restart

On startup, detect runs that were active when Slorp stopped and reattach to their existing harness sessions. Check which turns finished while Slorp was offline and which handoffs already arrived, then continue from the first outstanding action. Recovery should preserve pending human decisions and avoid launching duplicate sessions or sending a handoff twice.

## 6. Rethink the top bar

Review which controls and status indicators need to be visible across every view, which belong on a specific page, and which can sit behind a menu. Evaluate the layout at narrower window widths and when several indicators are active at once.

## 7. View session output from a graph node

Clicking a session step in a workflow run graph should open its session output in a modal. When a session owns several steps, open at the turn associated with the clicked step. Closing the modal should return to the same place and zoom level on the graph.

## 8. Sequence diagrams for workflow runs

Explore a standard sequence diagram alongside Graph and Timeline. Give each participating session a lifeline and draw recorded handoffs as labeled arrows, with time flowing downward. A review sent back to the Builder would appear as a return arrow, and the next submission would appear farther down. Compare the views on a run with repeated reviews and parallel branches to see which makes the progression easiest to follow.
