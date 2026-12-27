package health

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"berth/internal/config"
)

const (
	OverallHealthy  = "healthy"
	OverallDegraded = "degraded"
	OverallDown     = "down"
	OverallUnknown  = "unknown"
)

type ContainerStatus struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	State   string `json:"state"`
	Health  string `json:"health,omitempty"`
	Status  string `json:"status"`

	CreatedAt time.Time `json:"created_at,omitzero"`
}

type HTTPCheck struct {
	URL        string `json:"url"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
	Error      string `json:"error,omitempty"`
}

type Report struct {
	Overall        string            `json:"overall"`
	Containers     []ContainerStatus `json:"containers,omitempty"`
	ContainerError string            `json:"container_error,omitempty"`
	HTTP           []HTTPCheck       `json:"http,omitempty"`
	CheckedAt      time.Time         `json:"checked_at"`
}

var httpClient = &http.Client{
	Timeout: 6 * time.Second,
}

// Check evaluates both container state (for compose apps) and HTTP health URLs.
func Check(ctx context.Context, app config.AppConfig) Report {
	report := Report{
		Overall:   OverallUnknown,
		CheckedAt: time.Now().UTC(),
	}

	if app.Type == config.AppTypeCompose {
		containers, err := inspectCompose(ctx, app.Path, app.ComposeService)
		if err != nil {
			report.ContainerError = err.Error()
		} else {
			report.Containers = containers
		}
	}

	for _, u := range app.HealthURLs {
		report.HTTP = append(report.HTTP, checkHTTP(ctx, u))
	}

	report.Overall = ComputeOverall(app.Type, report.Containers, report.ContainerError, report.HTTP)
	return report
}

func ComputeOverall(appType string, containers []ContainerStatus, containerErr string, checks []HTTPCheck) string {
	httpOKCount := 0
	for _, c := range checks {
		if c.OK {
			httpOKCount++
		}
	}
	hasHTTP := len(checks) > 0
	allHTTPOK := hasHTTP && httpOKCount == len(checks)
	anyHTTPOK := httpOKCount > 0

	if appType == config.AppTypeStatic {
		if !hasHTTP {
			return OverallUnknown
		}
		if allHTTPOK {
			return OverallHealthy
		}
		if anyHTTPOK {
			return OverallDegraded
		}
		return OverallDown
	}

	// Compose app: combine Docker container signal + HTTP signal.
	containerHealthy := false
	containerRunning := false
	containerUnhealthy := false

	if containerErr == "" && len(containers) > 0 {
		runningCount := 0
		for _, c := range containers {
			state := strings.ToLower(strings.TrimSpace(c.State))
			h := strings.ToLower(strings.TrimSpace(c.Health))
			if state == "running" {
				runningCount++
				if h == "unhealthy" || h == "starting" {
					containerUnhealthy = true
				}
			} else if state == "restarting" {
				containerUnhealthy = true
			}
		}
		containerRunning = runningCount == len(containers)
		containerHealthy = containerRunning && !containerUnhealthy
	}

	if !hasHTTP {
		if containerHealthy {
			return OverallHealthy
		}
		if containerRunning || containerUnhealthy {
			return OverallDegraded
		}
		return OverallDown
	}

	if containerHealthy && allHTTPOK {
		return OverallHealthy
	}
	if containerRunning || anyHTTPOK {
		return OverallDegraded
	}
	return OverallDown
}

func checkHTTP(ctx context.Context, rawURL string) HTTPCheck {
	res := HTTPCheck{URL: rawURL}
	start := time.Now()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		res.Error = err.Error()
		res.LatencyMS = time.Since(start).Milliseconds()
		return res
	}
	req.Header.Set("User-Agent", "berth-healthcheck/1.0")

	resp, err := httpClient.Do(req)
	res.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	res.StatusCode = resp.StatusCode
	res.OK = resp.StatusCode >= 200 && resp.StatusCode < 400
	if !res.OK {
		res.Error = http.StatusText(resp.StatusCode)
	}
	return res
}

func inspectCompose(ctx context.Context, dir, service string) ([]ContainerStatus, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	args := []string{"compose", "ps", "--all", "--format", "json"}
	if strings.TrimSpace(service) != "" {
		args = append(args, service)
	}

	cmd := exec.CommandContext(cctx, "docker", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, &checkError{msg: msg}
	}

	return ParseComposePS(stdout.Bytes(), service), nil
}

type composePSRow struct {
	Name    string `json:"Name"`
	Service string `json:"Service"`
	State   string `json:"State"`
	Health  string `json:"Health"`
	Status  string `json:"Status"`

	CreatedAt string `json:"CreatedAt"`
}

// ParseComposePS supports both Compose v2.21+ NDJSON and older JSON-array output.
func ParseComposePS(raw []byte, serviceFilter string) []ContainerStatus {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	var rows []composePSRow
	if trimmed[0] == '[' {
		_ = json.Unmarshal(trimmed, &rows)
	} else {
		for _, line := range strings.Split(string(trimmed), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var r composePSRow
			if err := json.Unmarshal([]byte(line), &r); err == nil && (r.Name != "" || r.Service != "") {
				rows = append(rows, r)
			}
		}
	}

	var out []ContainerStatus
	for _, r := range rows {
		if serviceFilter != "" && r.Service != "" && r.Service != serviceFilter {
			continue
		}
		out = append(out, ContainerStatus{
			Name:    r.Name,
			Service: r.Service,
			State:   r.State,
			Health:  r.Health,
			Status:  r.Status,

			CreatedAt: parseCreatedAt(r.CreatedAt),
		})
	}
	return out
}

// parseCreatedAt reads a time such as "2026-12-27 07:55:54 +0000 UTC". It
// ignores the zone name, which has many forms. It returns zero if it fails.
func parseCreatedAt(s string) time.Time {
	fields := strings.Fields(s)
	if len(fields) < 3 {
		return time.Time{}
	}
	t, _ := time.Parse("2006-01-02 15:04:05 -0700", strings.Join(fields[:3], " "))
	return t
}

type checkError struct{ msg string }

func (e *checkError) Error() string { return e.msg }
