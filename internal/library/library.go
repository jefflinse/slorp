// Package library reads the user's shared agent definitions and skills.
// It never writes to the source directory.
package library

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jefflinse/slorp/internal/kb"
	"go.yaml.in/yaml/v3"
)

type Library struct {
	AgentDefinitions []kb.AgentDefinition
	Skills           []kb.Skill
}

type Problem struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// Read separates invalid definitions from failures to scan the library.
// Only a complete scan can establish that a definition is gone.
func Read(dir string) (Library, []Problem, error) {
	var s Scanner
	lib, problems, _, err := s.Scan(dir)
	return lib, problems, err
}

type entry struct {
	file     string
	missing  bool
	mode     fs.FileMode
	size     int64
	modified time.Time
}

// Scanner remembers the last successful inventory. A failed read forces a
// retry even when the next inventory is identical.
type Scanner struct {
	dir   string
	files []entry
}

// Scan returns changed=false and no definitions if nothing needs rereading.
func (s *Scanner) Scan(dir string) (lib Library, problems []Problem, changed bool, err error) {
	defer func() {
		if err != nil {
			*s = Scanner{}
		}
	}()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Library{}, nil, false, err
	}
	defer root.Close()
	files, err := inventory(root.FS())
	if err != nil {
		return Library{}, nil, false, err
	}
	if s.dir == dir && slices.Equal(s.files, files) {
		return Library{}, nil, false, nil
	}
	for _, f := range files {
		dir, base := path.Split(f.file)
		skill := strings.HasPrefix(dir, "skills/")
		name := strings.TrimSuffix(base, ".md")
		if skill {
			name = path.Base(dir)
		}
		var why string
		switch {
		case skill && base != "SKILL.md":
			why = "Supporting files are not installed."
		case f.missing:
			why = "This skill needs a SKILL.md file."
		case !f.mode.IsRegular():
			why = "A definition must be a regular file."
		case !validName.MatchString(name) || len(name) > 58:
			why = "Use up to 58 lowercase letters or digits separated by single hyphens."
		default:
			description, body, problem, err := definition(root, f.file, name, skill)
			if err != nil {
				return Library{}, nil, false, err
			}
			why = problem
			if why == "" {
				if skill {
					lib.Skills = append(lib.Skills, kb.Skill{Name: name, Description: description, Body: body})
				} else {
					lib.AgentDefinitions = append(lib.AgentDefinitions, kb.AgentDefinition{Name: name, Description: description, Instructions: body})
				}
			}
		}
		if why != "" {
			problems = append(problems, Problem{Path: f.file, Text: why})
		}
	}
	s.dir, s.files = dir, files
	return lib, problems, true, nil
}

// Only inspect the two definition directories. A library can be a Git
// checkout with unrelated files or large supporting trees.
func inventory(root fs.FS) ([]entry, error) {
	var out []entry
	add := func(file string, d fs.DirEntry) error {
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, entry{file: file, mode: info.Mode(), size: info.Size(), modified: info.ModTime()})
		return nil
	}
	sections, err := fs.ReadDir(root, ".")
	if err != nil {
		return nil, err
	}
	for _, d := range sections {
		section := d.Name()
		if section != "agents" && section != "skills" {
			continue
		}
		files, err := fs.ReadDir(root, section)
		if err != nil {
			return nil, err
		}
		for _, d := range files {
			file := path.Join(section, d.Name())
			if section == "agents" {
				if !strings.HasSuffix(file, ".md") {
					continue
				}
				if err := add(file, d); err != nil {
					return nil, err
				}
				continue
			}
			if !d.IsDir() {
				continue
			}
			children, err := fs.ReadDir(root, file)
			if err != nil {
				return nil, err
			}
			found := false
			for _, child := range children {
				found = found || child.Name() == "SKILL.md"
				if err := add(path.Join(file, child.Name()), child); err != nil {
					return nil, err
				}
			}
			if !found {
				out = append(out, entry{file: path.Join(file, "SKILL.md"), missing: true})
			}
		}
	}
	return out, nil
}

var validName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func definition(root *os.Root, file, name string, skill bool) (description, body, problem string, err error) {
	f, err := root.Open(file)
	if err != nil {
		return "", "", "", err
	}
	defer f.Close()
	// Bound reads before decoding YAML, allowing four bytes per body rune
	// and room for the frontmatter.
	const maxBytes = 4*kb.HandoffLimit + (64 << 10)
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", "", "", err
	}
	if len(data) > maxBytes || !utf8.Valid(data) {
		return "", "", "The file is too large or is not UTF-8.", nil
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	first, rest, _ := strings.Cut(text, "\n")
	header, body, ok := strings.Cut(rest+"\n", "\n---\n")
	if first != "---" || !ok {
		return "", "", "Start with YAML frontmatter between two --- lines.", nil
	}
	var meta struct {
		Name        *string
		Description string
	}
	if err := yaml.Unmarshal([]byte(header), &meta); err != nil {
		return "", "", "Invalid frontmatter: " + err.Error(), nil
	}
	description = strings.TrimSpace(meta.Description)
	body = strings.TrimSpace(body)
	switch {
	case skill && meta.Name != nil && *meta.Name != name:
		problem = "The skill name must match its folder."
	case description == "" || strings.ContainsAny(description, "\r\n") || utf8.RuneCountInString(description) > 1024:
		problem = "Provide a description of one paragraph up to 1,024 characters."
	case body == "" || utf8.RuneCountInString(body) > kb.HandoffLimit:
		problem = fmt.Sprintf("Provide instructions of up to %d characters.", kb.HandoffLimit)
	}
	return description, body, problem, nil
}
