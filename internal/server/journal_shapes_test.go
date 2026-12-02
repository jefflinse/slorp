package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/hub"
	"github.com/jefflinse/slorp/internal/integrations"
	"github.com/jefflinse/slorp/internal/testdb"
)

// The shapes POST /api/sessions and POST /api/archive/{id}/resume have
// fingerprinted a request in, each copied from the revision named, and from
// git show of the file that held it then. Every revision from f46b2b7, which
// first journaled them, to today that moved an unchanged request's fingerprint
// has one; e20ed01's is kept to show it encodes as 9623dc6's does.

// startF46b2b7 is the start route's request at f46b2b7, in server.go.
type startF46b2b7 struct {
	RequestID   string `json:"requestId"`
	Agent       string `json:"agent"`
	Dir         string `json:"dir"`
	Name        string `json:"name"`
	Prompt      string `json:"prompt"`
	Effort      string `json:"effort"`
	Role        string `json:"role"`
	Model       string `json:"model"`
	AgentName   string `json:"agentName"`
	Variant     string `json:"variant"`
	EffortLevel string `json:"effortLevel"`
	Local       *struct {
		Thinking    bool     `json:"thinking"`
		Temperature *float64 `json:"temperature"`
	} `json:"local"`
}

// start9623dc6 is the start route's request at 9623dc6, in server.go.
type start9623dc6 struct {
	RequestID   string `json:"requestId"`
	Agent       string `json:"agent"`
	Dir         string `json:"dir"`
	Name        string `json:"name"`
	Prompt      string `json:"prompt"`
	Effort      string `json:"effort"`
	Role        string `json:"role"`
	Model       string `json:"model"`
	AgentName   string `json:"agentName"`
	Variant     string `json:"variant"`
	EffortLevel string `json:"effortLevel"`
	Local       *struct {
		Thinking    bool     `json:"thinking"`
		Temperature *float64 `json:"temperature"`
	} `json:"local"`
	StartRuntime bool `json:"startRuntime"`
}

// localE20ed01 is LocalStart from e20ed01 to today, in start.go.
type localE20ed01 struct {
	Thinking    bool     `json:"thinking"`
	Temperature *float64 `json:"temperature"`
}

// startRequestE20ed01 is StartRequest at e20ed01, in start.go, as it stayed
// to c09a926.
type startRequestE20ed01 struct {
	Agent        string        `json:"agent"`
	Dir          string        `json:"dir"`
	Name         string        `json:"name"`
	Prompt       string        `json:"prompt"`
	Effort       string        `json:"effort"`
	Role         string        `json:"role"`
	Model        string        `json:"model"`
	AgentName    string        `json:"agentName"`
	Variant      string        `json:"variant"`
	EffortLevel  string        `json:"effortLevel"`
	Local        *localE20ed01 `json:"local"`
	StartRuntime bool          `json:"startRuntime"`
	Message      string        `json:"-"`
}

// startE20ed01 is the start route's request at e20ed01, in server.go.
type startE20ed01 struct {
	RequestID string `json:"requestId"`
	startRequestE20ed01
}

// startRequest980e0a3 is StartRequest at 980e0a3, in start.go, as it stayed
// to 327bc4c.
type startRequest980e0a3 struct {
	Agent          string        `json:"agent"`
	Dir            string        `json:"dir"`
	Name           string        `json:"name"`
	Prompt         string        `json:"prompt"`
	Effort         string        `json:"effort"`
	Role           string        `json:"role"`
	Model          string        `json:"model"`
	AgentName      string        `json:"agentName"`
	Variant        string        `json:"variant"`
	EffortLevel    string        `json:"effortLevel"`
	Local          *localE20ed01 `json:"local"`
	PermissionMode string        `json:"permissionMode"`
	CodexSandbox   string        `json:"codexSandbox"`
	CodexApprovals string        `json:"codexApprovals"`
	StartRuntime   bool          `json:"startRuntime"`
	Message        string        `json:"-"`
}

type start980e0a3 struct {
	RequestID string `json:"requestId"`
	startRequest980e0a3
}

// startRequestAd6866a is StartRequest at ad6866a, in start.go, as it is
// today.
type startRequestAd6866a struct {
	Agent          string        `json:"agent"`
	Dir            string        `json:"dir"`
	Name           string        `json:"name"`
	Prompt         string        `json:"prompt"`
	Effort         string        `json:"effort"`
	Role           string        `json:"role"`
	Model          string        `json:"model"`
	AgentName      string        `json:"agentName"`
	Variant        string        `json:"variant"`
	EffortLevel    string        `json:"effortLevel"`
	Local          *localE20ed01 `json:"local"`
	PermissionMode string        `json:"permissionMode,omitempty"`
	CodexSandbox   string        `json:"codexSandbox,omitempty"`
	CodexApprovals string        `json:"codexApprovals,omitempty"`
	StartRuntime   bool          `json:"startRuntime"`
	Message        string        `json:"-"`
}

