package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLoadExampleConfig(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "config.example.json"))
	if err != nil {
		t.Fatalf("Load(config.example.json) error = %v", err)
	}
	if len(cfg.Apps) != 3 {
		t.Fatalf("expected 3 apps in example config, got %d", len(cfg.Apps))
	}
	if cfg.Apps[0].Type != AppTypeStatic || cfg.Apps[1].Type != AppTypeCompose {
		t.Fatalf("unexpected app types: %+v", cfg.Apps)
	}
	if cfg.Apps[1].Remote != "origin" {
		t.Fatalf("expected default remote origin, got %q", cfg.Apps[1].Remote)
	}
	if got := cfg.Apps[0].DeployTimeout(); got != 20*time.Minute {
		t.Errorf("default deploy timeout = %v, want 20 minutes", got)
	}
	if got := cfg.Apps[1].DeployTimeout(); got != 45*time.Minute {
		t.Errorf("configured deploy timeout = %v, want 45 minutes", got)
	}
}

func TestLoadOrInitAndSaveRoundTrip(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "berth", "config.json")
	cfg, created, err := LoadOrInit(cfgPath)
	if err != nil {
		t.Fatalf("LoadOrInit error = %v", err)
	}
	if !created {
		t.Fatal("expected created=true on first boot")
	}
	if len(cfg.Apps) != 0 {
		t.Fatalf("expected empty starter apps, got %d", len(cfg.Apps))
	}
	if got := cfg.Cleanup.BuilderKeepStorage; got != "2GB" {
		t.Errorf("default build-cache retention = %q, want 2GB", got)
	}
	cfg.Cleanup.BuilderKeepStorage = "512MB"

	cfg.Apps = append(cfg.Apps, AppConfig{
		ID:         "files",
		Name:       "Files",
		Type:       AppTypeCompose,
		Path:       "/srv/files",
		Branch:     "main",
		HealthURLs: []string{"https://files.example.com/healthz"},
	})
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save error = %v", err)
	}

	reloaded, created2, err := LoadOrInit(cfgPath)
	if err != nil || created2 {
		t.Fatalf("reloaded LoadOrInit err=%v created=%v", err, created2)
	}
	if len(reloaded.Apps) != 1 || reloaded.Apps[0].ID != "files" {
		t.Fatalf("unexpected reloaded apps: %+v", reloaded.Apps)
	}
	if got := reloaded.Cleanup.BuilderKeepStorage; got != "512MB" {
		t.Errorf("configured build-cache retention = %q, want 512MB", got)
	}
}

func TestConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "duplicate id",
			cfg: Config{
				Apps: []AppConfig{
					{ID: "files", Type: "compose", Path: "/srv/files"},
					{ID: "files", Type: "compose", Path: "/srv/files2"},
				},
			},
		},
		{
			name: "invalid type",
			cfg: Config{
				Apps: []AppConfig{{ID: "x", Type: "k8s", Path: "/srv/x"}},
			},
		},
		{
			name: "invalid health url",
			cfg: Config{
				Apps: []AppConfig{{ID: "x", Type: "static", Path: "/srv/x", HealthURLs: []string{"ftp://bad"}}},
			},
		},
		{
			name: "negative deploy timeout",
			cfg: Config{
				Apps: []AppConfig{{ID: "x", Type: "static", Path: "/srv/x", DeployTimeoutMinutes: -1}},
			},
		},
		{
			name: "deploy timeout overflows duration",
			cfg: Config{
				Apps: []AppConfig{{ID: "x", Type: "static", Path: "/srv/x", DeployTimeoutMinutes: int(maxDeployTimeoutMinutes) + 1}},
			},
		},
		{
			name: "url in allowed hosts",
			cfg:  Config{AllowedHosts: []string{"https://berth.home"}},
		},
		{
			name: "poll too short",
			cfg: Config{
				PollIntervalSeconds: 5,
				Apps:                []AppConfig{{ID: "x", Type: "static", Path: "/srv/x"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if err := cfg.ApplyDefaultsAndValidate(); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
