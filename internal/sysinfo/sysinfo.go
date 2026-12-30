package sysinfo

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"time"

	"berth/internal/process"
)

type Snapshot struct {
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	CheckedAt     time.Time         `json:"checked_at"`
	Memory        MemoryInfo        `json:"memory"`
	Disk          DiskInfo          `json:"disk"`
	Docker        []DockerSpaceItem `json:"docker,omitempty"`
	DockerError   string            `json:"docker_error,omitempty"`
	LowMemoryWarn string            `json:"low_memory_warn,omitempty"`
}

type MemoryInfo struct {
	Available    bool   `json:"available"`
	MemTotalMB   uint64 `json:"mem_total_mb"`
	MemUsedMB    uint64 `json:"mem_used_mb"`
	MemAvailMB   uint64 `json:"mem_avail_mb"`
	SwapTotalMB  uint64 `json:"swap_total_mb"`
	SwapUsedMB   uint64 `json:"swap_used_mb"`
	SwapFreeMB   uint64 `json:"swap_free_mb"`
}

type DiskInfo struct {
	Available   bool    `json:"available"`
	Path        string  `json:"path"`
	TotalGB     float64 `json:"total_gb"`
	UsedGB      float64 `json:"used_gb"`
	FreeGB      float64 `json:"free_gb"`
	UsedPercent float64 `json:"used_percent"`
}

type DockerSpaceItem struct {
	Type        string `json:"type"`
	TotalCount  string `json:"total_count"`
	Active      string `json:"active"`
	Size        string `json:"size"`
	Reclaimable string `json:"reclaimable"`
}

func Collect(ctx context.Context, diskPath string) Snapshot {
	if diskPath == "" {
		diskPath = "/"
	}
	snap := Snapshot{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		CheckedAt: time.Now().UTC(),
		Memory:    readMemory(),
		Disk:      readDisk(diskPath),
	}

	if snap.Memory.Available && snap.Memory.MemTotalMB <= 1536 && snap.Memory.SwapTotalMB == 0 {
		snap.LowMemoryWarn = "No swap detected on a <=1.5 GB RAM host; Docker builds may OOM without 2 GB swap."
	}

	items, err := readDockerDF(ctx)
	if err != nil {
		snap.DockerError = err.Error()
	} else {
		snap.Docker = items
	}
	return snap
}

func readDockerDF(ctx context.Context) ([]DockerSpaceItem, error) {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	cmd := process.CommandContext(cctx, "docker", "system", "df", "--format", "{{json .}}")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, &simpleError{msg: msg}
	}

	return ParseDockerDF(out.Bytes()), nil
}

type dockerDFRow struct {
	Type        string `json:"Type"`
	TotalCount  string `json:"TotalCount"`
	Active      string `json:"Active"`
	Size        string `json:"Size"`
	Reclaimable string `json:"Reclaimable"`
}

func ParseDockerDF(raw []byte) []DockerSpaceItem {
	var items []DockerSpaceItem
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row dockerDFRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		items = append(items, DockerSpaceItem{
			Type:        row.Type,
			TotalCount:  row.TotalCount,
			Active:      row.Active,
			Size:        row.Size,
			Reclaimable: row.Reclaimable,
		})
	}
	return items
}

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }
