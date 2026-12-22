package kb

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PhraseLimit is how long a phrase's text may be, in runes.
const PhraseLimit = 200

var phraseName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// Phrase is a line of text a handoff asks a session to end its response with.
// A handoff writes one as {{phrases.name}}.
type Phrase struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
}

// AddPhrase keeps a new phrase and returns its ID. It needs a name of
// lower-case letters, digits and underscores, starting with a letter, that no
// other phrase has, and a one-line text of at most PhraseLimit runes that no
// other phrase has, whatever the case.
func (s *Store) AddPhrase(p Phrase) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.ID = ""
	err := s.update(func(f *file) error {
		var err error
		if p, err = f.checkedPhrase(p); err != nil {
			return err
		}
		f.Seq++
		p.ID = "ph" + strconv.Itoa(f.Seq)
		f.Knowledge.Phrases = append(f.Knowledge.Phrases, p)
		return nil
	})
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

// EditPhrase changes the phrase with that ID as edit says, and keeps what
// comes of it as AddPhrase would. A phrase's text may always be changed; its
// name may not while a handoff's text names it or a workflow's edge waits
// on it. Nothing is kept when edit fails.
func (s *Store) EditPhrase(id string, edit func(*Phrase) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *file) error {
		i := slices.IndexFunc(f.Knowledge.Phrases, func(o Phrase) bool { return o.ID == id })
		if i < 0 {
			return errors.New("no such phrase")
		}
		was := f.Knowledge.Phrases[i]
		p := was
		if err := edit(&p); err != nil {
			return err
		}
		p.ID = id
		p, err := f.checkedPhrase(p)
		if err != nil {
			return err
		}
		if p.Name != was.Name {
			if err := f.phraseUnused(was); err != nil {
				return err
			}
		}
		f.Knowledge.Phrases[i] = p
		return nil
	})
}

// RemovePhrase deletes a phrase that no handoff's text names and no
// workflow's edge waits on.
func (s *Store) RemovePhrase(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *file) error {
		i := slices.IndexFunc(f.Knowledge.Phrases, func(o Phrase) bool { return o.ID == id })
		if i < 0 {
			return errors.New("no such phrase")
		}
		if err := f.phraseUnused(f.Knowledge.Phrases[i]); err != nil {
			return err
		}
		f.Knowledge.Phrases = slices.Delete(f.Knowledge.Phrases, i, i+1)
		return nil
	})
}

// PhraseNames returns the names a handoff's text writes as {{phrases.name}},
// each once, in the order first written. A name with a hyphen, which no
// phrase can have, is left out.
func PhraseNames(text string) []string {
	names := []string{}
	ExpandVariables(text, func(name string) (string, bool) {
		if n, ok := strings.CutPrefix(name, "phrases."); ok && !strings.Contains(n, "-") && !slices.Contains(names, n) {
			names = append(names, n)
		}
		return "", false
	})
	return names
}

var variable = regexp.MustCompile(`\{\{` + jsSpace + `*(\w+(?:\.[\w-]+)?)` + jsSpace + `*\}\}`)

// jsSpace is JavaScript's \s, written out.
const jsSpace = `[\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]`

// ExpandVariables returns text with each {{name}} or {{group.name}} that
// resolve answers for replaced by its answer, in one pass, so an answer is
// never looked at again. A name resolve does not answer for is left as
// written. The pattern is the page's, with \s as JavaScript has it.
func ExpandVariables(text string, resolve func(name string) (string, bool)) string {
	return variable.ReplaceAllStringFunc(text, func(match string) string {
		if value, ok := resolve(variable.FindStringSubmatch(match)[1]); ok {
			return value
		}
		return match
	})
}

// phraseUnused returns an error naming a handoff whose text names the phrase,
// or a workflow whose edge waits on it.
func (f *file) phraseUnused(p Phrase) error {
	for _, h := range f.Knowledge.Handoffs {
		if slices.Contains(PhraseNames(h.Text), p.Name) {
			return errors.New("the handoff " + strconv.Quote(h.Name) + " uses that phrase")
		}
	}
	return f.usedBy("phrase", func(w Workflow) bool {
		return slices.ContainsFunc(w.Edges, func(e Edge) bool { return e.When == p.ID })
	})
}

// checkedPhrase returns p as it is kept, or why it cannot be.
func (f *file) checkedPhrase(p Phrase) (Phrase, error) {
	p.Name, p.Text = strings.TrimSpace(p.Name), strings.TrimSpace(p.Text)
	switch {
	case p.Name == "":
		return p, errors.New("a phrase needs a name")
	case !phraseName.MatchString(p.Name):
		return p, errors.New("a phrase's name is lower-case letters, digits and underscores, starting with a letter, up to 40 long")
	case slices.ContainsFunc(f.Knowledge.Phrases, func(o Phrase) bool { return o.ID != p.ID && o.Name == p.Name }):
		return p, errors.New("a phrase already has that name")
	case p.Text == "":
		return p, errors.New("a phrase needs text")
	case strings.ContainsAny(p.Text, "\r\n"):
		return p, errors.New("a phrase's text is one line")
	case utf8.RuneCountInString(p.Text) > PhraseLimit:
		return p, errors.New("a phrase's text is too long")
	case slices.ContainsFunc(f.Knowledge.Phrases, func(o Phrase) bool { return o.ID != p.ID && strings.EqualFold(o.Text, p.Text) }):
		return p, errors.New("a phrase already has that text")
	}
	return p, nil
}
