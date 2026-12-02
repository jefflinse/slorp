package codex

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// request is one prompt the app server put to its clients, waiting for an
// answer from whichever gives one first.
type request struct {
	gen    int
	id     json.RawMessage
	method string
	thread string
	itemID string
	params json.RawMessage
	// answerable is whether Slorp may answer it, and deny what a Deny
	// sends: "decline", "cancel", or empty for none.
	answerable bool
	deny       string
	pending    hub.Pending
	// shown is the hub's id for it once it is on show.
	shown string
	// terminal is set once the hub said Slorp will not answer it.
	terminal bool
}

// queue is a root session's unresolved requests, in the order they came.
// At most one is on show.
type queue struct {
	items []*request
	shown *request
}

func (q *queue) len() int {
	if q == nil {
		return 0
	}
	return len(q.items)
}

func (q *queue) remove(r *request) {
	q.items = slices.DeleteFunc(q.items, func(x *request) bool { return x == r })
	if q.shown == r {
		q.shown = nil
	}
}

func (q *queue) find(gen int, id json.RawMessage) *request {
	for _, r := range q.items {
		if r.gen == gen && string(r.id) == string(id) {
			return r
		}
	}
	return nil
}

// next is the one to show: the oldest Slorp may answer, else the oldest.
func (q *queue) next() *request {
	for _, r := range q.items {
		if r.answerable && !r.terminal {
			return r
		}
	}
	if len(q.items) > 0 {
		return q.items[0]
	}
	return nil
}

var answeredRequests = map[string]bool{
	"item/commandExecution/requestApproval": true,
	"item/fileChange/requestApproval":       true,
	"item/permissions/requestApproval":      true,
	"item/tool/requestUserInput":            true,
	"mcpServer/elicitation/request":         true,
}

// request takes in a prompt from the app server. One Slorp does not know is
// left unanswered: an error could be taken as the answer.
func (a *Adapter) request(m message) {
	if !answeredRequests[m.Method] {
		return
	}
	var base struct {
		ThreadID string `json:"threadId"`
		ItemID   string `json:"itemId"`
	}
	if json.Unmarshal(m.Params, &base) != nil || base.ThreadID == "" {
		return
	}
	r := a.threads[base.ThreadID]
	if r == nil {
		a.keep(base.ThreadID, m)
		return
	}
	root := a.root(r)
	if root == nil {
		return
	}
	if root.requests.find(a.gen, m.ID) != nil {
		return
	}
	req := &request{gen: a.gen, id: m.ID, method: m.Method, thread: r.id, itemID: base.ItemID, params: m.Params}
	if r != root {
		req.pending.AgentID = r.id
	}
	a.classify(req, r)
	root.requests.items = append(root.requests.items, req)
	a.update(root)
}

// Known members of a command approval's params. Any other with a value makes
// the request one only the terminal answers.
var commandFields = map[string]bool{
	"threadId": true, "turnId": true, "itemId": true, "startedAtMs": true, "kind": true, "command": true, "cwd": true,
	"reason": true, "approvalId": true, "networkApprovalContext": true, "additionalPermissions": true,
	"availableDecisions": true, "environmentId": true, "commandActions": true,
	"proposedExecpolicyAmendment": true, "proposedNetworkPolicyAmendments": true,
}

var fileChangeFields = map[string]bool{
	"threadId": true, "turnId": true, "itemId": true, "startedAtMs": true, "reason": true, "grantRoot": true,
}

// unknown reports whether params carry a member not in known with a value.
func unknown(params json.RawMessage, known map[string]bool) bool {
	var all map[string]json.RawMessage
	if json.Unmarshal(params, &all) != nil {
		return true
	}
	for k, v := range all {
		if !known[k] && string(v) != "null" {
			return true
		}
	}
	return false
}

func null(v json.RawMessage) bool { return len(v) == 0 || string(v) == "null" }

// decisions reads availableDecisions: the plain ones by name. sent is false
// when the request carries no list.
func decisions(raw json.RawMessage) (plain map[string]bool, sent bool) {
	if null(raw) {
		return nil, false
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return map[string]bool{}, true
	}
	plain = map[string]bool{}
	for _, d := range list {
		var name string
		if json.Unmarshal(d, &name) == nil {
			plain[name] = true
		}
	}
	return plain, true
}

