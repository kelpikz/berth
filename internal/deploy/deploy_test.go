package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"berth/internal/config"
)

func TestProjectDeployTimeout(t *testing.T) {
	m, err := NewManager(t.TempDir(), config.CleanupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	app := config.AppConfig{ID: "site", Type: config.AppTypeStatic, DeployTimeoutMinutes: 1}
	run := &activeRun{
		rec:  Record{ID: "site-run", StartedAt: time.Now().Add(-2 * time.Minute)},
		done: make(chan struct{}),
	}
	m.execute(context.Background(), app, run, nil)
	rec := run.snapshot()
	if rec.Status != StatusFailed || !strings.Contains(rec.Error, "deploy exceeded its 1-minute timeout") {
		t.Fatalf("expected a deploy timeout, got %s with error %q", rec.Status, rec.Error)
	}
}

func TestLastSuccess(t *testing.T) {
	early := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	app := config.AppConfig{ID: "api", Type: config.AppTypeCompose, Path: "/srv/api", ComposeService: "web"}
	rec := func(status string, at time.Time) Record {
		return Record{AppID: app.ID, AppType: app.Type, RepoPath: app.Path, ComposeService: app.ComposeService, Status: status, FinishedAt: &at}
	}
	m := &Manager{history: []Record{rec(StatusFailed, late), rec(StatusSucceeded, early)}}

	if got := m.LastSuccess(app); !got.Equal(early) {
		t.Errorf("got %s, want %s", got, early)
	}
	for name, edit := range map[string]func(*config.AppConfig){
		"id":      func(a *config.AppConfig) { a.ID = "other" },
		"type":    func(a *config.AppConfig) { a.Type = config.AppTypeStatic },
		"path":    func(a *config.AppConfig) { a.Path = "/srv/new" },
		"service": func(a *config.AppConfig) { a.ComposeService = "worker" },
	} {
		other := app
		edit(&other)
		if got := m.LastSuccess(other); !got.IsZero() {
			t.Errorf("changed %s: got %s, want zero", name, got)
		}
	}
}
