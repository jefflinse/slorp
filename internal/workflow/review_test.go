package workflow_test

import (
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

func TestReviewBudget(t *testing.T) {
	for _, tc := range []struct {
		name                string
		budget              int
		verification, final string
		want                string
	}{
		{"two passes", 2, "Blocker: duplicate row\nClosure: single row\nCHANGES REQUIRED", "", "no"},
		{"no blocker", 3, "new preference\nCHANGES REQUIRED", "", "no"},
		{"no closure", 3, "Blocker: duplicate row\nCHANGES REQUIRED", "", "no"},
		{"verified", 3, "works\nWORK APPROVED", "", "ok"},
		{"blocker fixed", 3, "Blocker: duplicate row\nClosure: single row\nCHANGES REQUIRED", "WORK APPROVED", "ok"},
		{"blocker remains", 3, "Blocker: duplicate row\nClosure: single row\nCHANGES REQUIRED", "still broken\nCHANGES REQUIRED", "no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := ending(3, kb.ThenAsk, "")
			w.Nodes[1].ReviewPasses, w.Nodes[1].ReviewEscalation = tc.budget, "escalate"
			w.Edges = append(w.Edges, kb.Edge{ID: "escalate", From: "rev", To: "no", When: changes.ID})
			s := newSim(t)
			s.trip = true
			s.begin(w, task)
			s.answer("impl", "revision A")
			check := func(pass int, snippets ...string) {
				t.Helper()
				n := s.node("rev")
				if n.ReviewPass != pass {
					t.Fatalf("pass %d, want %d", n.ReviewPass, pass)
				}
				for _, sub := range snippets {
					if !strings.Contains(n.Message.Text, sub) {
						t.Errorf("missing %q in %q", sub, n.Message.Text)
					}
				}
			}
			check(1, "pass 1 of 2", "revision A")
			s.answer("rev", "F1: stale response\nCHANGES REQUIRED")
			s.answer("impl", "revision B")
			check(2, "Verification", "F1: stale response", "revision B")
			s.answer("rev", tc.verification)
			if tc.final != "" {
				s.answer("impl", "revision C")
				check(3, "Blocker resolution", "Blocker: duplicate row", "Closure: single row", "revision C")
				s.answer("rev", tc.final)
			}
			if s.r.State != workflow.Finished || s.r.End != tc.want || len(s.r.Reached) != 1 {
				t.Fatalf("ended %s %s, reached %+v", s.r.State, s.r.End, s.r.Reached)
			}
		})
	}
}

// A returning submission shares the existing reviewer session. A delivery retry
// keeps its verification assignment, and the coordinator can authorize a new cycle.
func TestReviewRetryAndCoordinatorDecision(t *testing.T) {
	w := ending(3, kb.ThenAsk, "")
	w.Nodes[1].ReviewPasses, w.Nodes[1].ReviewEscalation = 2, "decision"
	w.Nodes = append(w.Nodes, kb.Node{ID: "coord", Profile: "cc"})
	w.Edges = append(w.Edges,
		kb.Edge{ID: "decision", From: "rev", To: "coord", Handoff: "plain", When: changes.ID, Limit: 1, Then: kb.ThenAsk},
		kb.Edge{ID: "authorize", From: "coord", To: "impl", Handoff: "plain", Limit: 1, Then: kb.ThenAsk},
	)
	s := newSim(t)
	s.trip = true
	s.begin(w, task)
	s.answer("impl", "revision A")
	reviewer := s.node("rev").Session
	s.answer("rev", "F1: stale response\nCHANGES REQUIRED")
	s.fail["rev"] = "session temporarily closed"
	s.answer("impl", "revision B")
	h := s.only(workflow.HeldFailed)
	s.send(h.ID, h.Text)
	if n := s.node("rev"); n.ReviewPass != 2 || n.Message.Text != h.Text || n.Session != reviewer {
		t.Fatalf("retry changed the review assignment: %+v", n)
	}
	s.answer("rev", "F1 still fails on B\nCHANGES REQUIRED")
	if n := s.node("coord"); !strings.Contains(n.Message.Text, "F1 still fails on B") || s.node("impl").Entered != 2 {
		t.Fatalf("expected only the coordinator to receive the unresolved decision")
	}
	s.answer("coord", "Authorize the narrowed correction to F1.")
	s.answer("impl", "revision C")
	if n := s.node("rev"); n.Session != reviewer || n.ReviewPass != 1 || strings.Contains(n.Message.Text, "Previous review:") {
		t.Fatalf("unexpected new cycle: %+v", n)
	}
}