// classify decides what Slorp shows of a request and whether it may answer
// it: only when the page shows everything the answer authorizes.
func (a *Adapter) classify(req *request, r *record) {
	p := &req.pending
	switch req.method {
	case "item/commandExecution/requestApproval":
		var in struct {
			Kind                   *string         `json:"kind"`
			Command                string          `json:"command"`
			Cwd                    string          `json:"cwd"`
			Reason                 *string         `json:"reason"`
			ApprovalID             json.RawMessage `json:"approvalId"`
			NetworkApprovalContext json.RawMessage `json:"networkApprovalContext"`
			AdditionalPermissions  json.RawMessage `json:"additionalPermissions"`
			AvailableDecisions     json.RawMessage `json:"availableDecisions"`
		}
		_ = json.Unmarshal(req.params, &in)
		p.Tool, p.Summary = "Bash", head(in.Command, 300)
		p.Input = in.Command
		if in.Cwd != "" {
			p.Input += "\n\nin " + in.Cwd
		}
		if reason := str(in.Reason); reason != "" {
			p.Input += "\n\n" + reason
		}
		if network := !null(in.NetworkApprovalContext); network {
			p.Input += "\n\nIt asks for network access."
		}
		plain, sent := decisions(in.AvailableDecisions)
		kind := str(in.Kind)
		req.answerable = (kind == "" || kind == "command") && strings.TrimSpace(in.Command) != "" &&
			null(in.ApprovalID) && null(in.NetworkApprovalContext) && null(in.AdditionalPermissions) &&
			(!sent || plain["accept"]) && !unknown(req.params, commandFields)
		switch {
		case !sent || plain["decline"]:
			req.deny = "decline"
		case plain["cancel"]:
			req.deny, p.DenyLabel = "cancel", "Deny and stop the turn"
		}
	case "item/fileChange/requestApproval":
		var in struct {
			Reason    *string         `json:"reason"`
			GrantRoot json.RawMessage `json:"grantRoot"`
		}
		_ = json.Unmarshal(req.params, &in)
		p.Tool, p.Summary = "Edit", "a file change"
		var diff strings.Builder
		var paths []string
		if it, ok := a.fileChange(r, req.itemID); ok {
			for _, c := range it.Changes {
				paths = append(paths, c.Path)
				diff.WriteString(c.Path + "\n" + c.Diff + "\n")
			}
		}
		if len(paths) > 0 {
			p.Summary = head(strings.Join(paths, ", "), 300)
		}
		p.Input = strings.TrimSpace(diff.String())
		if reason := str(in.Reason); reason != "" {
			p.Input = strings.TrimSpace(p.Input + "\n\n" + reason)
		}
		if !null(in.GrantRoot) {
			p.Input = strings.TrimSpace(p.Input + "\n\nIt asks to write anywhere under " + strings.Trim(string(in.GrantRoot), `"`) + " for the rest of the session.")
		}
		if p.Input == "" {
			p.Input = "Codex wants to change files; the change is shown in the terminal."
		}
		req.answerable = null(in.GrantRoot) && strings.TrimSpace(diff.String()) != "" && !unknown(req.params, fileChangeFields)
		req.deny = "decline"
	case "item/tool/requestUserInput":
		var in struct {
			Questions []struct {
				Header   string `json:"header"`
				Question string `json:"question"`
				IsOther  bool   `json:"isOther"`
				Options  []struct {
					Label       string `json:"label"`
					Description string `json:"description"`
				} `json:"options"`
			} `json:"questions"`
		}
		_ = json.Unmarshal(req.params, &in)
		type option struct {
			Label       string `json:"label"`
			Description string `json:"description,omitempty"`
		}
		type question struct {
			Header   string   `json:"header,omitempty"`
			Question string   `json:"question"`
			Options  []option `json:"options"`
			Custom   bool     `json:"custom,omitempty"`
		}
		var qs []question
		for _, q := range in.Questions {
			out := question{Header: q.Header, Question: q.Question, Custom: q.IsOther}
			for _, o := range q.Options {
				out.Options = append(out.Options, option(o))
			}
			qs = append(qs, out)
		}
		b, _ := json.Marshal(map[string]any{"questions": qs})
		p.Tool, p.Question, p.Ordered, p.Input = "Question", true, true, string(b)
		if len(qs) > 0 {
			p.Summary = head(qs[0].Question, 300)
		}
		// Questions are answered in the terminal until answering them from
		// the page has been tried against Codex.
		req.answerable = false
	case "item/permissions/requestApproval":
		p.Tool, p.Summary, p.Input = "Permissions", "more permissions", "Codex asks for more permissions; answer in the terminal."
	case "mcpServer/elicitation/request":
		p.Tool, p.Summary, p.Input = "MCP", "a form from a tool", "A tool asks for input; answer in the terminal."
	}
	p.NoDeny, p.NoDismiss, p.NoDenyNote = req.deny == "", true, true
}

