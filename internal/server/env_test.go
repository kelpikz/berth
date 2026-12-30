package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berth/internal/config"
	"berth/internal/deploy"
)

func TestEnvAPI(t *testing.T) {
	const secret = "FAKE_SECRET_123"
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
	t.Setenv("GIT_CONFIG_VALUE_0", "*")
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	repo, dataDir := t.TempDir(), t.TempDir()
	runGitTest(t, repo, "init", "-q")
	envPath := filepath.Join(repo, ".env")
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".env\n"), 0o644)
	_ = os.WriteFile(envPath, []byte("PASSWORD="+secret+"\n"), 0o600)

	cfg := config.Default()
	cfg.Apps = []config.AppConfig{
		{ID: "api", Name: "API", Type: config.AppTypeCompose, Path: repo},
		{ID: "site", Name: "Site", Type: config.AppTypeStatic, Path: repo},
	}
	mgr, err := deploy.NewManager(dataDir, cfg.Cleanup)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dataDir, "config.json")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	h := New(cfg, cfgPath, mgr).Handler()

	// call returns the status code and the body. An empty text sends no body.
	call := func(what, method, path, text, rev string, header map[string]string) (int, string) {
		t.Helper()
		var body bytes.Buffer
		if method == http.MethodPut {
			_ = json.NewEncoder(&body).Encode(map[string]string{"text": text, "revision": rev})
		}
		r := httptest.NewRequest(method, "http://localhost"+path, &body)
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: the browser can keep the answer", what)
		}
		shown := strings.ReplaceAll(strings.TrimSpace(w.Body.String()), secret, "<fake secret>")
		if len(shown) > 200 {
			shown = shown[:200] + "..."
		}
		t.Logf("%-28s %-4s %-19s -> %d %s", what, method, path, w.Code, shown)
		return w.Code, w.Body.String()
	}
	refused := func(what string, code int, body string, want int) {
		t.Helper()
		if code != want || strings.Contains(body, secret) {
			t.Errorf("%s: got %d %s, want %d without the secret", what, code, body, want)
		}
	}
	ui := map[string]string{"X-Berth-Action": "1", "Sec-Fetch-Site": "same-origin"}
	open := func() string {
		t.Helper()
		code, body := call("open", "GET", "/api/apps/api/env", "", "", ui)
		var f struct{ Text, Revision string }
		if err := json.Unmarshal([]byte(body), &f); code != http.StatusOK || err != nil || f.Text == "" {
			t.Fatalf("open: got %d %v", code, err)
		}
		return f.Revision
	}

	for _, method := range []string{"GET", "PUT"} {
		for what, header := range map[string]map[string]string{
			"no action header": nil,
			"other website":    {"X-Berth-Action": "1", "Sec-Fetch-Site": "cross-site"},
		} {
			code, body := call(what, method, "/api/apps/api/env", "A=1", "", header)
			refused(what, code, body, http.StatusForbidden)
		}
		code, body := call("unknown project", method, "/api/apps/nope/env", "A=1", "", ui)
		refused("unknown project", code, body, http.StatusNotFound)
		code, body = call("static site", method, "/api/apps/site/env", "A=1", "", ui)
		refused("static site", code, body, http.StatusBadRequest)
	}

	// Two tabs open the file. The first save works and the second does not.
	tab1, tab2 := open(), open()
	code, body := call("save from tab 1", "PUT", "/api/apps/api/env", "PASSWORD="+secret+"\nTAB=1\n", tab1, ui)
	if code != http.StatusOK || strings.Contains(body, secret) {
		t.Fatalf("save: got %d %s", code, body)
	}
	code, body = call("save from tab 2", "PUT", "/api/apps/api/env", "TAB=2\n", tab2, ui)
	refused("save from tab 2", code, body, http.StatusConflict)

	code, body = call("bad text", "PUT", "/api/apps/api/env", "A=\""+secret, open(), ui)
	refused("bad text", code, body, http.StatusBadRequest)
	code, body = call("too large", "PUT", "/api/apps/api/env", strings.Repeat("x", 1<<20), open(), ui)
	refused("too large", code, body, http.StatusBadRequest)

	if raw, _ := os.ReadFile(envPath); string(raw) != "PASSWORD="+secret+"\nTAB=1\n" {
		t.Errorf("the file is wrong: %q", raw)
	}

	// The secret must not be anywhere else.
	_, state := call("state", "GET", "/api/state", "", "", nil)
	all := state + logs.String()
	files, _ := os.ReadDir(dataDir)
	for _, f := range files {
		raw, _ := os.ReadFile(filepath.Join(dataDir, f.Name()))
		all += string(raw)
	}
	if strings.Contains(all, secret) {
		t.Error("the secret is in the state, the logs or the data folder")
	}
}

// A save and a deploy must never run at the same time.
func TestEnvSaveWaitsForDeploy(t *testing.T) {
	mgr, err := deploy.NewManager(t.TempDir(), config.CleanupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	app := config.AppConfig{ID: "api", Type: config.AppTypeStatic, Path: t.TempDir(), Branch: "main", Remote: "origin"}
	if err := mgr.WhenIdle(func() error { return nil }); err != nil {
		t.Fatalf("idle: %v", err)
	}
	finished := make(chan struct{})
	if _, err := mgr.Start(t.Context(), app, func(string) { <-release; close(finished) }); err != nil {
		t.Fatal(err)
	}
	// The deploy needs at least one git command, so it still runs here.
	if err := mgr.WhenIdle(func() error { t.Error("the save ran during a deploy"); return nil }); !errors.Is(err, deploy.ErrBusy) {
		t.Errorf("got error %v, want ErrBusy", err)
	}
	close(release)
	<-finished

	// A deploy that starts during a save must wait for the save.
	saved := false
	started := make(chan struct{})
	_ = mgr.WhenIdle(func() error {
		go func() {
			defer close(started)
			if _, err := mgr.Start(t.Context(), app, nil); err != nil || !saved {
				t.Errorf("the deploy started before the save finished (err %v)", err)
			}
		}()
		saved = true
		return nil
	})
	<-started
}
