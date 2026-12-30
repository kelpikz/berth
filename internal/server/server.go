package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"berth/internal/cleanup"
	"berth/internal/config"
	"berth/internal/deploy"
	"berth/internal/envfile"
	"berth/internal/fsbrowse"
	"berth/internal/gitops"
	"berth/internal/health"
	"berth/internal/sysinfo"
)

//go:embed ui/*
var uiFS embed.FS

type AppState struct {
	Config config.AppConfig  `json:"config"`
	Sync   gitops.SyncStatus `json:"sync"`
	Health health.Report     `json:"health"`

	DeployTimeoutMinutes int `json:"deploy_timeout_minutes"`

	// LiveCommit is the running commit, or nil if it is unknown.
	LiveCommit *gitops.Commit `json:"live_commit,omitempty"`
}

type StateResponse struct {
	ServerTime    time.Time            `json:"server_time"`
	SysInfo       sysinfo.Snapshot     `json:"sysinfo"`
	ActiveDeploy  *deploy.Summary      `json:"active_deploy"`
	LastCleanup   *cleanup.Result      `json:"last_cleanup"`
	CleanupConfig config.CleanupConfig `json:"cleanup_config"`
	Apps          []AppState           `json:"apps"`
	History       []deploy.Summary     `json:"history"`
}

type Server struct {
	cfgPath string
	deploys *deploy.Manager

	mu      sync.RWMutex
	cfg     config.Config
	syncs   map[string]gitops.SyncStatus
	healths map[string]health.Report
	lives   map[string]*gitops.Commit
	sys     sysinfo.Snapshot

	pollMu sync.Mutex // Sequential polling so git/docker checks never pile up on 1 GB RAM.

	mux *http.ServeMux
}

func New(cfg config.Config, cfgPath string, mgr *deploy.Manager) *Server {
	s := &Server{
		cfg:     cfg,
		cfgPath: cfgPath,
		deploys: mgr,
		syncs:   make(map[string]gitops.SyncStatus, len(cfg.Apps)),
		healths: make(map[string]health.Report, len(cfg.Apps)),
		lives:   make(map[string]*gitops.Commit, len(cfg.Apps)),
		mux:     http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !s.hostAllowed(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "Berth does not allow this address. To allow it, add its name to allowed_hosts in the Berth config file and restart Berth.",
			})
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

// hostAllowed reports whether a browser can use this Host header. Without this
// check, a harmful website can point its own name at Berth and read its data.
func (s *Server) hostAllowed(host string) bool {
	host = hostName(host)
	if host == "" || host == ".ts.net" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil || host == "localhost" || strings.HasSuffix(host, ".ts.net") {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.ContainsFunc(s.cfg.AllowedHosts, func(name string) bool {
		return hostName(name) == host
	})
}

// hostName returns a Host header value in lower case and without the port.
func hostName(host string) string {
	host = strings.TrimSpace(host)
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
}

func (s *Server) appsSnapshot() []config.AppConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]config.AppConfig, len(s.cfg.Apps))
	copy(out, s.cfg.Apps)
	return out
}

func (s *Server) appByID(id string) (config.AppConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.AppByID(id)
}

// StartBackground runs initial checks and periodic git sync, health, and Docker cleanup loops.
func (s *Server) StartBackground(ctx context.Context) {
	s.mu.RLock()
	pollInterval := s.cfg.PollInterval()
	healthInterval := s.cfg.HealthInterval()
	cleanupInterval := s.cfg.CleanupInterval()
	s.mu.RUnlock()

	// Initial quick pass in background so HTTP server binds immediately.
	go func() {
		s.RefreshAll(ctx, true, true)
	}()

	// Git sync + sysinfo ticker.
	go func() {
		t := time.NewTicker(pollInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.RefreshAll(ctx, true, false)
			}
		}
	}()

	// Dual health ticker (container + HTTP).
	go func() {
		t := time.NewTicker(healthInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.RefreshAll(ctx, false, true)
			}
		}
	}()

	// Scheduled Docker cleanup ticker.
	if cleanupInterval > 0 {
		go func() {
			t := time.NewTicker(cleanupInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					res, err := s.deploys.RunCleanup(ctx, "scheduled")
					if err != nil {
						log.Printf("scheduled cleanup skipped: %v", err)
						continue
					}
					log.Printf("scheduled cleanup finished (ok=%v): %s", res.Success, res.Summary)
					s.RefreshSysInfo(ctx)
				}
			}
		}()
	}
}