// fileChange finds the file change item a request is about in the
// transcripts of the thread that asked.
func (a *Adapter) fileChange(r *record, itemID string) (item, bool) {
	if it, ok := r.tx.find(itemID); ok && it.Type == itemFileChange {
		return it, true
	}
	return item{}, false
}

// itemSeen offers again the requests a newly seen file change answers for.
func (a *Adapter) itemSeen(r *record, it item) {
	if it.Type != itemFileChange {
		return
	}
	root := a.root(r)
	if root == nil {
		return
	}
	for _, req := range root.requests.items {
		if req.itemID == it.ID && req.thread == r.id && !req.answerable && root.requests.shown != req {
			req.pending = hub.Pending{AgentID: req.pending.AgentID}
			a.classify(req, r)
		}
	}
}

// show puts the next request of a root session in front of the user, when
// none is.
func (a *Adapter) show(root *record) {
	q := root.requests
	if a.c == nil || !root.own.shown() || root.refreshed != a.gen || q.shown != nil {
		return
	}
	req := q.next()
	if req == nil {
		return
	}
	p := a.Hub.Ask(Agent, root.id, req.pending, req.answerable && !req.terminal)
	req.shown, q.shown = p.ID, req
	if p.Answerable {
		epoch := root.epoch
		go a.await(root, req, p.ID, epoch)
	}
}

// await waits for the user's decision on a request on show.
func (a *Adapter) await(root *record, req *request, id string, epoch int) {
	for {
		dec, ok := a.Hub.Await(context.Background(), id, 20*time.Second)
		if ok {
			a.post(func() { a.decided(root, req, epoch, dec) })
			return
		}
		select {
		case <-a.stopped:
			return
		default:
		}
	}
}

// decided sends the user's decision for the request it was made for, if
// that request is still the one on show.
func (a *Adapter) decided(root *record, req *request, epoch int, dec hub.Decision) {
	q := root.requests
	if a.threads[root.id] != root || root.epoch != epoch || q.shown != req || req.gen != a.gen || a.c == nil {
		return
	}
	switch dec.Behavior {
	case hub.Allow:
		a.respond(req.id, map[string]any{"decision": "accept"})
	case hub.Deny:
		if req.deny == "" {
			return
		}
		a.respond(req.id, map[string]any{"decision": req.deny})
	default:
		// Slorp is not to answer it after all; it waits for the terminal.
		req.terminal = true
		q.shown = nil
		a.show(root)
		return
	}
	q.remove(req)
	a.update(root)
}

// resolved handles a request answered by any client.
func (a *Adapter) resolved(ev resolvedEvent) {
	r := a.threads[ev.ThreadID]
	root := a.root(r)
	if root == nil {
		return
	}
	req := root.requests.find(a.gen, ev.RequestID)
	if req == nil {
		return
	}
	if root.requests.shown == req {
		a.Hub.Done(req.shown)
	}
	root.requests.remove(req)
	a.update(root)
}

// requestsGone takes down what a record had on show and forgets its queue:
// the app server offers what is still pending again on the next subscribe.
func (a *Adapter) requestsGone(r *record) {
	if r.requests == nil {
		return
	}
	if r.requests.shown != nil && r.requests.shown.shown != "" {
		a.Hub.Done(r.requests.shown.shown)
	}
	r.requests.items, r.requests.shown = nil, nil
}
