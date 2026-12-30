// Package envfile reads and saves the .env file of a project. No error from
// this package contains text from the file.
package envfile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"berth/internal/gitops"
)

// MaxSize is the largest file that Berth edits, in bytes.
const MaxSize = 64 * 1024

const name = ".env"

// ErrChanged means that the file is not the one that the user opened.
var ErrChanged = errors.New("the .env file changed after you opened it, so Berth did not save. Copy your changes, close this window and open it again")

type File struct {
	Text   string `json:"text"` // Always with \n line endings.
	Exists bool   `json:"exists"`
	// Revision changes when the file or its folder changes.
	Revision string `json:"revision"`

	crlf bool
	info fs.FileInfo
}

// Load reads the .env file in dir. A missing file is not an error.
func Load(ctx context.Context, dir string) (File, error) {
	ignored, err := gitops.Ignores(ctx, dir, name)
	if err != nil {
		return File{}, fmt.Errorf("check that Git ignores .env: %w", err)
	}
	if !ignored {
		return File{}, errors.New("Git does not ignore .env in this project, so your secrets could get into a commit. Add .env to .gitignore, and remove the file from the repo if it is there")
	}

	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return File{Revision: revision(dir, false, nil)}, nil
	}
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, errors.New(".env is a link or a folder, so Berth cannot edit it")
	}
	if info.Size() > MaxSize {
		return File{}, errTooLarge
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if err := checkText(text); err != nil {
		return File{}, err
	}
	return File{
		Text:     text,
		Exists:   true,
		Revision: revision(dir, true, raw),
		crlf:     bytes.Contains(raw, []byte("\r\n")),
		info:     info,
	}, nil
}

// Save replaces the .env file in dir if it still has the given revision.
// The caller must make sure that only one Save runs at a time.
func Save(ctx context.Context, dir, text, rev string) (File, error) {
	old, err := Load(ctx, dir)
	if err != nil {
		return File{}, err
	}
	if old.Revision != rev {
		return File{}, ErrChanged
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if err := checkText(text); err != nil {
		return File{}, err
	}
	if err := check(old.Text, text); err != nil {
		return File{}, err
	}
	raw := text
	if old.crlf {
		raw = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if len(raw) > MaxSize {
		return File{}, errTooLarge
	}

	// The temporary file is in the .git folder, so Git can never see it.
	gitDir, err := gitops.GitDir(ctx, dir)
	if err != nil {
		return File{}, err
	}
	tmp := filepath.Join(gitDir, "berth-env.tmp")
	defer os.Remove(tmp)
	if err := writeNew(tmp, raw); err != nil {
		return File{}, err
	}
	// Without the correct owner, other tools on the server cannot read the file.
	owner := old.info
	if owner == nil {
		if owner, err = os.Stat(dir); err != nil {
			return File{}, err
		}
	}
	if err := copyOwner(tmp, owner); err != nil {
		return File{}, fmt.Errorf("set the owner of .env: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return File{}, err
	}
	return File{Text: text, Exists: true, Revision: revision(dir, true, []byte(raw))}, nil
}

var errTooLarge = fmt.Errorf(".env is larger than %d KB, so Berth cannot edit it", MaxSize/1024)

// checkText refuses text that a browser text box would change.
func checkText(text string) error {
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\r\x00") {
		return errors.New(".env contains characters that Berth cannot edit safely. Edit it on the server")
	}
	return nil
}

// writeNew makes a new file that only its owner can read.
func writeNew(path, text string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Sync(), f.Close())
}

func revision(dir string, exists bool, raw []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %t\n", filepath.Clean(dir), exists)
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