func (s *Server) RefreshAll(ctx context.Context, doSync, doHealth bool) {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()

	s.RefreshSysInfo(ctx)

	// Run sequentially across apps to keep CPU/RAM spikes flat on a 1 GB droplet.
	for _, app := range s.appsSnapshot() {
		if ctx.Err() != nil {
			return
		}
		if doSync {
			st := gitops.Check(ctx, app.Path, app.Remote, app.Branch)
			s.mu.Lock()
			s.syncs[app.ID] = st
			s.mu.Unlock()
		}
		if doHealth {
			rep := health.Check(ctx, app)
			s.mu.Lock()
			s.healths[app.ID] = rep
			s.mu.Unlock()
		}
		s.refreshLive(ctx, app)
	}
}

// refreshLive finds the commit that the app runs now.
func (s *Server) refreshLive(ctx context.Context, app config.AppConfig) {
	s.mu.RLock()
	containers := s.healths[app.ID].Containers
	local := s.syncs[app.ID].LocalCommit
	s.mu.RUnlock()

	live := local // Static sites are served from the folder itself.
	if app.Type == config.AppTypeCompose {
		live = nil
		if t := liveSince(containers, s.deploys.LastSuccess(app)); !t.IsZero() {
			live = gitops.CommitAt(ctx, app.Path, t)
		}
	}
	s.mu.Lock()
	s.lives[app.ID] = live
	s.mu.Unlock()
}

// liveSince returns the last time the running containers were known to match
// the checked out commit, or zero if none run. A deploy that does not change the image keeps the old
// container, so the last successful deploy also counts.
func liveSince(containers []health.ContainerStatus, lastSuccess time.Time) time.Time {
	var newest time.Time
	for _, c := range containers {
		if strings.EqualFold(c.State, "running") && c.CreatedAt.After(newest) {
			newest = c.CreatedAt
		}
	}
	if !newest.IsZero() && lastSuccess.After(newest) {
		return lastSuccess
	}
	return newest
}

func (s *Server) RefreshApp(ctx context.Context, appID string) {
	app, ok := s.appByID(appID)
	if !ok {
		return
	}
	s.pollMu.Lock()
	defer s.pollMu.Unlock()

	st := gitops.Check(ctx, app.Path, app.Remote, app.Branch)
	rep := health.Check(ctx, app)
	sys := sysinfo.Collect(ctx, "/")

	s.mu.Lock()
	s.syncs[app.ID] = st
	s.healths[app.ID] = rep
	s.sys = sys
	s.mu.Unlock()
	s.refreshLive(ctx, app)
}

func (s *Server) RefreshSysInfo(ctx context.Context) {
	sys := sysinfo.Collect(ctx, "/")
	s.mu.Lock()
	s.sys = sys
	s.mu.Unlock()
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})

	s.mux.HandleFunc("GET /api/state", s.handleState)
	s.mux.HandleFunc("POST /api/sync", s.requireAction(s.handleSync))

	// Server filesystem browser & repository auto-inspector (for adding projects in UI).
	s.mux.HandleFunc("GET /api/fs/list", s.handleFSList)
	s.mux.HandleFunc("GET /api/fs/inspect", s.handleFSInspect)

	// Project CRUD (persisted atomically to config.json).
	s.mux.HandleFunc("POST /api/apps", s.requireAction(s.handleCreateApp))
	s.mux.HandleFunc("PUT /api/apps/{id}", s.requireAction(s.handleUpdateApp))
	s.mux.HandleFunc("DELETE /api/apps/{id}", s.requireAction(s.handleDeleteApp))

	// The .env file. Reading it also needs the action header, because it has secrets.
	s.mux.HandleFunc("GET /api/apps/{id}/env", s.requireAction(s.handleGetEnv))
	s.mux.HandleFunc("PUT /api/apps/{id}/env", s.requireAction(s.handlePutEnv))

	// Deploy & logs.
	s.mux.HandleFunc("POST /api/apps/{id}/deploy", s.requireAction(s.handleDeploy))
	s.mux.HandleFunc("GET /api/deploys/{id}", s.handleGetDeploy)
	s.mux.HandleFunc("GET /api/deploys/{id}/stream", s.handleStreamDeploy)
	s.mux.HandleFunc("POST /api/cleanup", s.requireAction(s.handleCleanup))

	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))
	s.mux.Handle("GET /", fileServer)
}

