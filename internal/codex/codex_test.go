package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

const (
	threadA = "01a220a9-5a85-7c20-a7f4-5a3d59dfb9e1"
	threadB = "01a220a9-5a85-7c20-a7f4-5a3d59dfb9e2"
	threadC = "01a220a9-5a85-7c20-a7f4-5a3d59dfb9e3"
	turn1   = "01a220a9-6de5-7551-95f4-760cff441c61"
	turn2   = "01a220a9-6de5-7551-95f4-760cff441c62"
)

func TestASessionAppearsFollowsItsTurnAndLeaves(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA, "name", "Fix the build"))
	p.reply(p.expect("account/rateLimits/read"), map[string]any{"rateLimits": map[string]any{"primary": map[string]any{"usedPercent": 12, "windowDurationMins": 10080, "resetsAt": time.Now().Add(24 * time.Hour).Unix()}}})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{
		map[string]any{"turnId": turn1, "item": agentItem("m1", "All fixed.", "final_answer", 1795844300000)},
		map[string]any{"turnId": turn1, "item": userItem("u1", "fix the build", 1795844299500)},
	}, "nextCursor": nil})
	s := session(t, h, threadA, "listed", func(s hub.Session) bool { return s.LastReply == "All fixed." })
	if s.Agent != Agent || s.Title != "Fix the build" || s.Cwd != "/work" || s.Branch != "main" || s.Model != "gpt-test" || s.Reasoning != "medium" || s.Status != hub.Idle || s.LastPrompt != "fix the build" || !s.CanReply {
		t.Errorf("listed as %+v", s)
	}
	if limits := h.State().Limits; len(limits) != 1 || limits[0].Kind != "seven_day" || limits[0].PercentUsed != 12 {
		t.Errorf("limits %+v", limits)
	}

	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": active()})
	p.reply(p.expect("thread/resume"), map[string]any{"thread": th(threadA, "name", "Fix the build", "status", active())})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	p.notify("turn/started", map[string]any{"threadId": threadA, "turn": map[string]any{"id": turn2, "status": "inProgress", "startedAt": 1795844400, "items": []any{}}})
	p.notify("item/started", map[string]any{"threadId": threadA, "turnId": turn2, "item": userItem("u2", "now the tests", 1795844400100)})
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn2, "item": agentItem("m2", "Running them.", "commentary", 1795844400200)})
	p.notify("thread/tokenUsage/updated", map[string]any{"threadId": threadA, "tokenUsage": map[string]any{
		"total": map[string]any{"inputTokens": 100, "cachedInputTokens": 40, "cacheWriteInputTokens": 0, "outputTokens": 9, "totalTokens": 109},
		"last":  map[string]any{"inputTokens": 50, "cachedInputTokens": 20, "cacheWriteInputTokens": 0, "outputTokens": 5, "totalTokens": 55}, "modelContextWindow": 258400}})
	s = session(t, h, threadA, "working", func(s hub.Session) bool { return s.ContextTokens == 55 && len(s.Said) == 1 })
	if s.Status != hub.Working || s.LastPrompt != "now the tests" || s.Said[0] != "Running them." || s.ContextWindow != 258400 || s.Used != (hub.Tokens{In: 60, CacheRead: 40, Out: 9}) {
		t.Errorf("while working: %+v", s)
	}
	p.notify("turn/completed", map[string]any{"threadId": threadA, "turn": map[string]any{"id": turn2, "status": "completed", "items": []any{agentItem("m3", "They pass.", "final_answer", 1795844401000)}}})
	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": map[string]any{"type": "idle"}})
	s = session(t, h, threadA, "answered", func(s hub.Session) bool { return s.Status == hub.Idle && s.LastReply == "They pass." })
	if len(s.Said) != 2 {
		t.Errorf("said %q, want both things said since the prompt", s.Said)
	}
	p.reply(p.expect("thread/unsubscribe"), map[string]any{"status": "unsubscribed"})
	p.notify("thread/closed", map[string]any{"threadId": threadA})
	absent(t, h, threadA, "closed")
}

