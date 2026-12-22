package library_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/library"
)

func write(t *testing.T, dir, file, text string) {
	t.Helper()
	p := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

const agent = "---\ndescription: Review a change.\n---\n\nRead the diff.\n"
const skill = "---\nname: test-evidence\ndescription: >-\n  Compare results\n  with the diff.\n---\nCollect evidence.\n"

func TestRead(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "agents/reviewer.md", agent)
	write(t, dir, "skills/test-evidence/SKILL.md", strings.ReplaceAll(skill, "\n", "\r\n"))
	write(t, dir, "skills/test-evidence/notes.txt", "Not part of the skill.")
	write(t, dir, "agents/invalid.md", "---\nname: invalid\n---\nNo description")
	write(t, dir, "README.md", "Not a definition")
	got, problems, err := library.Read(dir)
	want := library.Library{
		AgentDefinitions: []kb.AgentDefinition{{Name: "reviewer", Description: "Review a change.", Instructions: "Read the diff."}},
		Skills:           []kb.Skill{{Name: "test-evidence", Description: "Compare results with the diff.", Body: "Collect evidence."}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("read %+v, %v, %v", got, problems, err)
	}
	if len(problems) != 2 || problems[0].Path != "agents/invalid.md" || !strings.Contains(problems[0].Text, "description") || problems[1].Path != "skills/test-evidence/notes.txt" || !strings.Contains(problems[1].Text, "not installed") {
		t.Fatal(problems)
	}
}

func TestInvalidDefinitions(t *testing.T) {
	for _, c := range []struct{ file, text, reason string }{
		{"agents/A.md", agent, "lowercase"},
		{"agents/a--b.md", agent, "hyphens"},
		{"agents/-a.md", agent, "hyphens"},
		{"agents/a-.md", agent, "hyphens"},
		{"skills/" + strings.Repeat("a", 59) + "/SKILL.md", agent, "58"},
		{"skills/other/SKILL.md", skill, "match"},
		{"agents/bad.md", "no frontmatter", "frontmatter"},
		{"agents/yaml.md", "---\ndescription: [\n---\nRead", "frontmatter"},
		{"agents/long.md", "---\ndescription: " + strings.Repeat("Ω", 1025) + "\n---\nRead", "description"},
		{"agents/empty.md", "---\ndescription: Read\n---\n", "instructions"},
		{"agents/huge.md", agent + strings.Repeat("Ω", kb.HandoffLimit), "instructions"},
	} {
		t.Run(c.file, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.file, c.text)
			lib, issues, err := library.Read(dir)
			if err != nil || len(lib.Skills)+len(lib.AgentDefinitions) != 0 || len(issues) != 1 || issues[0].Path != c.file || !strings.Contains(issues[0].Text, c.reason) {
				t.Fatalf("%+v, %v, %v", lib, issues, err)
			}
		})
	}
}

func TestLimitsAndOptionalSkillName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "skills/"+strings.Repeat("x", 58)+"/SKILL.md", "---\ndescription: "+strings.Repeat("Ω", 1024)+"\n---\n"+strings.Repeat("Ω", kb.HandoffLimit))
	lib, issues, err := library.Read(dir)
	if err != nil || len(issues) != 0 || len(lib.Skills) != 1 {
		t.Fatalf("skills %d, %v, %v", len(lib.Skills), issues, err)
	}
}

func TestMissingEmptyAndUnreadable(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := library.Read(filepath.Join(dir, "gone")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
	if l, issues, err := library.Read(dir); err != nil || len(issues) != 0 || len(l.AgentDefinitions)+len(l.Skills) != 0 {
		t.Fatalf("empty: %v %v %v", l, issues, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read mode 000 directories")
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, _, err := library.Read(dir); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("unreadable: %v", err)
	}
}

func TestScanRetriesAfterFailureAndDetectsEdits(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "agents/reviewer.md", agent)
	var s library.Scanner
	scan := func(change bool, count int) {
		t.Helper()
		l, issues, changed, err := s.Scan(dir)
		if err != nil || len(issues) != 0 || changed != change || len(l.AgentDefinitions) != count {
			t.Fatalf("scan %v %v %v %v", l, issues, changed, err)
		}
	}
	scan(true, 1)
	scan(false, 0)
	write(t, dir, "agents/reviewer.md", agent+"More instructions.")
	scan(true, 1)
	if _, _, _, err := s.Scan(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing directory read")
	}
	scan(true, 1)
	if err := os.Remove(filepath.Join(dir, "agents/reviewer.md")); err != nil {
		t.Fatal(err)
	}
	scan(true, 0)
}
