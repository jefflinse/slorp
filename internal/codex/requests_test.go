package codex

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// Each member of a request that decides whether Slorp may answer it, from a
// request as Codex 0.172.0 asks it.
func TestClassify(t *testing.T) {
	const stop = "Deny and stop the turn"
	diff := item{ID: "call_10", Type: itemFileChange, Changes: []fileChange{{Path: "/work/x.txt", Diff: "+x\n"}}}
	edit := map[string]any{"threadId": threadA, "turnId": turn1, "itemId": "call_10", "startedAtMs": 1795844305441, "reason": nil, "grantRoot": nil}
	const change = "item/fileChange/requestApproval"
	for _, c := range []struct {
		name        string
		method      string
		params      map[string]any
		held        *item
		answerable  bool
		deny, label string
	}{
		{"a plain command", commandApproval, approval("c"), nil, true, "cancel", stop},
		{"decline offered", commandApproval, approval("c", "availableDecisions", []any{"accept", "decline", "cancel"}), nil, true, "decline", ""},
		{"no decisions listed", commandApproval, approval("c", "availableDecisions", unset{}), nil, true, "decline", ""},
		{"a null list of decisions", commandApproval, approval("c", "availableDecisions", nil), nil, true, "decline", ""},
		{"accept not offered", commandApproval, approval("c", "availableDecisions", []any{"decline", "cancel"}), nil, false, "decline", ""},
		{"nothing offered", commandApproval, approval("c", "availableDecisions", []any{}), nil, false, "", ""},
		{"no kind", commandApproval, approval("c", "kind", unset{}), nil, true, "cancel", stop},
		{"a null kind", commandApproval, approval("c", "kind", nil), nil, true, "cancel", stop},
		{"another kind", commandApproval, approval("c", "kind", "network"), nil, false, "cancel", stop},
		{"an empty command", commandApproval, approval("c", "command", " "), nil, false, "cancel", stop},
		{"an approval id", commandApproval, approval("c", "approvalId", "ap_1"), nil, false, "cancel", stop},
		{"a null approval id", commandApproval, approval("c", "approvalId", nil), nil, true, "cancel", stop},
		{"network access", commandApproval, approval("c", "networkApprovalContext", map[string]any{"host": "example.com", "protocol": "https"}), nil, false, "cancel", stop},
		{"a null network context", commandApproval, approval("c", "networkApprovalContext", nil), nil, true, "cancel", stop},
		{"more permissions", commandApproval, approval("c", "additionalPermissions", map[string]any{"network": true}), nil, false, "cancel", stop},
		{"null additional permissions", commandApproval, approval("c", "additionalPermissions", nil), nil, true, "cancel", stop},
		{"a member Slorp does not know", commandApproval, approval("c", "somethingNew", true), nil, false, "cancel", stop},
		{"a null member Slorp does not know", commandApproval, approval("c", "somethingNew", nil), nil, true, "cancel", stop},
		{"a file change whose diff is held", change, edit, &diff, true, "decline", ""},
		{"a file change asking to write under a root", change, set(edit, "grantRoot", "/"), &diff, false, "decline", ""},
		{"a file change with no diff held", change, edit, nil, false, "decline", ""},
		{"a diff held for another item", change, edit, &item{ID: "call_11", Type: itemFileChange, Changes: diff.Changes}, false, "decline", ""},
		{"an item that is not a file change", change, edit, &item{ID: "call_10", Type: itemAgent, Text: "x"}, false, "decline", ""},
		{"a file change with a member Slorp does not know", change, set(edit, "somethingNew", 1), &diff, false, "decline", ""},
		{"a question", "item/tool/requestUserInput", map[string]any{"threadId": threadA, "turnId": turn1, "itemId": "q",
			"questions": []any{map[string]any{"header": "", "question": "Which?", "isOther": false, "options": []any{map[string]any{"label": "A", "description": ""}}}}}, nil, false, "", ""},
		{"more permissions asked for", "item/permissions/requestApproval", map[string]any{"threadId": threadA, "turnId": turn1, "itemId": "p"}, nil, false, "", ""},
		{"a form from an MCP server", "mcpServer/elicitation/request", map[string]any{"threadId": threadA}, nil, false, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw, _ := json.Marshal(c.params)
			itemID, _ := c.params["itemId"].(string)
			r := &record{}
			if c.held != nil {
				r.tx.live(turn1, *c.held, time.Now())
			}
			req := &request{method: c.method, params: raw, itemID: itemID}
			a := &Adapter{}
			a.init()
			a.classify(req, r)
			p := req.pending
			if req.answerable != c.answerable || req.deny != c.deny || p.DenyLabel != c.label {
				t.Errorf("answerable %v, deny %q, label %q; want %v, %q, %q", req.answerable, req.deny, p.DenyLabel, c.answerable, c.deny, c.label)
			}
			if p.NoDeny != (c.deny == "") || !p.NoDismiss || !p.NoDenyNote {
				t.Errorf("NoDeny %v, NoDismiss %v, NoDenyNote %v", p.NoDeny, p.NoDismiss, p.NoDenyNote)
			}
		})
	}
}