func TestHelpersAndChildrenAreNotSessions(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA), th(threadB, "ephemeral", true), th(threadC, "parentThreadId", threadA))
	session(t, h, threadA, "root", func(hub.Session) bool { return true })
	never(t, h, threadB, 200*time.Millisecond, "an ephemeral thread")
	never(t, h, threadC, 10*time.Millisecond, "a subagent's thread")
}

func TestAScanDecidesNothingForAThreadSomethingHappenedTo(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.handshake()
	p.reply(p.expect("thread/loaded/list"), map[string]any{"data": []string{threadA, threadC}, "nextCursor": nil})
	reads := map[string]message{}
	for range 2 {
		m := p.expect("thread/read")
		reads[param(m, "threadId")] = m
	}
	// While the reads are out, B starts and C closes.
	p.notify("thread/started", map[string]any{"thread": th(threadB)})
	p.notify("thread/closed", map[string]any{"threadId": threadC})
	p.reply(reads[threadA], map[string]any{"thread": th(threadA)})
	p.reply(reads[threadC], map[string]any{"thread": th(threadC)})
	session(t, h, threadA, "listed", func(hub.Session) bool { return true })
	session(t, h, threadB, "started during the scan", func(hub.Session) bool { return true })
	never(t, h, threadC, 300*time.Millisecond, "a thread that closed during the scan, read before it closed")
}

func TestReconnectingToAnEmptyReplacementLetsSessionsGo(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA))
	session(t, h, threadA, "listed", func(hub.Session) bool { return true })
	p.ws.CloseNow()
	q := f.accept()
	q.connect()
	absent(t, h, threadA, "after a replacement with nothing loaded")
	q.quiet("thread/resume", 200*time.Millisecond)
}

func TestAPromptIsAnsweredFromThePage(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA, "status", active()))
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	p.reply(p.expect("thread/resume"), map[string]any{"thread": th(threadA, "status", active())})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	approval := func(item string, extra ...any) map[string]any {
		params := map[string]any{"threadId": threadA, "turnId": turn1, "itemId": item, "kind": "command", "command": "/bin/zsh -lc 'ls'", "cwd": "/work",
			"reason": "to look", "availableDecisions": []any{"accept", map[string]any{"acceptWithExecpolicyAmendment": map[string]any{}}, "cancel"},
			"environmentId": "local", "proposedExecpolicyAmendment": []string{"ls"}}
		for i := 0; i+1 < len(extra); i += 2 {
			params[extra[i].(string)] = extra[i+1]
		}
		return params
	}
	first := p.ask("item/commandExecution/requestApproval", approval("call_1"))
	second := p.ask("item/commandExecution/requestApproval", approval("call_2", "availableDecisions", []any{"accept", "decline", "cancel"}))
	s := session(t, h, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil })
	if !s.Pending.Answerable || s.Pending.Tool != "Bash" || !strings.Contains(s.Pending.Input, "ls") || s.Pending.DenyLabel != "Deny and stop the turn" || !s.Pending.NoDenyNote {
		t.Fatalf("first prompt shown as %+v", s.Pending)
	}
	if !h.Decide(s.Pending.ID, hub.Decision{Behavior: hub.Deny, Message: "no"}) {
		t.Fatal("deny refused")
	}
	if got := p.response(first); !strings.Contains(string(got.Result), `"cancel"`) {
		t.Errorf("deny sent %s, want cancel where decline is not offered", got.Result)
	}
	s = session(t, h, threadA, "the second shown", func(s hub.Session) bool { return s.Pending != nil && s.Pending.ID != "" && s.Pending.DenyLabel == "" })
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": second})
	session(t, h, threadA, "answered in the terminal", func(s hub.Session) bool { return s.Pending == nil })

	third := p.ask("item/commandExecution/requestApproval", approval("call_3", "networkApprovalContext", map[string]any{"host": "example.com", "protocol": "https"}))
	fourth := p.ask("item/commandExecution/requestApproval", approval("call_4", "somethingNew", true))
	s = session(t, h, threadA, "a network prompt", func(s hub.Session) bool { return s.Pending != nil })
	if s.Pending.Answerable {
		t.Errorf("a network approval was answerable: %+v", s.Pending)
	}
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": third})
	s = session(t, h, threadA, "a prompt with an unknown field", func(s hub.Session) bool { return s.Pending != nil && strings.Contains(s.Pending.Input, "ls") })
	if s.Pending.Answerable {
		t.Errorf("a prompt with a field Slorp does not know was answerable")
	}
	if h.Decide(s.Pending.ID, hub.Decision{Behavior: hub.Allow}) {
		t.Error("allowed a prompt only the terminal may answer")
	}
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": fourth})
	session(t, h, threadA, "all resolved", func(s hub.Session) bool { return s.Pending == nil })
}

