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

func TestSelfUpdateRecordIsFinishedAfterRestart(t *testing.T) {
	for from, want := range map[string]string{
		"old-container":   StatusSucceeded,
		selfContainerID(): StatusFailed,
	} {
		dir := t.TempDir()
		old, err := NewManager(dir, config.CleanupConfig{})
		if err != nil {
			t.Fatal(err)
		}
		rec := Record{ID: "x", Status: StatusRunning, StartedAt: time.Now(), FromContainer: from}
		if err := old.saveHistory(rec); err != nil {
			t.Fatal(err)
		}

		// Load twice: the final status must also be saved to disk.
		for range 2 {
			m, err := NewManager(dir, config.CleanupConfig{})
			if err != nil {
				t.Fatal(err)
			}
			got, ok := m.GetRecord("x")
			if !ok || got.Status != want || got.FinishedAt == nil || len(got.Logs) != 1 {
				t.Fatalf("from %q: got %+v, want status %s", from, got, want)
			}
		}
	}
}
