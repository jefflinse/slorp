package workflow

import (
	"fmt"
	"strings"

	"github.com/jefflinse/slorp/internal/kb"
)

// reviewPrompt is called once when a submission leaves the waiting queue.
// Delivery retries reuse this message and do not consume a pass. It returns
// the message and the step's instructions where the message holds them, as
// written, empty where it does not.
func (r *Run) reviewPrompt(step kb.Node, submission string) (string, string) {
	n := r.Nodes[step.ID]
	var told string
	phase := "Review · pass 1 of 2"
	assignment := "Inspect the agreed scope. Batch related findings and distinguish release blockers from optional follow-ups. Identify the reviewed revision and give each blocker a stable name and evidence."
	if n.ReviewFeedback == "" {
		n.ReviewPass = 1
		if step.Instructions != "" {
			told = step.Instructions
			assignment += "\n" + r.instructions(step)
		}
	} else {
		n.ReviewPass++
		if n.ReviewPass == 2 {
			phase = "Verification · pass 2 of 2"
			assignment = "Verify the named blockers below against the submitted revision and check the fixes for regressions. Record unrelated discoveries as follow-ups. A newly discovered release blocker can still prevent approval."
			if step.ReviewPasses == 3 {
				assignment += "\nTo request a final pass, identify one release blocker and its observable closure condition on separate lines beginning with Blocker: and Closure:."
			}
		} else {
			phase = "Blocker resolution · pass 3 of 3"
			assignment = "Check the named blocker against its closure condition. Approve if it is resolved, or report the unresolved evidence for the escalation decision."
		}
		assignment += "\n\nPrevious review:\n" + n.ReviewFeedback
	}
	var verdicts []string
	for _, p := range r.phrases(r.waitedOn(step.ID)) {
		verdicts = append(verdicts, p.Text)
	}
	return fmt.Sprintf("%s\n%s\n\nSubmission:\n%s\n\nEnd with exactly one verdict on its own line:\n%s", phase, assignment, submission, strings.Join(verdicts, "\n")), told
}

// reviewDecision selects the escalation route once rework no longer has a
// pass available. Approval or escalation ends the cycle. An explicitly new
// submission after that starts another cycle in the same session.
func (r *Run) reviewDecision(step kb.Node, t Turn, phrase string) bool {
	if step.ReviewPasses == 0 {
		return false
	}
	n := r.Nodes[step.ID]
	n.ReviewFeedback = ""
	if phrase == "" || phrase != r.edge(step.ReviewEscalation).When {
		return false
	}
	switch n.ReviewPass {
	case 1:
		n.ReviewFeedback = t.Response
	case 2:
		if step.ReviewPasses == 3 {
			n.ReviewFeedback = namedBlocker(t.Response)
		}
	}
	return n.ReviewFeedback == ""
}

func namedBlocker(response string) string {
	var blocker, closure string
	for line := range strings.SplitSeq(response, "\n") {
		label, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found {
			continue
		}
		// Reviewers commonly format the two labels as Markdown list items.
		label = strings.Trim(label, " -*_\t`")
		value = strings.Trim(value, " *_\t`\r")
		switch strings.ToLower(label) {
		case "blocker":
			if blocker != "" {
				return ""
			}
			blocker = value
		case "closure":
			if closure != "" {
				return ""
			}
			closure = value
		}
	}
	if blocker == "" || closure == "" {
		return ""
	}
	return "Blocker: " + blocker + "\nClosure: " + closure
}