func TestAReplyGoesAsThePromptOnceNoPromptWaits(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA, "status", active()))
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	p.reply(p.expect("thread/resume"), map[string]any{"thread": th(threadA, "status", active())})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	asked := p.ask("item/commandExecution/requestApproval", map[string]any{"threadId": threadA, "turnId": turn1, "itemId": "c1", "command": "ls", "cwd": "/w"})
	session(t, h, threadA, "asked", func(s hub.Session) bool { return s.Pending != nil })
	reply, err := h.Enqueue(threadA, "use the other branch")
	if err != nil {
		t.Fatal(err)
	}
	p.quiet("turn/start", 150*time.Millisecond)
	p.notify("serverRequest/resolved", map[string]any{"threadId": threadA, "requestId": asked})
	m := p.expect("turn/start")
	if param(m, "clientUserMessageId") != reply.ID || !strings.Contains(string(m.Params), "use the other branch") {
		t.Errorf("turn/start %s", m.Params)
	}
	p.reply(m, map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	session(t, h, threadA, "delivered", func(s hub.Session) bool {
		return len(s.Replies) == 1 && s.Replies[0].State == hub.Delivered
	})
}

func TestAMessageTooLargeIsDroppedAndThePromptIsStillAnswered(t *testing.T) {
	f := newFake(t)
	_, h := adapter(t, f)
	p := f.accept()
	p.connect(th(threadA, "status", active()))
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	p.reply(p.expect("thread/resume"), map[string]any{"thread": th(threadA, "status", active())})
	p.reply(p.expect("thread/items/list"), map[string]any{"data": []any{}, "nextCursor": nil})
	huge := strings.Repeat("x", messageLimit+1024)
	p.notify("item/completed", map[string]any{"threadId": threadA, "turnId": turn1, "item": agentItem("big", huge, "commentary", 1)})
	asked := p.ask("item/commandExecution/requestApproval", map[string]any{"threadId": threadA, "turnId": turn1, "itemId": "c1", "command": "ls", "cwd": "/w"})
	s := session(t, h, threadA, "asked after the large message", func(s hub.Session) bool { return s.Pending != nil })
	h.Decide(s.Pending.ID, hub.Decision{Behavior: hub.Allow})
	if got := p.response(asked); !strings.Contains(string(got.Result), "accept") {
		t.Errorf("answered %s", got.Result)
	}
}

func TestAStartOwnsItsThreadWhicheverComesFirst(t *testing.T) {
	for _, broadcastFirst := range []bool{true, false} {
		f := newFake(t)
		a, h := adapter(t, f)
		p := f.accept()
		p.connect()
		ready(t, a)
		dir := t.TempDir()
		started := make(chan outcome, 1)
		go func() {
			id, err := a.Start(context.Background(), hub.Launch{Dir: dir, Prompt: "build it", Variant: "high"})
			started <- outcome{id, err}
		}()
		m := p.expect("thread/start")
		if param(m, "cwd") != dir || strings.Contains(string(m.Params), "sandbox") || strings.Contains(string(m.Params), "approvalPolicy") {
			t.Errorf("thread/start %s", m.Params)
		}
		// An unrelated terminal starts a thread at the same moment.
		p.notify("thread/started", map[string]any{"thread": th(threadB)})
		if broadcastFirst {
			p.notify("thread/started", map[string]any{"thread": th(threadA, "cwd", dir)})
		}
		p.reply(m, map[string]any{"thread": th(threadA, "cwd", dir)})
		if !broadcastFirst {
			p.notify("thread/started", map[string]any{"thread": th(threadA, "cwd", dir)})
		}
		prompt := p.expect("turn/start")
		if param(prompt, "threadId") != threadA || param(prompt, "effort") != "high" {
			t.Errorf("turn/start %s", prompt.Params)
		}
		p.reply(prompt, map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
		o := <-started
		if o.err != nil || o.id != threadA {
			t.Fatalf("Start = %q, %v", o.id, o.err)
		}
		s := session(t, h, threadA, "started", func(s hub.Session) bool { return s.Job != "" })
		if s.Kind != "background" || !s.CanStop {
			t.Errorf("started session %+v", s)
		}
		b := session(t, h, threadB, "the unrelated thread", func(hub.Session) bool { return true })
		if b.Job != "" {
			t.Errorf("the unrelated thread was taken as Slorp's")
		}
	}
}

func TestStartsGoOneAtATime(t *testing.T) {
	f := newFake(t)
	a, _ := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	done := make(chan outcome, 2)
	for range 2 {
		go func() {
			id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
			done <- outcome{id, err}
		}()
	}
	first := p.expect("thread/start")
	p.notify("thread/started", map[string]any{"thread": th(threadC)})
	p.quiet("thread/start", 150*time.Millisecond)
	p.reply(first, map[string]any{"thread": th(threadA)})
	second := p.expect("thread/start")
	p.reply(second, map[string]any{"thread": th(threadB)})
	for range 2 {
		m := p.expect("turn/start")
		p.reply(m, map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	}
	ids := map[string]bool{}
	for range 2 {
		o := <-done
		if o.err != nil {
			t.Fatal(o.err)
		}
		ids[o.id] = true
	}
	if !ids[threadA] || !ids[threadB] {
		t.Errorf("started %v", ids)
	}
}

func TestStopWaitsForTheFirstPromptThenReleases(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	started := make(chan outcome, 1)
	go func() {
		id, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
		started <- outcome{id, err}
	}()
	p.reply(p.expect("thread/start"), map[string]any{"thread": th(threadA)})
	prompt := p.expect("turn/start")
	var job string
	s := session(t, h, threadA, "owned", func(s hub.Session) bool { return s.Job != "" })
	job = s.Job
	stopped := make(chan error, 1)
	go func() { stopped <- a.Stop(context.Background(), job) }()
	p.quiet("turn/interrupt", 150*time.Millisecond)
	p.quiet("thread/unsubscribe", 10*time.Millisecond)
	p.reply(prompt, map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	if o := <-started; o.err != nil {
		t.Fatal(o.err)
	}
	p.notify("thread/status/changed", map[string]any{"threadId": threadA, "status": active()})
	p.notify("turn/started", map[string]any{"threadId": threadA, "turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	interrupt := p.expect("turn/interrupt")
	if param(interrupt, "turnId") != turn1 {
		t.Errorf("interrupted %s", interrupt.Params)
	}
	p.reply(interrupt, map[string]any{})
	p.reply(p.expect("thread/unsubscribe"), map[string]any{"status": "unsubscribed"})
	if err := <-stopped; err != nil {
		t.Errorf("Stop = %v", err)
	}
	absent(t, h, threadA, "stopped")
}

func TestAStopWithNoConnectionIsUnconfirmed(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	go a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"})
	p.reply(p.expect("thread/start"), map[string]any{"thread": th(threadA)})
	p.reply(p.expect("turn/start"), map[string]any{"turn": map[string]any{"id": turn1, "status": "inProgress", "items": []any{}}})
	s := session(t, h, threadA, "owned", func(s hub.Session) bool { return s.Job != "" })
	f.stop()
	p.ws.CloseNow()
	time.Sleep(50 * time.Millisecond)
	if err := a.Stop(context.Background(), s.Job); err != hub.ErrStopUnconfirmed {
		t.Errorf("Stop = %v, want unconfirmed", err)
	}
	absent(t, h, threadA, "released")
}

func TestReopenIsRefusedWhileReleasedAndAbandonedWhenContested(t *testing.T) {
	f := newFake(t)
	a, h := adapter(t, f)
	p := f.accept()
	p.connect()
	ready(t, a)
	ctx := context.Background()

	reopened := make(chan error, 1)
	go func() { reopened <- a.Resume(ctx, threadA, "/work", "carry on") }()
	read := p.expectFor("thread/read", threadA)
	p.reply(read, map[string]any{"thread": th(threadA, "status", map[string]any{"type": "notLoaded"})})
	resume := p.expectFor("thread/resume", threadA)
	// Another client's resume echoes its goal ahead of Slorp's answer.
	p.notify("thread/goal/cleared", map[string]any{"threadId": threadA})
	p.reply(resume, map[string]any{"thread": th(threadA)})
	p.reply(p.expectFor("thread/unsubscribe", threadA), map[string]any{"status": "unsubscribed"})
	if err := <-reopened; err == nil {
		t.Fatal("a contested Reopen went ahead")
	}
	p.quiet("turn/start", 100*time.Millisecond)
	s := session(t, h, threadA, "the other client's", func(hub.Session) bool { return true })
	if s.Job != "" {
		t.Error("a contested thread was taken as Slorp's")
	}

	go func() { reopened <- a.Resume(ctx, threadB, "/work", "") }()
	p.reply(p.expectFor("thread/read", threadB), map[string]any{"thread": th(threadB, "status", map[string]any{"type": "notLoaded"})})
	p.reply(p.expectFor("thread/resume", threadB), map[string]any{"thread": th(threadB)})
	if err := <-reopened; err != nil {
		t.Fatal(err)
	}
	s = session(t, h, threadB, "reopened", func(s hub.Session) bool { return s.Job != "" })
	stopped := make(chan error, 1)
	go func() { stopped <- a.Stop(ctx, s.Job) }()
	p.reply(p.expectFor("thread/unsubscribe", threadB), map[string]any{"status": "unsubscribed"})
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if err := a.Resume(ctx, threadB, "/work", ""); err == nil || !strings.Contains(err.Error(), "still closing") {
		t.Errorf("Reopen while released = %v", err)
	}
	p.notify("thread/closed", map[string]any{"threadId": threadB})
	until(t, a, "the close is heard", func() bool { return a.threads[threadB] == nil })
	go func() { reopened <- a.Resume(ctx, threadB, "/work", "") }()
	p.reply(p.expectFor("thread/read", threadB), map[string]any{"thread": th(threadB, "status", map[string]any{"type": "notLoaded"})})
	p.reply(p.expectFor("thread/resume", threadB), map[string]any{"thread": th(threadB)})
	if err := <-reopened; err != nil {
		t.Errorf("Reopen once closed = %v", err)
	}
}

func TestStartNeedsConsentWhenNoServerRuns(t *testing.T) {
	f := newFake(t)
	f.stop()
	a, _ := adapter(t, f, func(a *Adapter) { a.Bin = "/nonexistent/codex" })
	if _, err := a.Start(context.Background(), hub.Launch{Dir: t.TempDir(), Prompt: "go"}); err != hub.ErrRuntimeAbsent {
		t.Errorf("Start = %v, want ErrRuntimeAbsent", err)
	}
	if err := a.Resume(context.Background(), threadA, "/w", ""); err != hub.ErrRuntimeAbsent {
		t.Errorf("Resume = %v, want ErrRuntimeAbsent", err)
	}
}

// Every frame recorded from Codex 0.172.0 decodes into the types the adapter
// reads, and the approvals in it are classified as the plan expects.
func TestRecordedFramesDecode(t *testing.T) {
	file, err := os.Open("testdata/protocol-0.172.0.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 64<<20)
	a := &Adapter{}
	a.init()
	seen := map[string]bool{}
	for lines.Scan() {
		var rec struct {
			Message message `json:"message"`
			Shape   string  `json:"shape"`
		}
		if err := json.Unmarshal(lines.Bytes(), &rec); err != nil {
			t.Fatalf("frame: %v", err)
		}
		m := rec.Message
		seen[rec.Shape] = true
		strict := func(v any) {
			t.Helper()
			if err := json.Unmarshal(m.Params, v); err != nil {
				t.Errorf("%s: %v", rec.Shape, err)
			}
		}
		switch m.Method {
		case "thread/started":
			var ev threadEvent
			strict(&ev)
			if !threadID.MatchString(ev.Thread.ID) || ev.Thread.Status.Type == "" {
				t.Errorf("%s decoded as %+v", rec.Shape, ev)
			}
		case "thread/status/changed":
			var ev statusEvent
			strict(&ev)
			if ev.ThreadID == "" || ev.Status.Type == "" {
				t.Errorf("%s decoded as %+v", rec.Shape, ev)
			}
		case "item/started", "item/completed":
			var ev itemEvent
			strict(&ev)
			if ev.Item.ID == "" || ev.Item.Type == "" || ev.TurnID == "" {
				t.Errorf("%s decoded as %+v", rec.Shape, ev)
			}
			if ev.Item.Type == itemUser && ev.Item.text() == "" || ev.Item.Type == itemAgent && ev.Item.Text == "" {
				t.Errorf("%s has no text", rec.Shape)
			}
		case "turn/started", "turn/completed":
			var ev turnEvent
			strict(&ev)
			if ev.Turn.ID == "" || ev.Turn.Status == "" {
				t.Errorf("%s decoded as %+v", rec.Shape, ev)
			}
		case "thread/tokenUsage/updated":
			var ev usageEvent
			strict(&ev)
			if ev.TokenUsage.Total.TotalTokens == 0 || ev.TokenUsage.ModelContextWindow == nil {
				t.Errorf("%s decoded as %+v", rec.Shape, ev)
			}
		case "item/commandExecution/requestApproval":
			req := &request{method: m.Method, params: m.Params}
			a.classify(req, &record{})
			if !req.answerable || req.deny != "cancel" {
				t.Errorf("%s: answerable %v, deny %q; want a plain command answerable, denied by cancel", rec.Shape, req.answerable, req.deny)
			}
		case "item/fileChange/requestApproval":
			req := &request{method: m.Method, params: m.Params, itemID: "call_10"}
			r := &record{}
			r.tx.live(turn1, item{ID: "call_10", Type: itemFileChange, Changes: []fileChange{{Path: "/gate/work/gate.txt", Diff: "fixture line\n"}}}, time.Now())
			a.classify(req, r)
			if !req.answerable || req.deny != "decline" {
				t.Errorf("%s: answerable %v, deny %q", rec.Shape, req.answerable, req.deny)
			}
		}
		if rec.Shape == "recv response:thread/items/list" {
			var p itemsPage
			if err := json.Unmarshal(m.Result, &p); err != nil || len(p.Data) == 0 || p.Data[0].Item.ID == "" {
				t.Errorf("%s decoded as %+v, %v", rec.Shape, p, err)
			}
		}
		if rec.Shape == "recv response:initialize" {
			var res initializeResult
			_ = json.Unmarshal(m.Result, &res)
			if name, version := agentOf(res.UserAgent); name == "" || version != "0.172.0" {
				t.Errorf("user agent %q read as %q %q", res.UserAgent, name, version)
			}
		}
	}
	for _, shape := range []string{"recv item/commandExecution/requestApproval:", "recv item/fileChange/requestApproval:", "recv thread/started:"} {
		if !seen[shape] {
			t.Errorf("no %s frame recorded", shape)
		}
	}
}