type startAd6866a struct {
	RequestID string `json:"requestId"`
	startRequestAd6866a
}

// resumeF46b2b7 is the resume route's request at f46b2b7, in server.go.
type resumeF46b2b7 struct {
	RequestID string `json:"requestId"`
	Prompt    string `json:"prompt"`
}

// resume9623dc6 is the resume route's request from 9623dc6 to today, in
// server.go.
type resume9623dc6 struct {
	RequestID    string `json:"requestId"`
	Prompt       string `json:"prompt"`
	StartRuntime bool   `json:"startRuntime"`
}

// as is the fingerprint of the operation kind on id with body as shape held
// it.
func as[T any](t *testing.T, kind, id, body string) string {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return operationFingerprint(kind, id, v)
}

// journaled serves what is retried of what was journaled, and reports whether
// it was answered with the result recorded under key, else its status.
func journaled(t *testing.T, h *hub.Hub, path, key, fingerprint, retried string) (bool, int) {
	t.Helper()
	l := &journalLauncher{
		start: func(context.Context, hub.Launch) (string, error) {
			return "", fmt.Errorf("%w: begun again", hub.ErrLifecycleUnknown)
		},
		resume: func(context.Context, string, string, string) error {
			return fmt.Errorf("%w: begun again", hub.ErrLifecycleUnknown)
		},
	}
	k := testdb.KB(t, testdb.Open(t))
	handler := New(h, k, integrations.NewManager(func() map[string]bool { return nil }), &asked{}, nil,
		map[string]Launcher{"opencode": l, "codex": l}, nil, nil, nil, nil, nil, Page(nil, ""))
	if _, admitted, err := h.BeginLifecycle(key, fingerprint, ""); !admitted || err != nil {
		t.Fatalf("%s: journaling = %v, %v", key, admitted, err)
	}
	if _, err := h.CompleteLifecycle(key, hub.LifecycleResult{SessionID: "ses_" + key, Outcome: "accepted", Status: 202}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, journalRequest(context.Background(), path, strings.TrimSuffix(retried, "}")+`,"requestId":"`+key+`"}`))
	return w.Code == 202 && strings.Contains(w.Body.String(), `"sessionId":"ses_`+key+`"`), w.Code
}

// A start journaled under any shape the start request has had is replayed
// with its recorded result when the same request comes again, and refused
// when it comes again with something that shape could not hold or with
// anything it could hold changed.
func TestAStartReplaysUnderEveryShapeItWasJournaledIn(t *testing.T) {
	cache := testdb.Open(t)
	h := hub.New(testdb.KB(t, cache), cache)
	dir := quotedJSON(t.TempDir())
	openCode := `{"agent":"opencode","dir":` + dir + `,"name":"Fix","prompt":"go","agentName":"build","model":"p/m","variant":"high"}`
	otherPrompt := strings.Replace(openCode, `"go"`, `"go on"`, 1)
	consenting := `{"agent":"codex","dir":` + dir + `,"prompt":"go","model":"gpt-5","variant":"high","startRuntime":true}`
	writing := strings.TrimSuffix(consenting, "}") + `,"codexSandbox":"workspace-write","codexApprovals":"never"}`
	asking := strings.TrimSuffix(consenting, "}") + `,"codexSandbox":"read-only","codexApprovals":"ask"}`
	type retry struct{ journaled, retried string }
	before := []retry{{openCode, openCode}, {openCode, otherPrompt},
		{openCode, strings.TrimSuffix(openCode, "}") + `,"startRuntime":true}`}}
	runtime := append(before[:2:2], retry{consenting, consenting}, retry{consenting, writing},
		retry{consenting, strings.Replace(consenting, `"high"`, `"low"`, 1)})
	permissions := append(runtime[:len(runtime):len(runtime)], retry{writing, writing}, retry{writing, asking}, retry{writing, consenting})
	for _, rev := range []struct {
		name  string
		shape func(*testing.T, string) string
		cases []retry
	}{
		{"f46b2b7", func(t *testing.T, b string) string { return as[startF46b2b7](t, "start", "", b) }, before},
		{"9623dc6", func(t *testing.T, b string) string { return as[start9623dc6](t, "start", "", b) }, runtime},
		{"e20ed01", func(t *testing.T, b string) string { return as[startE20ed01](t, "start", "", b) }, runtime},
		{"980e0a3", func(t *testing.T, b string) string { return as[start980e0a3](t, "start", "", b) }, permissions},
		{"ad6866a", func(t *testing.T, b string) string { return as[startAd6866a](t, "start", "", b) }, permissions},
	} {
		for i, c := range rev.cases {
			key := fmt.Sprintf("%s-%d", rev.name, i)
			replayed, code := journaled(t, h, "/api/sessions", key, rev.shape(t, c.journaled), c.retried)
			if same := c.journaled == c.retried; replayed != same || !same && code != 409 {
				t.Errorf("%s: journaled %s under %s, retried %s: replayed %v, %d; want replayed %v, else 409", key, c.journaled, rev.name, c.retried, replayed, code, same)
			}
		}
	}
}

