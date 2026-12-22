package kb

import (
	"slices"
	"strconv"
)

// Levels of a Problem.
const (
	ProblemError   = "error"
	ProblemWarning = "warning"
)

// Problem is something Check found in a workflow.
type Problem struct {
	// Level is ProblemError, which keeps a run from starting, or ProblemWarning.
	Level string `json:"level"`
	// Node or Edge is what it is about, each empty when it is about neither.
	Node string `json:"node,omitempty"`
	Edge string `json:"edge,omitempty"`
	Text string `json:"text"`
}

// Check returns what is wrong with w against what the knowledge base holds:
// errors first, then warnings, each in the order of the workflow's nodes or
// edges. It returns an empty list for a workflow that is sound.
func Check(w Workflow, k Knowledge) []Problem {
	c := checker{w: w, k: k}
	c.errors()
	c.warnings()
	return append([]Problem{}, c.found...)
}

// Problems returns what Check says of each workflow k holds, by workflow.
func (k Knowledge) Problems() map[string][]Problem {
	out := map[string][]Problem{}
	for _, w := range k.Workflows {
		out[w.ID] = Check(w, k)
	}
	return out
}

type checker struct {
	w                    Workflow
	k                    Knowledge
	found                []Problem
	reportedLibraryError bool
}

func (c *checker) add(level, node, edge, text string) {
	c.found = append(c.found, Problem{Level: level, Node: node, Edge: edge, Text: text})
}

func (c *checker) node(id string) (Node, bool) {
	i := slices.IndexFunc(c.w.Nodes, func(n Node) bool { return n.ID == id })
	if i < 0 {
		return Node{}, false
	}
	return c.w.Nodes[i], true
}

// end reports whether the node by that ID is an end.
func (c *checker) end(id string) bool {
	n, _ := c.node(id)
	return n.End != ""
}

// name is how a node is called in a problem: its label, or its ID without one.
func (c *checker) name(id string) string {
	if n, ok := c.node(id); ok && n.Label != "" {
		return strconv.Quote(n.Label)
	}
	return strconv.Quote(id)
}

func (c *checker) edgeName(e Edge) string {
	return "The edge from " + c.name(e.From) + " to " + c.name(e.To)
}

func (c *checker) handoff(id string) (Handoff, bool) {
	i := slices.IndexFunc(c.k.Handoffs, func(h Handoff) bool { return h.ID == id })
	if i < 0 {
		return Handoff{}, false
	}
	return c.k.Handoffs[i], true
}

func (c *checker) phrase(id string) (Phrase, bool) {
	i := slices.IndexFunc(c.k.Phrases, func(p Phrase) bool { return p.ID == id })
	if i < 0 {
		return Phrase{}, false
	}
	return c.k.Phrases[i], true
}

// A stale library says nothing about which names still exist. Report it
// once per workflow, only if this workflow needs a definition.
func (c *checker) libraryAvailable() bool {
	if c.k.LibraryError == "" {
		return true
	}
	if !c.reportedLibraryError {
		c.add(ProblemError, "", "", "Cannot confirm the agents and skills this workflow needs. Check Settings → Library.")
		c.reportedLibraryError = true
	}
	return false
}

// unknownSkills returns the names a text writes as {{skills.name}} that no
// skill the knowledge base has goes by, each once, in the order first written.
func (c *checker) unknownSkills(text string) []string {
	var out []string
	for _, name := range SkillNames(text) {
		if !c.libraryAvailable() {
			break
		}
		if !slices.ContainsFunc(c.k.Skills, func(s Skill) bool { return s.Name == name }) {
			out = append(out, name)
		}
	}
	return out
}

// reach returns the nodes that edges lead to from the starting nodes, by a
// path of one edge or more, and the starting nodes themselves when from is
// true.
func (c *checker) reach(start []string, from bool) map[string]bool {
	seen := map[string]bool{}
	todo := start
	if from {
		for _, id := range start {
			seen[id] = true
		}
	}
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, e := range c.w.Edges {
			if e.From == id && !seen[e.To] {
				seen[e.To] = true
				todo = append(todo, e.To)
			}
		}
	}
	return seen
}

// handoffsInto returns the handoffs that arrive at a node: those of the edges
// that end there, and the opening one at the entry.
func (c *checker) handoffsInto(id string) []Handoff {
	var in []Handoff
	for _, e := range c.w.Edges {
		if h, ok := c.handoff(e.Handoff); ok && e.To == id {
			in = append(in, h)
		}
	}
	if h, ok := c.handoff(c.w.Opening); ok && id == c.w.Entry {
		in = append(in, h)
	}
	return in
}

