package server

import (
	"testing"
	"time"

	"berth/internal/health"
)

func TestLiveSince(t *testing.T) {
	old := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	newer := old.Add(time.Hour)
	containers := []health.ContainerStatus{{State: "running", CreatedAt: old}}

	for _, tc := range []struct {
		name        string
		containers  []health.ContainerStatus
		lastSuccess time.Time
		want        time.Time
	}{
		{"no deploy record", containers, time.Time{}, old},
		{"deploy kept the container", containers, newer, newer},
		{"container is newer than the deploy", []health.ContainerStatus{{State: "running", CreatedAt: old}, {State: "running", CreatedAt: newer}}, old, newer},
		{"new container did not start", []health.ContainerStatus{{State: "running", CreatedAt: old}, {State: "created", CreatedAt: newer}}, time.Time{}, old},
		{"all stopped", []health.ContainerStatus{{State: "exited", CreatedAt: old}}, newer, time.Time{}},
		{"unknown creation time", []health.ContainerStatus{{State: "running"}}, newer, time.Time{}},
		{"no containers", nil, newer, time.Time{}},
	} {
		if got := liveSince(tc.containers, tc.lastSuccess); !got.Equal(tc.want) {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}