// Once the request on show is answered, the next shown is the oldest Slorp
// may answer, ahead of an older one only the terminal answers.
func TestTheNextRequestShownIsOneSlorpMayAnswer(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.working(threadA)
	first := p.ask(commandApproval, approval("call_1"))
	network := p.ask(commandApproval, approval("call_2", "networkApprovalContext", map[string]any{"host": "example.com", "protocol": "https"}))
	plain := p.ask(commandApproval, approval("call_3"))
	shown := session(t, h, threadA, "the first shown", func(s hub.Session) bool { return s.Pending != nil }).Pending.ID
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": first})
	s := session(t, h, threadA, "the next shown", func(s hub.Session) bool { return s.Pending != nil && s.Pending.ID != shown })
	if !s.Pending.Answerable || strings.Contains(s.Pending.Input, "network") {
		t.Fatalf("showed %+v ahead of the request Slorp may answer", s.Pending)
	}
	shown = s.Pending.ID
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": plain})
	s = session(t, h, threadA, "the last shown", func(s hub.Session) bool { return s.Pending != nil && s.Pending.ID != shown })
	if s.Pending.Answerable || !strings.Contains(s.Pending.Input, "network") {
		t.Fatalf("last shown %+v", s.Pending)
	}
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": network})
	session(t, h, threadA, "all resolved", func(s hub.Session) bool { return s.Pending == nil })
}

func TestARequestHeardTwiceIsOnePrompt(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.working(threadA)
	ask := map[string]any{"id": 7, "method": commandApproval, "params": approval("call_1")}
	p.send(ask)
	p.send(ask)
	session(t, h, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil })
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": 7})
	session(t, h, threadA, "resolved", func(s hub.Session) bool { return s.Pending == nil })
	steady(t, h, threadA, 200*time.Millisecond, "after the request was resolved", func(s hub.Session) bool { return s.Pending == nil })
}

// A decision that reaches the loop after its request was answered in the
// terminal sends nothing, for it or for the request shown in its place.
func TestADecisionForARequestAnsweredElsewhereSendsNothing(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.working(threadA)
	first := p.ask(commandApproval, approval("call_1"))
	second := p.ask(commandApproval, approval("call_2"))
	session(t, h, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil })
	var root *record
	var req *request
	var epoch int
	until(t, a, "the first on show", func() bool {
		root = a.threads[threadA]
		if root == nil || root.requests.shown == nil {
			return false
		}
		req, epoch = root.requests.shown, root.epoch
		return true
	})
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": first})
	until(t, a, "the second on show", func() bool { return root.requests.shown != nil && root.requests.shown != req })
	a.do(context.Background(), func() { a.decided(root, req, epoch, hub.Decision{Behavior: hub.Allow}) })
	p.unanswered(150*time.Millisecond, first, second)
}

// A prompt open when the connection goes is answered on the next one, under
// the id the app server asks it by there.
func TestAPromptAskedAgainAfterAReconnectIsAnsweredThere(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.working(threadA)
	p.ask(commandApproval, approval("call_1"))
	before := session(t, h, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil }).Pending.ID
	p.ws.CloseNow()
	q := f.accept()
	q.working(threadA)
	q.ids = 40
	again := q.ask(commandApproval, approval("call_1"))
	s := session(t, h, threadA, "asked again", func(s hub.Session) bool { return s.Pending != nil && s.Pending.ID != before })
	if !h.Decide(s.Pending.ID, hub.Decision{Behavior: hub.Allow}) {
		t.Fatal("allow refused")
	}
	if got := q.response(again); !strings.Contains(string(got.Result), "accept") {
		t.Errorf("answered %s", got.Result)
	}
}
