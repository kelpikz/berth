package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"berth/internal/config"
	"berth/internal/deploy"
)

func TestHostCheck(t *testing.T) {
	cfg := config.Default()
	cfg.AllowedHosts = []string{"berth.home", "Other.home:9090"}
	mgr, err := deploy.NewManager(t.TempDir(), cfg.Cleanup)
	if err != nil {
		t.Fatal(err)
	}
	h := New(cfg, "", mgr).Handler()

	for host, want := range map[string]int{
		"localhost:9090":         http.StatusOK,
		"127.0.0.1:9090":         http.StatusOK,
		"100.101.102.103":        http.StatusOK,
		"[::1]":                  http.StatusOK,
		"[::1]:9090":             http.StatusOK,
		"droplet.tail1.ts.net":   http.StatusOK,
		"Droplet.Tail1.TS.net.":  http.StatusOK,
		"BERTH.home:9090":        http.StatusOK,
		"other.home":             http.StatusOK,
		"evil.example:9090":      http.StatusForbidden,
		"ts.net.evil.example":    http.StatusForbidden,
		".ts.net":                http.StatusForbidden,
		"evilts.net":             http.StatusForbidden,
		"localhost.evil.example": http.StatusForbidden,
		"127.0.0.1.evil.example": http.StatusForbidden,
		"":                       http.StatusForbidden,
	} {
		for _, path := range []string{"/api/state", "/"} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Host = host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			t.Logf("%-24q %-11s -> %d", host, path, w.Code)
			if w.Code != want {
				t.Errorf("Host %q %s: got %d, want %d", host, path, w.Code, want)
			}
		}
	}
}
