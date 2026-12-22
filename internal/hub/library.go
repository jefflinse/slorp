package hub

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jefflinse/slorp/internal/kb"
	"github.com/jefflinse/slorp/internal/library"
)

type libraryState struct {
	// Serialize scans without holding the hub lock during filesystem I/O.
	scanMu  sync.Mutex
	scanner library.Scanner

	// Protected by the hub lock.
	dir      string
	last     library.Library
	problems []library.Problem
	failure  string
}

// RefreshLibrary reads changed definitions and notifies clients. A failed
// scan leaves the previous snapshot visible but unconfirmed.
func (h *Hub) RefreshLibrary() {
	l := &h.library
	l.scanMu.Lock()
	defer l.scanMu.Unlock()
	dir := h.Settings().LibraryDir
	source := dir
	if source == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			h.libraryFailed(dir, err)
			return
		}
		source = filepath.Join(home, ".slorp", "library")
	}
	lib, problems, changed, err := l.scanner.Scan(source)
	if err != nil {
		h.libraryFailed(dir, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !changed && l.dir == dir && l.failure == "" {
		return
	}
	if changed {
		l.last, l.problems = lib, problems
	}
	l.dir, l.failure = dir, ""
	h.last = ""
	h.changed()
}

func (h *Hub) libraryFailed(dir string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.library.dir == dir && h.library.failure == err.Error() {
		return
	}
	h.library.dir, h.library.failure = dir, err.Error()
	h.last = ""
	h.changed()
}

func (h *Hub) WatchLibrary(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.RefreshLibrary()
		}
	}
}

// Knowledge gives the page, saved-workflow checks and new runs the same
// definitions, without writing library contents to the knowledge base.
func (h *Hub) Knowledge() kb.Knowledge {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.knowledge()
}

func (h *Hub) knowledge() kb.Knowledge {
	k := h.kb.Knowledge()
	k.Skills = slices.Clone(h.library.last.Skills)
	k.AgentDefinitions = slices.Clone(h.library.last.AgentDefinitions)
	k.LibraryError = h.library.failure
	if h.library.dir != h.settings.LibraryDir {
		k.LibraryError = "Waiting to read the selected directory."
	}
	return k
}
