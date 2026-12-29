package docker

import (
	"strings"
	"testing"
)

func TestHideCompose(t *testing.T) {
	const secret = "FAKE_SECRET"
	var got []string
	emit := HideCompose(func(line string) { got = append(got, line) })
	for _, line := range []string{
		`time="2026-12-30T00:00:00Z" level=warning msg="The \"FAKE_SECRET\" variable is not set."`,
		`time=2026-12-30T00:00:00Z level=WARN msg="The \"FAKE_SECRET\" variable is not set."`,
		`WARN[0000] The "FAKE_SECRET" variable is not set.`,
		"\x1b[33mWARN\x1b[0m[0000] The \"FAKE_SECRET\" name is not valid",
		`failed to read /srv/api/.env.api: line 3: unterminated quoted value "FAKE_SECRET`,
		"#5 [2/2] RUN go build",
		"failed to solve: exit code: 1",
	} {
		emit(line)
	}
	all := strings.Join(got, "\n")
	if strings.Contains(all, secret) {
		t.Errorf("the secret leaked:\n%s", all)
	}
	// One warning from Berth, then the two build lines.
	if len(got) != 3 || !strings.HasPrefix(got[0], "WARNING: ") || got[1] != "#5 [2/2] RUN go build" {
		t.Errorf("got lines:\n%s", all)
	}
}

func TestServerCommand(t *testing.T) {
	got := ServerCommand("/srv/it's", "compose", "up", "-d", "api; whoami")
	want := `cd '/srv/it'\''s' && docker compose up -d 'api; whoami'`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
