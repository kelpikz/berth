package envfile

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const secret = "FAKE_SECRET_123"

var ctx = context.Background()

func TestMain(m *testing.M) {
	// Lets git use the test folders.
	os.Setenv("GIT_CONFIG_COUNT", "1")
	os.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
	os.Setenv("GIT_CONFIG_VALUE_0", "*")
	os.Exit(m.Run())
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// newRepo makes a repo that ignores .env. A nil env makes no .env file.
func newRepo(t *testing.T, env []byte) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	write(t, dir, ".git/info/exclude", []byte(".env\n"))
	if env != nil {
		write(t, dir, name, env)
	}
	return dir
}

func write(t *testing.T, dir, name string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSave(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old        []byte
		text, want string
	}{
		{"change a value", []byte("A=1\nB=2\n"), "A=1\nB=3\n", "A=1\nB=3\n"},
		{"keep Windows line endings", []byte("A=1\r\nB=2\r\n"), "A=1\nB=3\n", "A=1\r\nB=3\r\n"},
		{"new file", nil, "A=1\n", "A=1\n"},
		{"empty the file", []byte("A=1\n"), "", ""},
		{"multi-line value", []byte(""), "KEY=\"line 1\nline 2\"\n# 'note\nB='a\"b'\n", "KEY=\"line 1\nline 2\"\n# 'note\nB='a\"b'\n"},
		// In Compose, \' does not end a value, also in single quotes. So this is all one value.
		{"escaped quote", []byte(""), "A='x\\'\nDOCKER_HOST=1\n# '\n", "A='x\\'\nDOCKER_HOST=1\n# '\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := newRepo(t, tc.old)
			f, err := Load(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			if f.Exists != (tc.old != nil) || strings.Contains(f.Text, "\r") {
				t.Errorf("got %+v", f)
			}
			saved, err := Save(ctx, dir, tc.text, f.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if got := read(t, dir); got != tc.want {
				t.Errorf("file is %q, want %q", got, tc.want)
			}
			if again, err := Load(ctx, dir); err != nil || again.Revision != saved.Revision {
				t.Errorf("the revision from Save is wrong: %v", err)
			}
			if out := git(t, dir, "status", "--porcelain"); out != "" {
				t.Errorf("the folder is not clean: %s", out)
			}
			if _, err := os.Stat(filepath.Join(dir, ".git", "berth-env.tmp")); err == nil {
				t.Error("the temporary file is still there")
			}
			if info, _ := os.Stat(filepath.Join(dir, name)); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Errorf("file mode is %v", info.Mode())
			}
		})
	}
}

func TestSaveRefuses(t *testing.T) {
	const old = "A=" + secret + "\nCOMPOSE_FILE=a.yaml\n"
	for _, tc := range []struct{ name, text, want string }{
		{"missing quote", old + "B=\"" + secret + "\nC=1\n", "line 3: the closing quote is missing"},
		{"bad name", old + "\n" + secret + "+x=1\n", "line 4: a name can contain only"},
		{"space in name", old + "MY " + secret + "=1", "line 3: a name can contain only"},
		{"no name", old + "=" + secret, "line 3: the name is missing"},
		{"changed setting", strings.Replace(old, "a.yaml", secret, 1), "change or remove COMPOSE_FILE"},
		{"removed setting", "A=1\n", "change or remove COMPOSE_FILE"},
		{"new setting", old + "export DOCKER_HOST=" + secret, "change or remove DOCKER_HOST"},
		{"new setting after a quote", old + "B='1'DOCKER_HOST=" + secret, "change or remove DOCKER_HOST"},
		{"new setting after a rare space", old + "B=\u2000'\nDOCKER_HOST=" + secret + "\n# '", "change or remove DOCKER_HOST"},
		{"setting twice", "COMPOSE_FILE=" + secret + "\n" + old, "change or remove COMPOSE_FILE"},
		{"rare space in name", old + "B\u2000=" + secret, "line 3: a name can contain only"},
		{"export without a name", old + "export\nB=" + secret, "line 3: the name is missing"},
		{"new setting after a backslash", old + "B='1\\\\'\nDOCKER_HOST=" + secret, "change or remove DOCKER_HOST"},
		{"too large", old + "#" + strings.Repeat("x", MaxSize), "larger than 64 KB"},
		{"carriage return", old + "B=1\r2", "characters that Berth cannot edit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := newRepo(t, []byte(old))
			f, err := Load(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			_, err = Save(ctx, dir, tc.text, f.Revision)
			t.Logf("message: %v", err)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want %q", tc.want)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Error("the message contains the secret")
			}
			if read(t, dir) != old {
				t.Error("the file changed")
			}
		})
	}
}

// A file with an error or a Docker setting must still be easy to repair.
func TestSaveRepairsFile(t *testing.T) {
	const old = "A=\"1\nCOMPOSE_FILE=a.yaml\n"
	dir := newRepo(t, []byte(old))
	f, err := Load(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Save(ctx, dir, "A=\"1\"\nCOMPOSE_FILE=a.yaml\n", f.Revision); err != nil {
		t.Error(err)
	}
}

func TestSaveKeepsNewerFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  []byte
		edit func(dir string)
		now  string
	}{
		{"other change", []byte("A=1\n"), func(dir string) { write(t, dir, name, []byte("A=2\n")) }, "A=2\n"},
		{"file added", nil, func(dir string) { write(t, dir, name, nil) }, ""},
	} {
		dir := newRepo(t, tc.old)
		f, err := Load(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		tc.edit(dir)
		if _, err := Save(ctx, dir, "A=3\n", f.Revision); !errors.Is(err, ErrChanged) {
			t.Errorf("%s: got error %v", tc.name, err)
		}
		if got := read(t, dir); got != tc.now {
			t.Errorf("%s: file is %q", tc.name, got)
		}
	}

	// The same text in another project is not the same file.
	a, _ := Load(ctx, newRepo(t, []byte("A=1\n")))
	other := newRepo(t, []byte("A=1\n"))
	if _, err := Save(ctx, other, "A=3\n", a.Revision); !errors.Is(err, ErrChanged) {
		t.Errorf("other project: got error %v", err)
	}
}

func TestLoadRefuses(t *testing.T) {
	refused := func(what, dir, want string) {
		t.Helper()
		f, err := Load(ctx, dir)
		t.Logf("%s: %v", what, err)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), secret) || f.Text != "" {
			t.Errorf("%s: got %+v, %v", what, f, err)
		}
	}

	dir := newRepo(t, []byte(secret))
	write(t, dir, ".git/info/exclude", nil)
	refused("not ignored", dir, "does not ignore .env")

	dir = newRepo(t, []byte(secret))
	git(t, dir, "add", "-f", name)
	refused("tracked", dir, "does not ignore .env")

	refused("too large", newRepo(t, make([]byte, MaxSize+1)), "larger than 64 KB")
	refused("not text", newRepo(t, []byte(secret+"\xff")), "cannot edit safely")
	refused("no repo", t.TempDir(), "check that Git ignores .env")

	dir = newRepo(t, nil)
	if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	refused("folder", dir, "link or a folder")

	dir = newRepo(t, nil)
	write(t, dir, "target", []byte(secret))
	if err := os.Symlink(filepath.Join(dir, "target"), filepath.Join(dir, name)); err != nil {
		t.Skipf("cannot make a link on this computer: %v", err)
	}
	refused("link", dir, "link or a folder")
}
