package kb

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Bundle contains portable definitions. IDs in a file are local to that file.
type Bundle struct {
	Format    string     `json:"format"`
	Version   int        `json:"version"`
	Workflows []Workflow `json:"workflows,omitempty"`
	Profiles  []Profile  `json:"profiles,omitempty"`
	Handoffs  []Handoff  `json:"handoffs,omitempty"`
	Phrases   []Phrase   `json:"phrases,omitempty"`
	Roles     []Role     `json:"roles,omitempty"`
}

const bundleFormat = "slorp.definitions"

func portableProfile(p Profile) Profile {
	p.Dir, p.Effort, p.Default = "", "", false
	return p
}

// Export returns one definition and its dependencies, or all definitions.
func (s *Store) Export(kind, id string) (Bundle, error) {
	k := s.Knowledge()
	b := Bundle{Format: bundleFormat, Version: 1}
	all := kind == "all"
	if !all && id == "" {
		return b, errors.New("choose a definition to export")
	}
	profiles, handoffs, phrases, names, roles := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	switch kind {
	case "workflow", "all":
	case "profile":
		profiles[id] = true
	case "handoff":
		handoffs[id] = true
	default:
		return b, fmt.Errorf("unknown definition kind %q", kind)
	}
	for _, w := range k.Workflows {
		if !all && (kind != "workflow" || w.ID != id) {
			continue
		}
		b.Workflows = append(b.Workflows, w)
		handoffs[w.Opening] = true
		for _, n := range w.Nodes {
			profiles[w.ProfileFor(n)] = true
		}
		for _, e := range w.Edges {
			handoffs[e.Handoff], phrases[e.When] = true, true
		}
	}
	if kind == "workflow" && len(b.Workflows) == 0 {
		return b, errors.New("no such workflow")
	}
	for _, p := range k.Profiles {
		if all || profiles[p.ID] {
			b.Profiles = append(b.Profiles, portableProfile(p))
			delete(profiles, p.ID)
			roles[p.Role] = true
		}
	}
	for _, h := range k.Handoffs {
		if all || handoffs[h.ID] {
			b.Handoffs = append(b.Handoffs, h)
			delete(handoffs, h.ID)
			for _, name := range PhraseNames(h.Text) {
				names[name] = true
			}
		}
	}
	for _, p := range k.Phrases {
		if all || phrases[p.ID] || names[p.Name] {
			b.Phrases = append(b.Phrases, p)
			delete(phrases, p.ID)
			delete(names, p.Name)
		}
	}
	for _, r := range k.Roles {
		if roles[r.ID] {
			b.Roles = append(b.Roles, r)
			delete(roles, r.ID)
		}
	}
	for _, refs := range []map[string]bool{profiles, handoffs, phrases, names, roles} {
		delete(refs, "")
		for missing := range refs {
			return b, fmt.Errorf("definition %q is missing from the library", missing)
		}
	}
	return b, nil
}

type ImportResult struct {
	Added    int    `json:"added"`
	Reused   int    `json:"reused"`
	Workflow string `json:"workflow,omitempty"` // first imported workflow
}

type references map[string]string

func (refs references) resolve(key string) (string, error) {
	if key == "" {
		return "", nil
	}
	if local, ok := refs[key]; ok {
		return local, nil
	}
	return "", fmt.Errorf("bundle is missing reference %q", key)
}

// install validates the definition under its destination name. An identical
// copy (including a previously renamed import) is reused.
func install[T any](f *file, result *ImportResult, refs references, dest *[]T, item T, prefix string, keys func(*T) (*string, *string), check func(T) (T, error)) error {
	id, name := keys(&item)
	source, base := *id, strings.TrimSpace(*name)
	if source == "" || refs[source] != "" {
		return fmt.Errorf("missing or duplicate %s ID %q", prefix, source)
	}
	for copy := 1; ; copy++ {
		*name = base
		if copy > 1 {
			if prefix == "ph" {
				suffix := "_" + strconv.Itoa(copy)
				*name = base[:min(len(base), 40-len(suffix))] + suffix
			} else {
				*name = fmt.Sprintf("%s (%d)", base, copy)
			}
		}
		i := slices.IndexFunc(*dest, func(v T) bool { _, n := keys(&v); return strings.EqualFold(*n, *name) })
		*id = ""
		if i >= 0 {
			oldID, _ := keys(&(*dest)[i])
			*id = *oldID
		}
		v, err := check(item)
		if err != nil {
			return fmt.Errorf("%s: %w", base, err)
		}
		if i >= 0 {
			if !reflect.DeepEqual((*dest)[i], v) {
				continue
			}
			result.Reused++
		} else {
			f.Seq++
			*id = prefix + strconv.Itoa(f.Seq)
			localID, _ := keys(&v)
			*localID = *id
			*dest = append(*dest, v)
			result.Added++
		}
		refs[source] = *id
		return nil
	}
}

func (s *Store) Import(b Bundle) (ImportResult, error) {
	return s.importBundle(b, false)
}

