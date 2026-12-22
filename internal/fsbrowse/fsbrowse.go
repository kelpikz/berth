package fsbrowse

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"berth/internal/config"
	"berth/internal/gitops"
)

var composeFiles = []string{
	"compose.yaml",
	"compose.yml",
	"docker-compose.yml",
	"docker-compose.yaml",
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

type DirEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	IsGit      bool   `json:"is_git"`
	HasCompose bool   `json:"has_compose"`
	Hidden     bool   `json:"hidden,omitempty"`
}

type ListResult struct {
	Path        string     `json:"path"`
	DisplayPath string     `json:"display_path"`
	Parent      string     `json:"parent,omitempty"`
	Filter      string     `json:"filter,omitempty"`
	HomeDir     string     `json:"home_dir,omitempty"`
	IsGit       bool       `json:"is_git"`
	HasCompose  bool       `json:"has_compose"`
	Entries     []DirEntry `json:"entries"`
}

type InspectResult struct {
	Path            string   `json:"path"`
	DisplayPath     string   `json:"display_path"`
	SuggestedID     string   `json:"suggested_id"`
	SuggestedName   string   `json:"suggested_name"`
	SuggestedType   string   `json:"suggested_type"`
	IsGit           bool     `json:"is_git"`
	Branch          string   `json:"branch"`
	Remote          string   `json:"remote"`
	RemoteURL       string   `json:"remote_url,omitempty"`
	HasCompose      bool     `json:"has_compose"`
	ComposeFile     string   `json:"compose_file,omitempty"`
	ComposeServices []string `json:"compose_services,omitempty"`
}

// ExpandPath expands leading "~" to the current user's home directory.
func ExpandPath(raw string) (string, string) {
	home, _ := os.UserHomeDir()
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "~" || trimmed == "~/" || trimmed == `~\` {
		if home != "" {
			return filepath.Clean(home), home
		}
		return string(filepath.Separator), home
	}
	if home != "" && (strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`)) {
		rest := trimmed[2:]
		return filepath.Clean(filepath.Join(home, rest)), home
	}
	return filepath.Clean(trimmed), home
}

func FormatDisplayPath(absPath, home string) string {
	clean := filepath.Clean(absPath)
	if home != "" {
		cleanHome := filepath.Clean(home)
		if clean == cleanHome {
			return "~/"
		}
		prefix := cleanHome + string(filepath.Separator)
		if strings.HasPrefix(clean, prefix) {
			rel := filepath.ToSlash(strings.TrimPrefix(clean, prefix))
			if !strings.HasSuffix(rel, "/") {
				rel += "/"
			}
			return "~/" + rel
		}
	}
	slashed := filepath.ToSlash(clean)
	if !strings.HasSuffix(slashed, "/") {
		slashed += "/"
	}
	return slashed
}