func (s *Server) requireAction(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Berth-Action") != "1" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing X-Berth-Action header"})
			return
		}
		if site := strings.ToLower(r.Header.Get("Sec-Fetch-Site")); site == "cross-site" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request blocked"})
			return
		}
		next(w, r)
	}
}

func (s *Server) snapshotState() StateResponse {
	s.mu.RLock()
	apps := make([]AppState, 0, len(s.cfg.Apps))
	for _, app := range s.cfg.Apps {
		apps = append(apps, AppState{
			Config: app,
			Sync:   s.syncs[app.ID],
			Health: s.healths[app.ID],

			DeployTimeoutMinutes: int(app.DeployTimeout() / time.Minute),
			LiveCommit:           s.lives[app.ID],
		})
	}
	sys := s.sys
	cleanupCfg := s.cfg.Cleanup
	s.mu.RUnlock()

	return StateResponse{
		ServerTime:    time.Now().UTC(),
		SysInfo:       sys,
		ActiveDeploy:  s.deploys.Active(),
		LastCleanup:   s.deploys.LastCleanup(),
		CleanupConfig: cleanupCfg,
		Apps:          apps,
		History:       s.deploys.History(),
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.snapshotState())
}

func (s *Server) handleFSList(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	showHidden := r.URL.Query().Get("hidden") == "1" || r.URL.Query().Get("hidden") == "true"
	res, err := fsbrowse.List(rawPath, showHidden)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleFSInspect(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	res, err := fsbrowse.Inspect(r.Context(), rawPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var app config.AppConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&app); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	expanded, _ := fsbrowse.ExpandPath(app.Path)
	app.Path = expanded
	if err := config.ValidateApp(&app); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if st, err := os.Stat(app.Path); err != nil || !st.IsDir() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("directory does not exist: %s", app.Path)})
		return
	}

	s.mu.Lock()
	for _, existing := range s.cfg.Apps {
		if existing.ID == app.ID {
			s.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("project id %q already exists", app.ID)})
			return
		}
		if filepath.Clean(existing.Path) == filepath.Clean(app.Path) {
			s.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("folder %q is already tracked by %q", app.Path, existing.Name)})
			return
		}
	}
	nextCfg := s.cfg
	nextCfg.Apps = append(append([]config.AppConfig(nil), s.cfg.Apps...), app)
	if s.cfgPath != "" {
		if err := config.Save(s.cfgPath, nextCfg); err != nil {
			s.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("save config: %v", err)})
			return
		}
	}
	s.cfg = nextCfg
	s.mu.Unlock()

	s.RefreshApp(r.Context(), app.ID)
	writeJSON(w, http.StatusCreated, s.snapshotState())
}

func (s *Server) handleUpdateApp(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var app config.AppConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&app); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	app.ID = id
	expanded, _ := fsbrowse.ExpandPath(app.Path)
	app.Path = expanded
	if err := config.ValidateApp(&app); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if st, err := os.Stat(app.Path); err != nil || !st.IsDir() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("directory does not exist: %s", app.Path)})
		return
	}

	s.mu.Lock()
	idx := -1
	for i, existing := range s.cfg.Apps {
		if existing.ID == id {
			idx = i
			continue
		}
		if filepath.Clean(existing.Path) == filepath.Clean(app.Path) {
			s.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("folder %q is already tracked by %q", app.Path, existing.Name)})
			return
		}
	}
	if idx == -1 {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown app id"})
		return
	}
	nextCfg := s.cfg
	nextApps := append([]config.AppConfig(nil), s.cfg.Apps...)
	nextApps[idx] = app
	nextCfg.Apps = nextApps
	if s.cfgPath != "" {
		if err := config.Save(s.cfgPath, nextCfg); err != nil {
			s.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("save config: %v", err)})
			return
		}
	}
	s.cfg = nextCfg
	s.mu.Unlock()

	s.RefreshApp(r.Context(), app.ID)
	writeJSON(w, http.StatusOK, s.snapshotState())
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if active := s.deploys.Active(); active != nil && active.AppID == id {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cannot remove project while a deploy is running for it"})
		return
	}

	s.mu.Lock()
	nextApps := make([]config.AppConfig, 0, len(s.cfg.Apps))
	found := false
	for _, existing := range s.cfg.Apps {
		if existing.ID == id {
			found = true
			continue
		}
		nextApps = append(nextApps, existing)
	}
	if !found {
		s.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown app id"})
		return
	}
	nextCfg := s.cfg
	nextCfg.Apps = nextApps
	if s.cfgPath != "" {
		if err := config.Save(s.cfgPath, nextCfg); err != nil {
			s.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fmt.Sprintf("save config: %v", err)})
			return
		}
	}
	s.cfg = nextCfg
	delete(s.syncs, id)
	delete(s.healths, id)
	delete(s.lives, id)
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, s.snapshotState())
}

