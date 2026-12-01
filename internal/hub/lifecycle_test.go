package hub

import (
	"errors"
	"testing"
)

func TestLifecycleJournalReplayAndCrashRecovery(t *testing.T) {
	h, k, cache := newHub(t)
	result, admitted, err := h.BeginLifecycle("key", "hash", "")
	must(t, err)
	if !admitted || result.Outcome != "pending" {
		t.Fatal(result, admitted)
	}
	must(t, h.CheckpointLifecycle("key", "ses_created"))
	result, admitted, err = h.BeginLifecycle("key", "hash", "")
	must(t, err)
	if admitted || result.Status != 409 || result.SessionID != "ses_created" {
		t.Fatal(result, admitted)
	}
	if _, _, err := h.BeginLifecycle("key", "different", ""); !errors.Is(err, ErrLifecycleConflict) {
		t.Fatal(err)
	}
	restarted := New(k, cache)
	result, admitted, err = restarted.BeginLifecycle("key", "hash", "")
	must(t, err)
	if admitted || result.Outcome != "unknown" || result.SessionID != "ses_created" || result.Status != 409 {
		t.Fatal(result, admitted)
	}
	_, _, err = h.BeginLifecycle("accepted", "second", "")
	must(t, err)
	_, err = h.CompleteLifecycle("accepted", LifecycleResult{SessionID: "ses_known", Outcome: "accepted", Status: 202})
	must(t, err)
	restarted = New(k, cache)
	result, admitted, err = restarted.BeginLifecycle("accepted", "second", "")
	must(t, err)
	if admitted || result.Status != 202 || result.Outcome != "accepted" || result.SessionID != "ses_known" {
		t.Fatal(result, admitted)
	}
}

type journalFailure struct {
	Cache
	fail bool
}

func (c *journalFailure) Put(kind, id string, v any) error {
	if c.fail && kind == "lifecycle" {
		return errors.New("journal unavailable")
	}
	return c.Cache.Put(kind, id, v)
}

func TestLifecycleJournalFailsClosed(t *testing.T) {
	_, k, cache := newHub(t)
	fault := &journalFailure{Cache: cache, fail: true}
	h := New(k, fault)
	if _, admitted, err := h.BeginLifecycle("key", "hash", ""); err == nil || admitted {
		t.Fatal("admitted without durable reservation")
	}
	fault.fail = false
	_, _, err := h.BeginLifecycle("key", "hash", "")
	must(t, err)
	must(t, h.CheckpointLifecycle("key", "ses_known"))
	fault.fail = true
	result, err := h.CompleteLifecycle("key", LifecycleResult{Outcome: "accepted", Status: 202})
	if err == nil || result.Outcome != "unknown" || result.SessionID != "ses_known" {
		t.Fatal(result, err)
	}
	restarted := New(k, cache)
	result, admitted, err := restarted.BeginLifecycle("key", "hash", "")
	must(t, err)
	if admitted || result.Outcome != "unknown" || result.SessionID != "ses_known" {
		t.Fatal(result, admitted)
	}
}

// An operation journaled under a fingerprint is replayed, and not begun
// again, for a request whose fingerprint is that one or one of the earlier
// fingerprints it names; any other is refused, and a new one is journaled
// under its own fingerprint alone.
func TestLifecycleJournalTakesEarlierFingerprints(t *testing.T) {
	h, _, _ := newHub(t)
	if _, admitted, err := h.BeginLifecycle("op", "old", "ses"); !admitted || err != nil {
		t.Fatal(admitted, err)
	}
	if _, err := h.CompleteLifecycle("op", LifecycleResult{SessionID: "ses", Outcome: "accepted", Status: 202}); err != nil {
		t.Fatal(err)
	}
	if r, exists, err := h.ReplayLifecycle("op", "new", "other", "old"); !exists || err != nil || r.SessionID != "ses" || r.Status != 202 {
		t.Errorf("replaying under an earlier fingerprint = %+v, %v, %v; want the recorded result", r, exists, err)
	}
	if r, admitted, err := h.BeginLifecycle("op", "new", "", "old"); admitted || err != nil || r.SessionID != "ses" || r.Status != 202 {
		t.Errorf("beginning under an earlier fingerprint = %+v, %v, %v; want the recorded result, not begun", r, admitted, err)
	}
	if _, _, err := h.ReplayLifecycle("op", "new", "other"); !errors.Is(err, ErrLifecycleConflict) {
		t.Errorf("replaying under other fingerprints = %v, want a conflict", err)
	}
	if _, admitted, err := h.BeginLifecycle("op", "new", "", "other"); admitted || !errors.Is(err, ErrLifecycleConflict) {
		t.Errorf("beginning under other fingerprints = %v, %v; want a conflict", admitted, err)
	}
	if _, admitted, err := h.BeginLifecycle("op2", "new", "", "old"); !admitted || err != nil {
		t.Fatal(admitted, err)
	}
	if _, _, err := h.ReplayLifecycle("op2", "old"); !errors.Is(err, ErrLifecycleConflict) {
		t.Errorf("a new operation answered to an earlier fingerprint = %v; want it journaled under its own alone", err)
	}
}
