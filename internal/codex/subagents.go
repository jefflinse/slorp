package codex

import (
	"log/slog"
	"time"

	"github.com/jefflinse/slorp/internal/hub"
)

// spawned is what a parent's spawn call says of a child it started.
type spawned struct {
	prompt, model, effort string
}

// child is what the adapter keeps of a subagent's thread beyond its record.
type childState struct {
	startedAt, activeAt time.Time
	doing               string
	tools               int
	done                bool
	failed              bool
	report              string
	reported            bool
}

// subagentItem notes what an item says of subagents: a spawn call's task
// prompt for each child it started, and a child's own work.
func (a *Adapter) subagentItem(r *record, it item) {
	if it.Type == itemCollab && it.Tool == "spawnAgent" && it.Prompt != nil {
		for _, id := range it.ReceiverThreadIDs {
			a.spawns[id] = spawned{prompt: *it.Prompt, model: str(it.Model), effort: str(it.ReasoningEffort)}
			if a.threads[id] == nil {
				a.find(id)
			}
		}
	}
	if r.own != child {
		return
	}
	cs := a.childOf(r)
	cs.activeAt = time.Now()
	switch it.Type {
	case itemAgent:
		if it.Text != "" {
			cs.doing = head(it.Text, 300)
		}
	case itemCommand, itemFileChange, "mcpToolCall", "webSearch":
		if !it.finished() {
			cs.tools++
		}
	}
}

func (a *Adapter) childOf(r *record) *childState {
	if r.childState == nil {
		r.childState = &childState{startedAt: time.Now()}
		if r.meta.CreatedAt > 0 {
			r.childState.startedAt = time.Unix(r.meta.CreatedAt, 0)
		}
	}
	return r.childState
}

// subagentTurn notes a child's turn starting or ending; an ended one's final
// answer is its report, kept for its root.
func (a *Adapter) subagentTurn(r *record, completed bool, tu turn) {
	if r.own != child {
		return
	}
	cs := a.childOf(r)
	if !completed {
		cs.done, cs.failed = false, false
		return
	}
	cs.done, cs.failed = true, tu.Status == "failed"
	if v := r.tx.view(); v.reply != "" {
		cs.report = v.reply
	}
	a.retain(r)
}

// retain keeps a finished child's report with its root session.
func (a *Adapter) retain(r *record) {
	root := a.root(r)
	if root == nil || !root.own.shown() || root.refreshed != a.gen {
		return
	}
	sub := a.subagent(r)
	report := &hub.SubagentReport{Prompt: a.spawns[r.id].prompt, Report: r.childState.report, Handed: r.childState.report != ""}
	a.revision++
	if err := a.Hub.UpsertSubagent(Agent, root.id, time.Now().UnixNano()+a.revision, sub, report); err != nil {
		slog.Warn("keeping a Codex subagent's report", "session_id", root.id, "subagent", r.id, "error", err)
	}
}

// subagent is how a child thread stands, as the hub shows subagents.
func (a *Adapter) subagent(r *record) hub.Subagent {
	cs := a.childOf(r)
	sp := a.spawns[r.id]
	sub := hub.Subagent{ID: r.id, Type: "agent", Description: str(r.meta.AgentNickname), Model: r.meta.Model, Effort: str(r.meta.ReasoningEffort),
		StartedAt: cs.startedAt, ActiveAt: cs.activeAt, Tools: cs.tools, Doing: cs.doing, Used: a.used(r), Done: cs.done}
	if role := str(r.meta.AgentRole); role != "" {
		sub.Type = role
	}
	if sub.Description == "" {
		sub.Description = head(sp.prompt, 80)
	}
	if sub.Model == "" {
		sub.Model = sp.model
	}
	if sub.Effort == "" {
		sub.Effort = sp.effort
	}
	if p := a.threads[r.parent]; p != nil && p.own == child {
		sub.ParentID = p.id
	}
	for p := r; p != nil && p.own == child; p = a.threads[p.parent] {
		sub.Depth++
	}
	switch {
	case cs.done && cs.failed:
		sub.Status = "failed"
	case cs.done:
		sub.Status = "completed"
	case r.meta.Status.Type == statusActive && (r.meta.Status.has(flagApproval) || r.meta.Status.has(flagInput)):
		sub.Status = "waiting"
	case r.meta.Status.Type == statusActive:
		sub.Status = "running"
	default:
		sub.Status = "idle"
	}
	return sub
}

// fillSubagents tells a root session how its descendants stand.
func (a *Adapter) fillSubagents(r *record, s *hub.Session) {
	var live []hub.Subagent
	var walk func(*record)
	walk = func(p *record) {
		for _, id := range p.children {
			if c := a.threads[id]; c != nil && c.own == child {
				live = append(live, a.subagent(c))
				walk(c)
			}
		}
	}
	walk(r)
	if live != nil || len(s.Subagents) > 0 {
		s.Delegated(live)
	}
}