// envApp returns the project for an env request, or writes an error.
func (s *Server) envApp(w http.ResponseWriter, r *http.Request) (config.AppConfig, bool) {
	app, ok := s.appByID(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown app id"})
		return app, false
	}
	if app.Type != config.AppTypeCompose {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Berth can edit env variables only for Compose projects"})
		return app, false
	}
	return app, true
}

func (s *Server) handleGetEnv(w http.ResponseWriter, r *http.Request) {
	app, ok := s.envApp(w, r)
	if !ok {
		return
	}
	file, err := envfile.Load(r.Context(), app.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, file)
}

func (s *Server) handlePutEnv(w http.ResponseWriter, r *http.Request) {
	app, ok := s.envApp(w, r)
	if !ok {
		return
	}
	var body struct{ Text, Revision string }
	// JSON can use up to 6 bytes for one character.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 7*envfile.MaxSize)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the request is not valid or is too large"})
		return
	}
	var file envfile.File
	err := s.deploys.WhenIdle(func() (err error) {
		file, err = envfile.Save(r.Context(), app.Path, body.Text, body.Revision)
		return err
	})
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, deploy.ErrBusy) || errors.Is(err, envfile.ErrChanged) {
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"revision": file.Revision})
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	appID := strings.TrimSpace(r.URL.Query().Get("app"))
	if appID != "" {
		if _, ok := s.appByID(appID); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown app id"})
			return
		}
		s.RefreshApp(r.Context(), appID)
	} else {
		s.RefreshAll(r.Context(), true, true)
	}
	writeJSON(w, http.StatusOK, s.snapshotState())
}

func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	app, ok := s.appByID(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown app id"})
		return
	}

	summary, err := s.deploys.Start(context.Background(), app, func(appID string) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		s.RefreshApp(ctx, appID)
	})
	if err != nil {
		if errors.Is(err, deploy.ErrBusy) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, summary)
}

func (s *Server) handleGetDeploy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.deploys.GetRecord(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "deploy not found"})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleStreamDeploy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	active, initial, ch, done, unsub, err := s.deploys.Subscribe(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "deploy not found"})
		return
	}
	defer unsub()

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sendEvent := func(event string, payload any) bool {
		raw, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	meta := initial
	meta.Logs = nil
	if !sendEvent("meta", meta) {
		return
	}
	lastSeq := 0
	for _, line := range initial.Logs {
		if !sendEvent("log", line) {
			return
		}
		lastSeq = line.Seq
	}

	if !active {
		sendEvent("done", meta)
		return
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case line := <-ch:
			if line.Seq <= lastSeq {
				continue
			}
			lastSeq = line.Seq
			if !sendEvent("log", line) {
				return
			}
		case <-done:
			for {
				select {
				case line := <-ch:
					if line.Seq > lastSeq {
						lastSeq = line.Seq
						_ = sendEvent("log", line)
					}
				default:
					if finalRec, ok := s.deploys.GetRecord(id); ok {
						finalRec.Logs = nil
						_ = sendEvent("done", finalRec)
					}
					return
				}
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleCleanup(w http.ResponseWriter, r *http.Request) {
	res, err := s.deploys.RunCleanup(r.Context(), "manual")
	if err != nil {
		if errors.Is(err, deploy.ErrBusy) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.RefreshSysInfo(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"result": res,
		"state":  s.snapshotState(),
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