// ReplaceDefinitions replaces the workflow library in the same write as the
// import. Roles also belong to sessions, so import merges those as usual.
func (s *Store) ReplaceDefinitions(b Bundle) (ImportResult, error) {
	return s.importBundle(b, true)
}

func (s *Store) importBundle(b Bundle, replace bool) (ImportResult, error) {
	if b.Format != bundleFormat || b.Version != 1 {
		return ImportResult{}, errors.New("expected a version 1 Slorp definitions file")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var result ImportResult
	err := s.update(func(f *file) error {
		k := &f.Knowledge
		if replace {
			k.Workflows, k.Profiles, k.Handoffs, k.Phrases = nil, nil, nil, nil
		}
		roles, profiles, phrases, handoffs, workflows := references{}, references{}, references{}, references{}, references{}
		phraseNames := references{}
		for _, r := range b.Roles {
			count := len(k.Roles)
			err := install(f, &result, roles, &k.Roles, r, "r", func(v *Role) (*string, *string) { return &v.ID, &v.Name }, func(v Role) (Role, error) {
				if v.Name == "" || !validAttention(v.Attention) {
					return v, errors.New("invalid role name or attention")
				}
				return v, nil
			})
			if err != nil {
				return err
			}
			if len(k.Roles) > count {
				f.RoleRevision++
			}
		}
		for _, p := range b.Profiles {
			p = portableProfile(p)
			var err error
			if p.Role, err = roles.resolve(p.Role); err != nil {
				return err
			}
			err = install(f, &result, profiles, &k.Profiles, p, "p", func(v *Profile) (*string, *string) { return &v.ID, &v.Name }, func(v Profile) (Profile, error) {
				// A matching local profile keeps its machine-specific settings.
				for _, old := range k.Profiles {
					if v.ID == old.ID {
						v.Dir, v.Effort, v.Default = old.Dir, old.Effort, old.Default
						break
					}
				}
				return f.checked(v)
			})
			if err != nil {
				return err
			}
		}
		for _, p := range b.Phrases {
			if phraseNames[p.Name] != "" || !phraseName.MatchString(p.Name) {
				return fmt.Errorf("invalid or duplicate phrase name %q", p.Name)
			}
			// Phrase text is unique. Resolve both the edge ID and the template
			// variable when the destination already calls this phrase something else.
			i := slices.IndexFunc(k.Phrases, func(v Phrase) bool { return strings.EqualFold(v.Text, strings.TrimSpace(p.Text)) })
			if i >= 0 {
				if p.ID == "" || phrases[p.ID] != "" {
					return fmt.Errorf("missing or duplicate phrase ID %q", p.ID)
				}
				phrases[p.ID], phraseNames[p.Name] = k.Phrases[i].ID, k.Phrases[i].Name
				result.Reused++
				continue
			}
			err := install(f, &result, phrases, &k.Phrases, p, "ph", func(v *Phrase) (*string, *string) { return &v.ID, &v.Name }, f.checkedPhrase)
			if err != nil {
				return err
			}
			phraseNames[p.Name] = k.Phrases[len(k.Phrases)-1].Name
		}
		for _, h := range b.Handoffs {
			for _, name := range PhraseNames(h.Text) {
				if _, err := phraseNames.resolve(name); err != nil {
					return err
				}
			}
			h.Text = ExpandVariables(h.Text, func(variable string) (string, bool) {
				name, isPhrase := strings.CutPrefix(variable, "phrases.")
				local, ok := phraseNames[name]
				if !isPhrase || !ok || name == local {
					return "", false
				}
				return "{{phrases." + local + "}}", true
			})
			if err := install(f, &result, handoffs, &k.Handoffs, h, "h", func(v *Handoff) (*string, *string) { return &v.ID, &v.Name }, f.checkedHandoff); err != nil {
				return err
			}
		}
		for _, w := range b.Workflows {
			w = w.clone()
			var err error
			if w.Opening, err = handoffs.resolve(w.Opening); err != nil {
				return err
			}
			for i := range w.Lanes {
				if w.Lanes[i].Profile, err = profiles.resolve(w.Lanes[i].Profile); err != nil {
					return err
				}
			}
			for i := range w.Nodes {
				if w.Nodes[i].Profile, err = profiles.resolve(w.Nodes[i].Profile); err != nil {
					return err
				}
			}
			for i := range w.Edges {
				e := &w.Edges[i]
				if e.Handoff, err = handoffs.resolve(e.Handoff); err != nil {
					return err
				}
				if e.When, err = phrases.resolve(e.When); err != nil {
					return err
				}
			}
			if err := install(f, &result, workflows, &k.Workflows, w, "w", func(v *Workflow) (*string, *string) { return &v.ID, &v.Name }, f.checkedWorkflow); err != nil {
				return err
			}
			if result.Workflow == "" {
				result.Workflow = workflows[w.ID]
			}
		}
		return nil
	})
	if err != nil {
		return ImportResult{}, err
	}
	return result, nil
}
