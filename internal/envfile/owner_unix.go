//go:build unix

package envfile

import (
	"io/fs"
	"os"
	"syscall"
)

// copyOwner gives path the same owner and group as from.
func copyOwner(path string, from fs.FileInfo) error {
	st, ok := from.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return os.Chown(path, int(st.Uid), int(st.Gid))
}
