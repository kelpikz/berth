package main

import (
	"path/filepath"
	"testing"

	"berth/internal/config"
)

func TestListenOverrideIsNotSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, listen, _, err := loadConfig(path, "0.0.0.0:9090")
	if err != nil {
		t.Fatal(err)
	}
	if listen != "0.0.0.0:9090" {
		t.Errorf("listen on %s, want the override", listen)
	}
	// Berth saves cfg like this when the user edits a project.
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Listen != "127.0.0.1:9090" {
		t.Errorf("saved listen address is %s", saved.Listen)
	}
}