func (c *checker) errors() {
	w := c.w
	entry, entryOK := c.node(w.Entry)
	switch {
	case w.Entry == "":
		c.add(ProblemError, "", "", "The workflow has no entry node.")
	case !entryOK:
		c.add(ProblemError, "", "", "The entry is not a node of the workflow.")
	case entry.End != "":
		c.add(ProblemError, "", "", "The entry is an end.")
	default:
		reached := c.reach([]string{w.Entry}, true)
		for _, n := range w.Nodes {
			if !reached[n.ID] {
				c.add(ProblemError, n.ID, "", "The node "+c.name(n.ID)+" cannot be reached from the entry.")
			}
		}
	}

	for _, n := range w.Nodes {
		if n.ReviewPasses != 0 {
			c.checkReview(n)
		}
		id := w.ProfileFor(n)
		i := slices.IndexFunc(c.k.Profiles, func(p Profile) bool { return p.ID == id })
		switch {
		case n.End != "":
		case id == "":
			c.add(ProblemError, n.ID, "", "The node "+c.name(n.ID)+" has no profile.")
		case i < 0:
			c.add(ProblemError, n.ID, "", "The profile of the node "+c.name(n.ID)+" is gone.")
		default:
			p := c.k.Profiles[i]
			if name := p.AgentDefinition; name != "" && c.libraryAvailable() && !slices.ContainsFunc(c.k.AgentDefinitions, func(a AgentDefinition) bool { return a.Name == name }) {
				c.add(ProblemError, n.ID, "", "The profile "+strconv.Quote(p.Name)+" names the agent "+strconv.Quote(name)+", which does not exist.")
			}
		}
		for _, name := range c.unknownSkills(n.Instructions) {
			c.add(ProblemError, n.ID, "", "The instructions of the node "+c.name(n.ID)+" name the skill "+strconv.Quote(name)+", which does not exist.")
		}
	}
	for _, e := range w.Edges {
		switch h, ok := c.handoff(e.Handoff); {
		case e.Handoff == "" && !c.end(e.To):
			c.add(ProblemError, "", e.ID, c.edgeName(e)+" has no handoff.")
		case e.Handoff != "" && !ok:
			c.add(ProblemError, "", e.ID, "The handoff of the edge from "+c.name(e.From)+" to "+c.name(e.To)+" is gone.")
		default:
			for _, name := range c.unknownSkills(h.Text) {
				c.add(ProblemError, "", e.ID, "The handoff of the edge from "+c.name(e.From)+" to "+c.name(e.To)+" names the skill "+strconv.Quote(name)+", which does not exist.")
			}
		}
	}
	for _, e := range w.Edges {
		if _, ok := c.phrase(e.When); e.When != "" && !ok {
			c.add(ProblemError, "", e.ID, "The phrase the edge from "+c.name(e.From)+" to "+c.name(e.To)+" waits on is gone.")
		}
	}
	if h, ok := c.handoff(w.Opening); w.Opening != "" && !ok {
		c.add(ProblemError, "", "", "The opening handoff is gone.")
	} else {
		for _, name := range c.unknownSkills(h.Text) {
			c.add(ProblemError, "", "", "The opening handoff names the skill "+strconv.Quote(name)+", which does not exist.")
		}
	}

	for i, a := range w.Nodes {
		if !a.Gather {
			continue
		}
		fromA := c.reach([]string{a.ID}, false)
		for _, b := range w.Nodes[i+1:] {
			if b.Gather && fromA[b.ID] && c.reach([]string{b.ID}, false)[a.ID] {
				c.add(ProblemError, a.ID, "", "The gathering nodes "+c.name(a.ID)+" and "+c.name(b.ID)+" would each wait on the other for ever.")
			}
		}
	}
}

