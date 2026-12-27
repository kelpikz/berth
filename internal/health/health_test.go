package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"berth/internal/config"
)

func TestParseComposePS_NDJSONAndArray(t *testing.T) {
	ndjson := []byte(`{"Name":"api","Service":"api","State":"running","Health":"healthy","Status":"Up 2 hours (healthy)"}
{"Name":"caddy","Service":"caddy","State":"exited","Health":"","Status":"Exited (0)"}`)

	filtered := ParseComposePS(ndjson, "api")
	if len(filtered) != 1 || filtered[0].Service != "api" || filtered[0].Health != "healthy" {
		t.Fatalf("unexpected filtered NDJSON result: %+v", filtered)
	}

	for raw, want := range map[string]time.Time{
		"2026-12-27 07:55:54 +0000 UTC":                 time.Date(2026, 12, 27, 7, 55, 54, 0, time.UTC),
		"2026-12-27 13:25:54 +0530 India Standard Time": time.Date(2026, 12, 27, 7, 55, 54, 0, time.UTC),
		"2026-12-27 13:40:54 +0545 +0545":               time.Date(2026, 12, 27, 7, 55, 54, 0, time.UTC),
		"":                                              {},
	} {
		got := ParseComposePS([]byte(`{"Name":"api","CreatedAt":"`+raw+`"}`), "")
		if len(got) != 1 || !got[0].CreatedAt.Equal(want) {
			t.Errorf("CreatedAt %q: got %+v, want %s", raw, got, want)
		}
	}

	arr := []byte(`[{"Name":"files-files-1","Service":"files","State":"running","Health":"","Status":"Up 10 minutes"}]`)
	parsedArr := ParseComposePS(arr, "files")
	if len(parsedArr) != 1 || parsedArr[0].State != "running" {
		t.Fatalf("unexpected array result: %+v", parsedArr)
	}
}

func TestComputeOverall(t *testing.T) {
	okHTTP := []HTTPCheck{{URL: "https://example.com/healthz", OK: true, StatusCode: 200}}
	badHTTP := []HTTPCheck{{URL: "https://example.com/healthz", OK: false, StatusCode: 502}}
	runningHealthy := []ContainerStatus{{Name: "app", State: "running", Health: "healthy"}}
	runningUnhealthy := []ContainerStatus{{Name: "app", State: "running", Health: "unhealthy"}}
	exited := []ContainerStatus{{Name: "app", State: "exited"}}

	if got := ComputeOverall(config.AppTypeStatic, nil, "", okHTTP); got != OverallHealthy {
		t.Fatalf("static healthy = %s", got)
	}
	if got := ComputeOverall(config.AppTypeStatic, nil, "", badHTTP); got != OverallDown {
		t.Fatalf("static down = %s", got)
	}
	if got := ComputeOverall(config.AppTypeCompose, runningHealthy, "", okHTTP); got != OverallHealthy {
		t.Fatalf("compose healthy = %s", got)
	}
	if got := ComputeOverall(config.AppTypeCompose, runningHealthy, "", badHTTP); got != OverallDegraded {
		t.Fatalf("compose container up + http bad should be degraded, got %s", got)
	}
	if got := ComputeOverall(config.AppTypeCompose, runningUnhealthy, "", okHTTP); got != OverallDegraded {
		t.Fatalf("compose container unhealthy + http ok should be degraded, got %s", got)
	}
	if got := ComputeOverall(config.AppTypeCompose, exited, "", badHTTP); got != OverallDown {
		t.Fatalf("compose exited + http bad should be down, got %s", got)
	}
}

func TestCheckStaticHTTP(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer okSrv.Close()

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer badSrv.Close()

	rep := Check(context.Background(), config.AppConfig{
		ID:         "site",
		Type:       config.AppTypeStatic,
		HealthURLs: []string{okSrv.URL, badSrv.URL},
	})
	if rep.Overall != OverallDegraded {
		t.Fatalf("expected degraded when 1 of 2 endpoints fails, got %s", rep.Overall)
	}
	if len(rep.HTTP) != 2 || !rep.HTTP[0].OK || rep.HTTP[1].OK {
		t.Fatalf("unexpected HTTP checks: %+v", rep.HTTP)
	}
}
