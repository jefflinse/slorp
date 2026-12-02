package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/workflow"
)

func TestStopTakesAPromptForTheRunsOnlyInAFormItsAgentGivesOfTheRunsMessage(t *testing.T) {
	a := strings.Repeat("a", hub.PromptLimit-1)
	for _, tt := range []struct {
		name, agent, message, prompt string
		stop                         bool
	}{
		{"a whole prompt typed by hand, one shorter than the run's message", "claude", strings.Repeat("a", hub.PromptLimit+2), strings.Repeat("a", hub.PromptLimit+1), false},
		{"the run's message cut on a space and marked", "claude", a + " bbbbb", a + " …", true},
		{"the run's message cut on a space by Codex", "codex", a + " bbbbb", a + " …", true},
		{"the run's message cut inside a UTF-16 pair by OpenCode", "opencode", a + "😀c", a + "�", true},
		{"the run's message cut inside a UTF-16 pair, on an agent that cuts by runes", "claude", a + "😀c", a + "�", false},
		{"the run's message exactly at the limit", "codex", a + "z", a + "z", true},
	} {
		sent := heard.Add(time.Hour)
		r := workflow.Run{ID: "r1", State: workflow.Running, Graph: kb.Workflow{Nodes: []kb.Node{{ID: "a", Profile: "oc"}}}, Profiles: know.Profiles,
			Nodes: map[string]*workflow.NodeRun{"a": {State: workflow.Working, Session: "s1", Message: workflow.Message{ID: "m1", Text: tt.message, SentAt: sent}}}}
		_, acts := workflow.Stop(r, map[string]workflow.Seen{"a": {Listed: true, Heard: heard, Agent: tt.agent, Prompt: tt.prompt, Prompted: sent.Add(time.Second)}}, sent.Add(time.Minute))
		if stopped := len(acts) > 0; stopped != tt.stop {
			t.Errorf("%s: stopped %v, want %v", tt.name, stopped, tt.stop)
		}
	}
}
