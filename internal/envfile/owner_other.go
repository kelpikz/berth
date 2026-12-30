//go:build !unix

package envfile

import "io/fs"

func copyOwner(string, fs.FileInfo) error { return nil }
