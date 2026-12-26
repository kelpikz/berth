package deploy

import (
	"testing"
	"time"

	"berth/internal/config"
)

func TestContainsContainer(t *testing.T) {
	ps := "aaaaaaaaaaaa1111\ne6825f5c79bb2222\n"
	for id, want := range map[string]bool{
		"e6825f5c79bb": true,
		"d1d0b9a257c3": false,
		"":             false,
		"e68":          false,
	} {
		if got := containsContainer(ps, id); got != want {
			t.Errorf("containsContainer(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestFinishInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name, from, self, newSHA, head, want string
	}{
		{"new container", "old", "new", "abcdef1", "abcdef1234", StatusSucceeded},
		{"same container", "old", "old", "abcdef1", "abcdef1234", StatusFailed},
		{"rollback", "old", "new", "abcdef1", "9999999999", StatusFailed},
		{"no old container", "", "new", "abcdef1", "abcdef1234", StatusFailed},
		{"no hostname", "old", "", "abcdef1", "abcdef1234", StatusFailed},
		{"unknown commit", "old", "new", "", "", StatusFailed},
	} {
		rec := Record{Status: StatusRunning, FromContainer: tc.from, NewSHA: tc.newSHA}
		finishInterrupted(&rec, tc.self, tc.head, time.Now())
		if rec.Status != tc.want || (rec.Error == "") != (tc.want == StatusSucceeded) {
			t.Errorf("%s: got status %s, error %q, want %s", tc.name, rec.Status, rec.Error, tc.want)
		}
	}
}

func TestInterruptedRecordIsSavedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	old, err := NewManager(dir, config.CleanupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.saveHistory(Record{ID: "x", Status: StatusRunning, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// Load twice: the final status must also be saved to disk.
	for range 2 {
		m, err := NewManager(dir, config.CleanupConfig{})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := m.GetRecord("x")
		if !ok || got.Status != StatusFailed || got.FinishedAt == nil || len(got.Logs) != 1 {
			t.Fatalf("got %+v", got)
		}
	}
}
