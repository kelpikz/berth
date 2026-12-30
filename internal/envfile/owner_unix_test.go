//go:build unix

package envfile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Berth usually runs as root, but the project belongs to a normal user.
func TestSaveKeepsOwner(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("only root can change the owner of a file")
	}
	for _, tc := range []struct {
		what     string
		old      []byte
		uid, gid int
	}{
		{"new file gets the owner of the folder", nil, 1000, 1001},
		{"old file keeps its owner", []byte("A=1\n"), 2000, 2001},
	} {
		dir := newRepo(t, tc.old)
		if err := os.Chown(dir, 1000, 1001); err != nil {
			t.Fatal(err)
		}
		if tc.old != nil {
			if err := os.Chown(filepath.Join(dir, name), tc.uid, tc.gid); err != nil {
				t.Fatal(err)
			}
		}
		f, err := Load(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Save(ctx, dir, "A=2\n", f.Revision); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		st := info.Sys().(*syscall.Stat_t)
		t.Logf("%s: owner %d:%d, mode %v", tc.what, st.Uid, st.Gid, info.Mode())
		if int(st.Uid) != tc.uid || int(st.Gid) != tc.gid || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: got %d:%d %v", tc.what, st.Uid, st.Gid, info.Mode())
		}
	}
}
