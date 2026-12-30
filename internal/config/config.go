package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	AppTypeStatic  = "static"
	AppTypeCompose = "compose"

	DefaultBuilderKeepStorage = "2GB"

	defaultDeployTimeout    = 20 * time.Minute
	maxDeployTimeoutMinutes = math.MaxInt64 / int64(time.Minute)
)

var validIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

type Config struct {
	Listen string `json:"listen"`
	// AllowedHosts are extra names that browsers can use to open Berth.
	AllowedHosts          []string      `json:"allowed_hosts,omitempty"`
	DataDir               string        `json:"data_dir"`
	PollIntervalSeconds   int           `json:"poll_interval_seconds"`
	HealthIntervalSeconds int           `json:"health_interval_seconds"`
	Cleanup               CleanupConfig `json:"cleanup"`
	Apps                  []AppConfig   `json:"apps"`
}

type CleanupConfig struct {
	AfterDeploy        bool   `json:"after_deploy"`
	ScheduleHours      int    `json:"schedule_hours"`
	BuilderKeepStorage string `json:"builder_keep_storage"`
}

type AppConfig struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	Type                 string   `json:"type"`
	Path                 string   `json:"path"`
	Branch               string   `json:"branch"`
	Remote               string   `json:"remote,omitempty"`
	ComposeService       string   `json:"compose_service,omitempty"`
	PullBaseImages       bool     `json:"pull_base_images,omitempty"`
	BuildCmd             string   `json:"build_cmd,omitempty"`
	HealthURLs           []string `json:"health_urls,omitempty"`
	DeployTimeoutMinutes int      `json:"deploy_timeout_minutes,omitempty"`
}

func (a AppConfig) DeployTimeout() time.Duration {
	if a.DeployTimeoutMinutes == 0 {
		return defaultDeployTimeout
	}
	return time.Duration(a.DeployTimeoutMinutes) * time.Minute
}

func (c Config) PollInterval() time.Duration {
	return time.Duration(c.PollIntervalSeconds) * time.Second
}

func (c Config) HealthInterval() time.Duration {
	return time.Duration(c.HealthIntervalSeconds) * time.Second
}

func (c Config) CleanupInterval() time.Duration {
	if c.Cleanup.ScheduleHours <= 0 {
		return 0
	}
	return time.Duration(c.Cleanup.ScheduleHours) * time.Hour
}

func (c Config) AppByID(id string) (AppConfig, bool) {
	for _, app := range c.Apps {
		if app.ID == id {
			return app, true
		}
	}
	return AppConfig{}, false
}

// LoadOrInit loads config from path, creating a default empty config if the file does not exist.
func LoadOrInit(path string) (Config, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg := Default()
			if err := Save(path, cfg); err != nil {
				return Config{}, false, fmt.Errorf("create default config %q: %w", path, err)
			}
			return cfg, true, nil
		}
		return Config{}, false, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, false, fmt.Errorf("parse config %q: %w", path, err)
	}
	if err := cfg.ApplyDefaultsAndValidate(); err != nil {
		return Config{}, false, err
	}
	return cfg, false, nil
}

func Default() Config {
	cfg := Config{
		Listen:                "127.0.0.1:9090",
		DataDir:               "./data",
		PollIntervalSeconds:   180,
		HealthIntervalSeconds: 60,
		Cleanup: CleanupConfig{
			AfterDeploy:        true,
			ScheduleHours:      24,
			BuilderKeepStorage: DefaultBuilderKeepStorage,
		},
		Apps: []AppConfig{},
	}
	return cfg
}

// Save atomically writes cfg as formatted JSON to path.
func Save(path string, cfg Config) error {
	if err := cfg.ApplyDefaultsAndValidate(); err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create config directory %q: %w", dir, err)
		}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	if err := cfg.ApplyDefaultsAndValidate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) ApplyDefaultsAndValidate() error {
	if strings.TrimSpace(c.Listen) == "" {
		c.Listen = "127.0.0.1:9090"
	}
	for _, name := range c.AllowedHosts {
		if strings.TrimSpace(name) == "" || strings.Contains(name, "/") {
			return fmt.Errorf("allowed_hosts: %q must be a name such as berth.home, without https://", name)
		}
	}
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = "./data"
	}
	if c.PollIntervalSeconds == 0 {
		c.PollIntervalSeconds = 180
	}
	if c.PollIntervalSeconds < 15 {
		return errors.New("poll_interval_seconds must be at least 15")
	}
	if c.HealthIntervalSeconds == 0 {
		c.HealthIntervalSeconds = 60
	}
	if c.HealthIntervalSeconds < 10 {
		return errors.New("health_interval_seconds must be at least 10")
	}
	if c.Cleanup.ScheduleHours < 0 {
		return errors.New("cleanup.schedule_hours cannot be negative")
	}
	if strings.TrimSpace(c.Cleanup.BuilderKeepStorage) == "" {
		c.Cleanup.BuilderKeepStorage = DefaultBuilderKeepStorage
	}
	if c.Apps == nil {
		c.Apps = []AppConfig{}
	}

	seen := make(map[string]struct{}, len(c.Apps))
	for i := range c.Apps {
		if err := ValidateApp(&c.Apps[i]); err != nil {
			return fmt.Errorf("apps[%d]: %w", i, err)
		}
		if _, dup := seen[c.Apps[i].ID]; dup {
			return fmt.Errorf("duplicate app id %q", c.Apps[i].ID)
		}
		seen[c.Apps[i].ID] = struct{}{}
	}
	return nil
}

// ValidateApp normalizes defaults and validates a single AppConfig.
func ValidateApp(app *AppConfig) error {
	app.ID = strings.TrimSpace(app.ID)
	if !validIDRe.MatchString(app.ID) {
		return fmt.Errorf("id %q must match %s", app.ID, validIDRe.String())
	}
	if strings.TrimSpace(app.Name) == "" {
		app.Name = app.ID
	}
	app.Type = strings.ToLower(strings.TrimSpace(app.Type))
	if app.Type != AppTypeStatic && app.Type != AppTypeCompose {
		return fmt.Errorf("app %q: type must be %q or %q, got %q", app.ID, AppTypeStatic, AppTypeCompose, app.Type)
	}
	app.Path = strings.TrimSpace(app.Path)
	if app.Path == "" {
		return fmt.Errorf("app %q: path is required", app.ID)
	}
	app.Path = filepath.Clean(app.Path)

	if strings.TrimSpace(app.Branch) == "" {
		app.Branch = "main"
	}
	if strings.TrimSpace(app.Remote) == "" {
		app.Remote = "origin"
	}
	if app.DeployTimeoutMinutes < 0 || int64(app.DeployTimeoutMinutes) > maxDeployTimeoutMinutes {
		return fmt.Errorf("app %q: deploy_timeout_minutes must be between 0 and %d", app.ID, maxDeployTimeoutMinutes)
	}
	cleanedURLs := make([]string, 0, len(app.HealthURLs))
	for _, u := range app.HealthURLs {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("app %q: invalid health_url %q", app.ID, u)
		}
		cleanedURLs = append(cleanedURLs, u)
	}
	app.HealthURLs = cleanedURLs
	return nil
}
