package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berth/internal/config"
	"berth/internal/deploy"
	"berth/internal/gitops"
	"berth/internal/health"
)

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestEndToEndStaticDeployAndSSE(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
	t.Setenv("GIT_CONFIG_VALUE_0", "*")

	base := t.TempDir()
	originDir := filepath.Join(base, "origin.git")
	devDir := filepath.Join(base, "dev")
	serverDir := filepath.Join(base, "portfolio")
	dataDir := filepath.Join(base, "data")

	runGitTest(t, base, "init", "--bare", "--initial-branch=main", originDir)
	runGitTest(t, base, "clone", originDir, devDir)
	_ = os.WriteFile(filepath.Join(devDir, "index.html"), []byte("v1"), 0o644)
	runGitTest(t, devDir, "add", "index.html")
	runGitTest(t, devDir, "commit", "-m", "v1")
	runGitTest(t, devDir, "push", "-u", "origin", "main")
	runGitTest(t, base, "clone", "--branch", "main", originDir, serverDir)

	// Push an update to origin so server is 1 commit behind.
	_ = os.WriteFile(filepath.Join(devDir, "index.html"), []byte("v2"), 0o644)
	runGitTest(t, devDir, "commit", "-am", "ship v2")
	runGitTest(t, devDir, "push", "origin", "main")

	// Mock live website served by Nginx.
	liveSite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := os.ReadFile(filepath.Join(serverDir, "index.html"))
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}))
	defer liveSite.Close()

	cfg := config.Config{
		Listen:  "127.0.0.1:0",
		DataDir: dataDir,
		Apps: []config.AppConfig{
			{
				ID:         "portfolio",
				Name:       "Portfolio",
				Type:       config.AppTypeStatic,
				Path:       serverDir,
				Branch:     "main",
				HealthURLs: []string{liveSite.URL},
			},
		},
	}
	if err := cfg.ApplyDefaultsAndValidate(); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(base, "config.json")
	mgr, err := deploy.NewManager(dataDir, cfg.Cleanup)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, cfgPath, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Embedded UI loads cleanly.
	uiResp, err := http.Get(ts.URL + "/")
	if err != nil || uiResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: err=%v status=%v", err, uiResp)
	}
	uiResp.Body.Close()

	// 2. CSRF header guard blocks POST without X-Berth-Action.
	blockedResp, err := http.Post(ts.URL+"/api/sync", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without X-Berth-Action, got %d", blockedResp.StatusCode)
	}

	// 3. Sync detects 1 pending commit and healthy HTTP.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/sync", nil)
	req.Header.Set("X-Berth-Action", "1")
	syncResp, err := http.DefaultClient.Do(req)
	if err != nil || syncResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/sync failed: %v %v", err, syncResp)
	}
	var st StateResponse
	if err := json.NewDecoder(syncResp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	syncResp.Body.Close()

	if len(st.Apps) != 1 || st.Apps[0].Sync.State != gitops.StateBehind || st.Apps[0].Sync.Behind != 1 {
		t.Fatalf("expected portfolio behind=1, got %+v", st.Apps)
	}
	if st.Apps[0].Health.Overall != health.OverallHealthy {
		t.Fatalf("expected healthy static site, got %+v", st.Apps[0].Health)
	}

	// 4. Trigger deploy and consume SSE stream until done.
	depReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/apps/portfolio/deploy", nil)
	depReq.Header.Set("X-Berth-Action", "1")
	depResp, err := http.DefaultClient.Do(depReq)
	if err != nil || depResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST deploy failed: err=%v status=%v", err, depResp)
	}
	var summary deploy.Summary
	if err := json.NewDecoder(depResp.Body).Decode(&summary); err != nil {
		t.Fatal(err)
	}
	depResp.Body.Close()

	streamResp, err := http.Get(ts.URL + "/api/deploys/" + summary.ID + "/stream")
	if err != nil || streamResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE stream failed: %v", err)
	}
	defer streamResp.Body.Close()

	sawDone := false
	finalStatus := ""
	sc := bufio.NewScanner(streamResp.Body)
	var currentEvent string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			currentEvent = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") && currentEvent == "done" {
			var doneRec deploy.Record
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &doneRec); err == nil {
				sawDone = true
				finalStatus = doneRec.Status
			}
			break
		}
	}
	if !sawDone || finalStatus != deploy.StatusSucceeded {
		t.Fatalf("expected SSE done with succeeded, sawDone=%v status=%q", sawDone, finalStatus)
	}

	// Verify deployed file content updated to v2.
	raw, err := os.ReadFile(filepath.Join(serverDir, "index.html"))
	if err != nil || string(raw) != "v2" {
		t.Fatalf("expected updated index.html=v2, got %q err=%v", string(raw), err)
	}

	// Wait briefly for onDone refresh callback, then verify in_sync.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(ts.URL + "/api/state")
		if err == nil {
			var cur StateResponse
			_ = json.NewDecoder(resp.Body).Decode(&cur)
			resp.Body.Close()
			if len(cur.Apps) == 1 && cur.Apps[0].Sync.State == gitops.StateInSync {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("expected portfolio to transition to in_sync after deploy")
}

func TestFSBrowseAndAppCRUD(t *testing.T) {
	base := t.TempDir()
	projectsRoot := filepath.Join(base, "projects")
	projDir := filepath.Join(projectsRoot, "my-app")
	_ = os.MkdirAll(projDir, 0o755)
	_ = os.WriteFile(filepath.Join(projDir, "compose.yaml"), []byte("services:\n  web:\n    image: nginx\n"), 0o644)

	cfgPath := filepath.Join(base, "config.json")
	cfg := config.Default()
	cfg.DataDir = filepath.Join(base, "data")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	mgr, err := deploy.NewManager(cfg.DataDir, cfg.Cleanup)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, cfgPath, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Browse projectsRoot and see my-app flagged with has_compose.
	listResp, err := http.Get(ts.URL + "/api/fs/list?path=" + projectsRoot)
	if err != nil || listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/fs/list failed: %v %v", err, listResp)
	}
	var listBody struct {
		Entries []struct {
			Name       string `json:"name"`
			HasCompose bool   `json:"has_compose"`
		} `json:"entries"`
	}
	_ = json.NewDecoder(listResp.Body).Decode(&listBody)
	listResp.Body.Close()
	if len(listBody.Entries) != 1 || listBody.Entries[0].Name != "my-app" || !listBody.Entries[0].HasCompose {
		t.Fatalf("unexpected fs/list result: %+v", listBody)
	}

	// 2. Create project via POST /api/apps.
	createPayload, _ := json.Marshal(config.AppConfig{
		ID:             "my-app",
		Name:           "My App",
		Type:           config.AppTypeCompose,
		Path:           projDir,
		Branch:         "main",
		ComposeService: "web",
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/apps", bytes.NewReader(createPayload))
	req.Header.Set("X-Berth-Action", "1")
	req.Header.Set("Content-Type", "application/json")
	createResp, err := http.DefaultClient.Do(req)
	if err != nil || createResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/apps failed: err=%v status=%v", err, createResp)
	}
	var created StateResponse
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if len(created.Apps) != 1 || created.Apps[0].DeployTimeoutMinutes != 20 {
		t.Fatalf("expected default deploy timeout in API response, got %+v", created.Apps)
	}

	// Verify persisted to config.json.
	reloaded, err := config.Load(cfgPath)
	if err != nil || len(reloaded.Apps) != 1 || reloaded.Apps[0].ID != "my-app" {
		t.Fatalf("expected persisted app in config.json, got err=%v apps=%+v", err, reloaded.Apps)
	}

	// 3. Update project via PUT /api/apps/my-app.
	updatePayload, _ := json.Marshal(config.AppConfig{
		Name:                 "My Renamed App",
		Type:                 config.AppTypeCompose,
		Path:                 projDir,
		Branch:               "main",
		ComposeService:       "web",
		DeployTimeoutMinutes: 45,
	})
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/apps/my-app", bytes.NewReader(updatePayload))
	putReq.Header.Set("X-Berth-Action", "1")
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/apps/my-app failed: err=%v status=%v", err, putResp)
	}
	var updated StateResponse
	if err := json.NewDecoder(putResp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if len(updated.Apps) != 1 || updated.Apps[0].Config.DeployTimeoutMinutes != 45 {
		t.Fatalf("expected updated deploy timeout in API response, got %+v", updated.Apps)
	}
	if got := updated.Apps[0].DeployTimeoutMinutes; got != 45 {
		t.Errorf("effective deploy timeout = %d, want 45 minutes", got)
	}

	reloaded, _ = config.Load(cfgPath)
	if len(reloaded.Apps) != 1 || reloaded.Apps[0].Name != "My Renamed App" {
		t.Fatalf("expected updated name in config.json, got %+v", reloaded.Apps)
	}
	if got := reloaded.Apps[0].DeployTimeout(); got != 45*time.Minute {
		t.Errorf("persisted deploy timeout = %v, want 45 minutes", got)
	}

	// 4. Delete project via DELETE /api/apps/my-app (without touching files on disk).
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/apps/my-app", nil)
	delReq.Header.Set("X-Berth-Action", "1")
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/apps/my-app failed: err=%v status=%v", err, delResp)
	}
	delResp.Body.Close()

	reloaded, _ = config.Load(cfgPath)
	if len(reloaded.Apps) != 0 {
		t.Fatalf("expected 0 apps after delete, got %+v", reloaded.Apps)
	}
	if _, err := os.Stat(projDir); err != nil {
		t.Fatalf("expected project directory on disk to remain untouched: %v", err)
	}
}
