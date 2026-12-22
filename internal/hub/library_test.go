package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jefflinse/slorp/internal/kb"
)

func TestLibrarySnapshotsAreTransient(t *testing.T) {
	h, k, db := newHub(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".slorp", "library")
	h.RefreshLibrary()
	if h.Knowledge().LibraryError == "" {
		t.Fatal("missing default library treated as empty")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("reading created the library")
	}
	must(t, os.MkdirAll(filepath.Join(dir, "agents"), 0700))
	must(t, os.WriteFile(filepath.Join(dir, "agents", "reviewer.md"), []byte("---\ndescription: Review changes.\n---\nPrivate instructions."), 0600))
	updates, stop := h.Subscribe()
	defer stop()
	h.RefreshLibrary()
	select {
	case <-updates:
	default:
		t.Fatal("no announcement on recovery")
	}
	h.RefreshLibrary()
	select {
	case <-updates:
		t.Fatal("announced unchanged library")
	default:
	}
	s := h.State()
	if s.Knowledge.LibraryError != "" || len(s.Knowledge.AgentDefinitions) != 1 {
		t.Fatal(s.Knowledge)
	}
	s.Knowledge.AgentDefinitions[0].Name = "changed"
	if h.Knowledge().AgentDefinitions[0].Name != "reviewer" {
		t.Fatal("snapshot mutated the hub")
	}
	_, err := k.AddProfile(kb.Profile{Name: "Team", AgentDefinition: "reviewer"})
	must(t, err)
	var data json.RawMessage
	found, err := db.Get("kb", "main", &data)
	must(t, err)
	if !found || !strings.Contains(string(data), "reviewer") || strings.Contains(string(data), "Private instructions") || len(k.Knowledge().AgentDefinitions) != 0 {
		t.Fatalf("stored knowledge: %s", data)
	}

	other := t.TempDir()
	_, err = h.UpdateSettings(func(s *Settings) error { s.LibraryDir = other; return nil })
	must(t, err)
	if h.Knowledge().LibraryError == "" {
		t.Fatal("trusted old directory after settings change")
	}
	h.RefreshLibrary()
	if now := h.Knowledge(); now.LibraryError != "" || len(now.AgentDefinitions) != 0 {
		t.Fatalf("empty library: %+v", now)
	}
	if New(k, db).Settings().LibraryDir != other {
		t.Fatal("directory not saved")
	}
}
