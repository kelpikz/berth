//go:build unix

package envfile

import (
	"io/fs"
	"os"
	"syscall"
)

// copyOwner gives path the same owner and group as from. A normal user cannot
// change the owner of a file, so then Berth keeps its own new files, but it does
// not take over a file of another user. The group has no access, so it can differ.
func copyOwner(path string, from fs.FileInfo) error {
	st, ok := from.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if euid := os.Geteuid(); euid != 0 && (from.IsDir() || int(st.Uid) == euid) {
		return nil
	}
	return os.Chown(path, int(st.Uid), int(st.Gid))
}