func (c *checker) checkReview(n Node) {
	var escalation Edge
	for _, e := range c.w.Edges {
		if e.From == n.ID && e.ID == n.ReviewEscalation {
			escalation = e
		}
	}
	if escalation.ID == "" || escalation.When == "" || escalation.To == n.ID {
		c.add(ProblemError, n.ID, "", "Choose an outgoing escalation handoff with the changes-requested phrase and a different destination step.")
		return
	}
	if !c.end(escalation.To) && escalation.Then == ThenStop {
		c.add(ProblemError, n.ID, escalation.ID, "Use Ask Me on the escalation handoff so the decision is kept if its edge limit is reached.")
	}
	if dst, _ := c.node(escalation.To); dst.End == EndSuccess {
		c.add(ProblemError, n.ID, "", "Unresolved reviews must go to a decision step or a failure end.")
	}
	if slices.ContainsFunc(c.w.Edges, func(e Edge) bool { return e.From == n.ID && e.When == "" }) {
		c.add(ProblemError, n.ID, "", "Each handoff out of a review step needs a verdict phrase.")
	}
	if !slices.ContainsFunc(c.w.Edges, func(e Edge) bool {
		return e.From == n.ID && e.ID != escalation.ID && e.When == escalation.When && e.To != escalation.To
	}) {
		c.add(ProblemError, n.ID, "", "The review needs a rework handoff with the same phrase as escalation and a different destination.")
	}
	if !slices.ContainsFunc(c.w.Edges, func(e Edge) bool { return e.From == n.ID && e.When != "" && e.When != escalation.When }) {
		c.add(ProblemError, n.ID, "", "The review needs an approval handoff with its own phrase.")
	}
}

// asks reports whether any of the handoffs asks for a phrase the knowledge
// base has, and whether one asks for the phrase named.
func (c *checker) asks(in []Handoff, name string) (some, named bool) {
	for _, h := range in {
		for _, n := range PhraseNames(h.Text) {
			if !slices.ContainsFunc(c.k.Phrases, func(p Phrase) bool { return p.Name == n }) {
				continue
			}
			some = true
			named = named || n == name
		}
	}
	return some, named
}

func (c *checker) warnings() {
	for _, e := range c.w.Edges {
		if source, _ := c.node(e.From); source.ReviewPasses > 0 {
			continue
		}
		if p, ok := c.phrase(e.When); ok {
			if _, named := c.asks(c.handoffsInto(e.From), p.Name); !named {
				c.add(ProblemWarning, "", e.ID, c.edgeName(e)+" waits on the phrase "+strconv.Quote(p.Name)+", which no handoff into "+c.name(e.From)+" asks for, so it can never go.")
			}
		}
	}
	for _, n := range c.w.Nodes {
		into := 0
		for _, e := range c.w.Edges {
			if e.To == n.ID {
				into++
			}
		}
		if n.Gather && into < 2 {
			c.add(ProblemWarning, n.ID, "", "The gathering node "+c.name(n.ID)+" has fewer than two edges into it.")
		}
	}
	for _, e := range c.w.Edges {
		if some, _ := c.asks(c.handoffsInto(e.From), ""); e.When == "" && some {
			c.add(ProblemWarning, "", e.ID, c.edgeName(e)+" goes whatever the answer, though a handoff into "+c.name(e.From)+" asks for a phrase.")
		}
	}
	if _, ok := c.node(c.w.Entry); ok {
		reached := c.reach([]string{c.w.Entry}, true)
		if !slices.ContainsFunc(c.w.Nodes, func(n Node) bool { return n.End != "" && reached[n.ID] }) {
			c.add(ProblemWarning, "", "", "No end can be reached from the entry, so a run cannot say how it ended.")
		}
	}
	if !slices.ContainsFunc(c.w.Nodes, func(n Node) bool { return n.End != "" }) {
		return
	}
	for _, n := range c.w.Nodes {
		if n.End != "" || slices.ContainsFunc(c.w.Edges, func(e Edge) bool { return e.From == n.ID && e.When == "" }) {
			continue
		}
		for _, name := range c.unheard(n.ID) {
			c.add(ProblemWarning, n.ID, "", "The node "+c.name(n.ID)+" is asked for the phrase "+strconv.Quote(name)+", which no edge out of it waits on, so a response that ends with it will be held.")
		}
	}
	for _, n := range c.w.Nodes {
		if n.End == "" && !slices.ContainsFunc(c.w.Edges, func(e Edge) bool { return e.From == n.ID }) {
			c.add(ProblemWarning, n.ID, "", "The node "+c.name(n.ID)+" has no edge out of it, so its response will be held.")
		}
	}
}

// unheard returns the names of the phrases the knowledge base has that a
// handoff into a node asks for and no edge out of it waits on, each once, in
// the order asked.
func (c *checker) unheard(id string) []string {
	var out []string
	for _, h := range c.handoffsInto(id) {
		for _, name := range PhraseNames(h.Text) {
			waited := slices.ContainsFunc(c.w.Edges, func(e Edge) bool {
				p, ok := c.phrase(e.When)
				return e.From == id && ok && p.Name == name
			})
			if !waited && !slices.Contains(out, name) && slices.ContainsFunc(c.k.Phrases, func(p Phrase) bool { return p.Name == name }) {
				out = append(out, name)
			}
		}
	}
	return out
}