// List returns subdirectories for rawPath. If rawPath ends in a partial directory name
// that does not exist yet, it lists the parent directory and returns the prefix as Filter.
func List(rawPath string, showHidden bool) (ListResult, error) {
	expanded, home := ExpandPath(rawPath)
	dirToRead := expanded
	filter := ""

	info, err := os.Stat(expanded)
	if err != nil || !info.IsDir() {
		parent := filepath.Dir(expanded)
		if pInfo, pErr := os.Stat(parent); pErr == nil && pInfo.IsDir() && parent != expanded {
			dirToRead = parent
			filter = filepath.Base(expanded)
		} else if err != nil {
			return ListResult{}, fmt.Errorf("cannot open %q: %w", rawPath, err)
		} else {
			return ListResult{}, fmt.Errorf("%q is not a directory", rawPath)
		}
	}

	rawEntries, err := os.ReadDir(dirToRead)
	if err != nil {
		return ListResult{}, fmt.Errorf("read directory %q: %w", dirToRead, err)
	}

	wantHidden := showHidden || strings.HasPrefix(filter, ".")
	filterLower := strings.ToLower(filter)
	entries := make([]DirEntry, 0, len(rawEntries))

	for _, de := range rawEntries {
		name := de.Name()
		hidden := strings.HasPrefix(name, ".")
		if hidden && !wantHidden {
			continue
		}
		full := filepath.Join(dirToRead, name)
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if st, statErr := os.Stat(full); statErr == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		if filterLower != "" && !strings.Contains(strings.ToLower(name), filterLower) {
			continue
		}
		isGit := pathExists(filepath.Join(full, ".git"))
		_, hasCompose := findComposeFile(full)
		entries = append(entries, DirEntry{
			Name:       name,
			Path:       full,
			IsGit:      isGit,
			HasCompose: hasCompose,
			Hidden:     hidden,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	parent := filepath.Dir(dirToRead)
	if parent == dirToRead {
		parent = ""
	}
	_, curCompose := findComposeFile(dirToRead)

	return ListResult{
		Path:        dirToRead,
		DisplayPath: FormatDisplayPath(dirToRead, home),
		Parent:      parent,
		Filter:      filter,
		HomeDir:     home,
		IsGit:       pathExists(filepath.Join(dirToRead, ".git")),
		HasCompose:  curCompose,
		Entries:     entries,
	}, nil
}

// Inspect analyzes a directory so the UI can pre-fill project settings automatically.
func Inspect(ctx context.Context, rawPath string) (InspectResult, error) {
	expanded, home := ExpandPath(rawPath)
	st, err := os.Stat(expanded)
	if err != nil {
		return InspectResult{}, fmt.Errorf("cannot access %q: %w", rawPath, err)
	}
	if !st.IsDir() {
		return InspectResult{}, fmt.Errorf("%q is not a directory", rawPath)
	}

	base := filepath.Base(expanded)
	composeFile, hasCompose := findComposeFile(expanded)
	isGit := pathExists(filepath.Join(expanded, ".git"))

	res := InspectResult{
		Path:          expanded,
		DisplayPath:   FormatDisplayPath(expanded, home),
		SuggestedID:   slugify(base),
		SuggestedName: base,
		SuggestedType: config.AppTypeStatic,
		IsGit:         isGit,
		Branch:        "main",
		Remote:        "origin",
		HasCompose:    hasCompose,
		ComposeFile:   composeFile,
	}
	if hasCompose {
		res.SuggestedType = config.AppTypeCompose
		svcs := detectComposeServices(ctx, expanded, composeFile)
		sort.SliceStable(svcs, func(i, j int) bool {
			iMatch := strings.EqualFold(svcs[i], res.SuggestedID)
			jMatch := strings.EqualFold(svcs[j], res.SuggestedID)
			if iMatch != jMatch {
				return iMatch
			}
			return svcs[i] < svcs[j]
		})
		res.ComposeServices = svcs
	}

	if isGit {
		if b, err := runShortCmd(ctx, expanded, gitops.Env(), 4*time.Second, "git", "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
			b = strings.TrimSpace(b)
			if b != "" && b != "HEAD" {
				res.Branch = b
			}
		}
		if remotesOut, err := runShortCmd(ctx, expanded, gitops.Env(), 4*time.Second, "git", "remote"); err == nil {
			remotes := strings.Fields(remotesOut)
			if len(remotes) > 0 {
				res.Remote = remotes[0]
				for _, r := range remotes {
					if r == "origin" {
						res.Remote = "origin"
						break
					}
				}
			}
		}
		if remoteURL, err := runShortCmd(ctx, expanded, gitops.Env(), 4*time.Second, "git", "remote", "get-url", res.Remote); err == nil {
			res.RemoteURL = sanitizeRemoteURL(strings.TrimSpace(remoteURL))
		}
	}

	return res, nil
}

func detectComposeServices(ctx context.Context, dir, composeFile string) []string {
	// Prefer Docker Compose CLI if available and .env is already valid.
	if out, err := runShortCmd(ctx, dir, nil, 4*time.Second, "docker", "compose", "config", "--services"); err == nil {
		var svcs []string
		for _, line := range strings.Split(out, "\n") {
			if s := strings.TrimSpace(line); s != "" {
				svcs = append(svcs, s)
			}
		}
		if len(svcs) > 0 {
			return svcs
		}
	}
	// Lightweight fallback parser for top-level keys under "services:".
	return parseComposeServicesYAML(filepath.Join(dir, composeFile))
}

func parseComposeServicesYAML(filePath string) []string {
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer f.Close()

	var services []string
	inServices := false
	serviceIndent := -1

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		raw := sc.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		if indent == 0 {
			if strings.HasPrefix(trimmed, "services:") {
				inServices = true
				serviceIndent = -1
			} else {
				inServices = false
			}
			continue
		}
		if !inServices {
			continue
		}
		if serviceIndent == -1 {
			serviceIndent = indent
		}
		if indent == serviceIndent {
			if idx := strings.Index(trimmed, ":"); idx > 0 {
				name := strings.TrimSpace(trimmed[:idx])
				name = strings.Trim(name, `"'`)
				if name != "" {
					services = append(services, name)
				}
			}
		}
	}
	return services
}

func findComposeFile(dir string) (string, bool) {
	for _, f := range composeFiles {
		if pathExists(filepath.Join(dir, f)) {
			return f, true
		}
	}
	return "", false
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func slugify(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "app"
	}
	if len(s) > 60 {
		s = strings.TrimRight(s[:60], "-")
	}
	return s
}

func sanitizeRemoteURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		u.User = nil
		return u.String()
	}
	return raw
}

func runShortCmd(ctx context.Context, dir string, env []string, timeout time.Duration, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}
