package cleanup

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"berth/internal/config"
	"berth/internal/process"
)

type Result struct {
	RanAt      time.Time `json:"ran_at"`
	Trigger    string    `json:"trigger"`
	Success    bool      `json:"success"`
	Summary    string    `json:"summary"`
	Output     string    `json:"output,omitempty"`
	Error      string    `json:"error,omitempty"`
	DurationMS int64     `json:"duration_ms"`
}

// Run prunes dangling Docker images and caps BuildKit builder cache safely
// without touching volumes or images used by active containers.
func Run(ctx context.Context, cfg config.CleanupConfig, trigger string, emit func(string)) Result {
	start := time.Now()
	res := Result{
		RanAt:   start.UTC(),
		Trigger: trigger,
		Success: true,
	}

	var outLines []string
	var reclaimed []string
	logLine := func(s string) {
		outLines = append(outLines, s)
		if emit != nil {
			emit(s)
		}
	}

	// 1. Prune dangling (untagged) images left behind by rebuilds.
	logLine("$ docker image prune -f")
	imgOut, err := runDocker(ctx, 2*time.Minute, "image", "prune", "-f")
	if imgOut != "" {
		for _, l := range strings.Split(strings.TrimSpace(imgOut), "\n") {
			logLine(l)
			if strings.Contains(strings.ToLower(l), "reclaimed space") {
				reclaimed = append(reclaimed, "images: "+strings.TrimSpace(l))
			}
		}
	}
	if err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("docker image prune: %v", err)
		logLine("ERROR: " + res.Error)
		res.Output = strings.Join(outLines, "\n")
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}

	// 2. Cap BuildKit cache size so rebuilds stay fast while disk stays bounded.
	keep := strings.TrimSpace(cfg.BuilderKeepStorage)
	if keep == "" {
		keep = config.DefaultBuilderKeepStorage
	}
	logLine("$ docker builder prune -f --keep-storage=" + keep)
	buildOut, err := runDocker(ctx, 2*time.Minute, "builder", "prune", "-f", "--keep-storage="+keep)
	if err != nil {
		// Fallback for older Docker versions without --keep-storage.
		logLine("Retrying builder prune with age filter (until=168h)...")
		buildOut, err = runDocker(ctx, 2*time.Minute, "builder", "prune", "-f", "--filter", "until=168h")
	}
	if buildOut != "" {
		for _, l := range strings.Split(strings.TrimSpace(buildOut), "\n") {
			logLine(l)
			if strings.Contains(strings.ToLower(l), "total:") || strings.Contains(strings.ToLower(l), "reclaimed space") {
				reclaimed = append(reclaimed, "cache: "+strings.TrimSpace(l))
			}
		}
	}
	if err != nil {
		res.Success = false
		res.Error = fmt.Sprintf("docker builder prune: %v", err)
		logLine("ERROR: " + res.Error)
	}

	if len(reclaimed) > 0 {
		res.Summary = strings.Join(reclaimed, " | ")
	} else if res.Success {
		res.Summary = "Pruned dangling images and builder cache"
	}
	res.Output = strings.Join(outLines, "\n")
	res.DurationMS = time.Since(start).Milliseconds()
	return res
}

func runDocker(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := process.CommandContext(cctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}