// A reopen journaled under any shape the resume request has had is replayed
// with its recorded result when the same request comes again, and refused
// when it comes again with something that shape could not hold or with
// anything it could hold changed.
func TestAReopenReplaysUnderEveryShapeItWasJournaledIn(t *testing.T) {
	cache := testdb.Open(t)
	h := hub.New(testdb.KB(t, cache), cache)
	const id = "ses_closed"
	saying := `{"prompt":"carry on"}`
	consenting := `{"prompt":"carry on","startRuntime":true}`
	type retry struct{ journaled, retried string }
	for _, rev := range []struct {
		name  string
		shape func(*testing.T, string) string
		cases []retry
	}{
		{"f46b2b7", func(t *testing.T, b string) string { return as[resumeF46b2b7](t, "resume", id, b) },
			[]retry{{saying, saying}, {saying, `{"prompt":"stop"}`}, {saying, consenting}}},
		{"9623dc6", func(t *testing.T, b string) string { return as[resume9623dc6](t, "resume", id, b) },
			[]retry{{saying, saying}, {saying, consenting}, {consenting, consenting}, {consenting, saying}}},
	} {
		for i, c := range rev.cases {
			key := fmt.Sprintf("%s-%d", rev.name, i)
			replayed, code := journaled(t, h, "/api/archive/"+id+"/resume", key, rev.shape(t, c.journaled), c.retried)
			if same := c.journaled == c.retried; replayed != same || !same && code != 409 {
				t.Errorf("%s: journaled %s under %s, retried %s: replayed %v, %d; want replayed %v, else 409", key, c.journaled, rev.name, c.retried, replayed, code, same)
			}
		}
	}
}

// e20ed01 moved the start request into StartRequest without moving any
// request's fingerprint, so 9623dc6's shape stands for both.
func TestE20ed01FingerprintsAStartAs9623dc6Did(t *testing.T) {
	for _, body := range filledStarts(t) {
		if moved, was := as[startE20ed01](t, "start", "", body), as[start9623dc6](t, "start", "", body); moved != was {
			t.Errorf("%s: e20ed01 %s, 9623dc6 %s", body, moved, was)
		}
	}
}

// filledStarts are start requests as today's shape encodes them: one with
// nothing set, one for each field of it set alone, and one with all set.
func filledStarts(t *testing.T) []string {
	t.Helper()
	typ := reflect.TypeFor[startRequestAd6866a]()
	fill := func(v reflect.Value) {
		switch v.Kind() {
		case reflect.String:
			v.SetString("x")
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			v.Elem().Field(0).SetBool(true)
			half := 0.5
			v.Elem().Field(1).Set(reflect.ValueOf(&half))
		default:
			t.Fatalf("no sample for a %s", v.Kind())
		}
	}
	encode := func(r startRequestAd6866a) string {
		b, err := json.Marshal(startAd6866a{startRequestAd6866a: r})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	out := []string{encode(startRequestAd6866a{})}
	var all startRequestAd6866a
	for i := range typ.NumField() {
		var one startRequestAd6866a
		fill(reflect.ValueOf(&one).Elem().Field(i))
		fill(reflect.ValueOf(&all).Elem().Field(i))
		out = append(out, encode(one))
	}
	return append(out, encode(all))
}

// A request today's StartRequest encodes as the newest frozen shape did keeps
// its fingerprint: each of filledStarts, read into StartRequest with no field
// left over, is fingerprinted as that shape fingerprinted it. A field added,
// renamed, retyped or reordered so that an unchanged request encodes
// otherwise fails this, and needs that shape frozen as an earlier one, with
// startRequestAd6866a and this test moved on to the new one.
func TestAnUnchangedStartRequestKeepsItsFingerprint(t *testing.T) {
	for _, body := range filledStarts(t) {
		read := json.NewDecoder(strings.NewReader(body))
		read.DisallowUnknownFields()
		var in struct {
			RequestID string `json:"requestId"`
			StartRequest
		}
		if err := read.Decode(&in); err != nil {
			t.Errorf("%s: today's StartRequest cannot read it: %v", body, err)
			continue
		}
		if got, want := startFingerprints(in.StartRequest)[0], as[startAd6866a](t, "start", "", body); got != want {
			t.Errorf("%s: fingerprinted %s today, %s as ad6866a did", body, got, want)
		}
	}
}
