package fsbrowse

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"berth/internal/config"
)

func TestListAndFilter(t *testing.T) {
	base := t.TempDir()
	_ = os.MkdirAll(filepath.Join(base, "store", ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(base, "store", "compose.yaml"), []byte("services:\n  store:\n    image: store:local\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(base, "portfolio", ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(base, ".hidden"), 0o755)
	_ = os.WriteFile(filepath.Join(base, "readme.txt"), []byte("hi"), 0o644)

	res, err := List(base, false)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 visible dirs, got %+v", res.Entries)
	}
	if res.Entries[0].Name != "portfolio" || !res.Entries[0].IsGit || res.Entries[0].HasCompose {
		t.Fatalf("unexpected portfolio entry: %+v", res.Entries[0])
	}
	if res.Entries[1].Name != "store" || !res.Entries[1].IsGit || !res.Entries[1].HasCompose {
		t.Fatalf("unexpected store entry: %+v", res.Entries[1])
	}

	// Partial path filtering.
	filtered, err := List(filepath.Join(base, "st"), false)
	if err != nil {
		t.Fatalf("filtered List failed: %v", err)
	}
	if filtered.Filter != "st" || len(filtered.Entries) != 1 || filtered.Entries[0].Name != "store" {
		t.Fatalf("unexpected filtered result: %+v", filtered)
	}
}

func TestInspectComposeAndSanitize(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "api")
	_ = os.MkdirAll(proj, 0o755)
	_ = os.WriteFile(filepath.Join(proj, "compose.yaml"), []byte("services:\n  api:\n    build: .\n  caddy:\n    image: caddy:2\n"), 0o644)

	res, err := Inspect(context.Background(), proj)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if res.SuggestedID != "api" || res.SuggestedType != config.AppTypeCompose {
		t.Fatalf("unexpected inspect summary: %+v", res)
	}
	if len(res.ComposeServices) != 2 || res.ComposeServices[0] != "api" || res.ComposeServices[1] != "caddy" {
		t.Fatalf("unexpected compose services: %+v", res.ComposeServices)
	}
	if got := sanitizeRemoteURL("https://ghp_secret@github.com/user/api.git"); got != "https://github.com/user/api.git" {
		t.Fatalf("expected credentials stripped, got %q", got)
	}
}
