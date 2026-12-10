// Package config loads config.yaml and applies the same environment-variable
// overrides as the original NoteDiscovery backend.
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

type Config struct {
	App struct {
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
	} `yaml:"app"`

	Server struct {
		Host              string   `yaml:"host"`
		Port              int      `yaml:"port"`
		Reload            bool     `yaml:"reload"`
		AllowedOrigins    []string `yaml:"allowed_origins"`
		Debug             bool     `yaml:"debug"`
		SharePublicOrigin string   `yaml:"share_public_origin"`
	} `yaml:"server"`

	Storage struct {
		NotesDir   string `yaml:"notes_dir"`
		PluginsDir string `yaml:"plugins_dir"`
	} `yaml:"storage"`

	Search struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"search"`

	UI struct {
		DefaultTheme    string `yaml:"default_theme"`
		AutosaveDelayMs int    `yaml:"autosave_delay_ms"`
	} `yaml:"ui"`

	Authentication struct {
		Enabled      bool   `yaml:"enabled"`
		SecretKey    string `yaml:"secret_key"`
		Password     string `yaml:"password"`
		PasswordHash string `yaml:"password_hash"`
		SessionMaxAge int   `yaml:"session_max_age"`
		APIKey       string `yaml:"api_key"`
	} `yaml:"authentication"`

	MCP struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"mcp"`

	// Derived / environment-only settings.
	AutosaveDelayMs   int
	SharePublicOrigin string
	DemoMode          bool
	AlreadyDonated    bool
	UploadMaxImageMB  int
	UploadMaxAudioMB  int
	UploadMaxVideoMB  int
	UploadMaxPDFMB    int
	UploadMaxNoteMB   int
	ArchiveMaxFolderMB int
	ConfigPath        string
}

// Load reads the configuration. A missing file is not an error: defaults are
// used, which keeps a bare binary runnable.
func Load(path, version string) (*Config, error) {
	cfg := defaults()
	cfg.App.Version = version

	if path == "" {
		path = os.Getenv("CONFIG_PATH")
	}
	if path == "" {
		if st, err := os.Stat("config.yaml"); err == nil && !st.IsDir() {
			path = "config.yaml"
		} else if exe, err := os.Executable(); err == nil {
			candidate := filepath.Join(filepath.Dir(exe), "config.yaml")
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				path = candidate
			}
		}
	}
	cfg.ConfigPath = path

	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			if err := yaml.Unmarshal(b, cfg); err != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
	}

	cfg.applyEnv()
	cfg.derive(version)
	if err := cfg.prepareAuth(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaults() *Config {
	cfg := &Config{}
	cfg.App.Name = "NoteDiscovery"
	cfg.Server.Host = "0.0.0.0"
	cfg.Server.Port = 8000
	cfg.Server.AllowedOrigins = []string{"*"}
	cfg.Storage.NotesDir = "./data"
	cfg.Storage.PluginsDir = "./plugins"
	cfg.Search.Enabled = true
	cfg.UI.DefaultTheme = "light"
	cfg.UI.AutosaveDelayMs = 1000
	cfg.Authentication.SessionMaxAge = 604800
	cfg.Authentication.SecretKey = "change_this_to_a_random_secret_key_in_production"
	return cfg
}

func (c *Config) applyEnv() {
	if v := strings.TrimSpace(os.Getenv("APP_NAME")); v != "" {
		c.App.Name = v
	}
	if v := strings.TrimSpace(os.Getenv("PORT")); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			c.Server.Port = p
		}
	}
	if v := os.Getenv("NOTES_DIR"); v != "" {
		c.Storage.NotesDir = v
	}
	if v := os.Getenv("PLUGINS_DIR"); v != "" {
		c.Storage.PluginsDir = v
	}
	if v := strings.TrimSpace(os.Getenv("DEFAULT_THEME")); v != "" {
		c.UI.DefaultTheme = v
	}
	if v := os.Getenv("AUTOSAVE_DELAY_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.UI.AutosaveDelayMs = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("SHARE_PUBLIC_ORIGIN")); v != "" {
		c.Server.SharePublicOrigin = v
	}
	if v, ok := os.LookupEnv("AUTHENTICATION_ENABLED"); ok {
		c.Authentication.Enabled = parseBool(v)
	}
	if v, ok := os.LookupEnv("AUTHENTICATION_PASSWORD"); ok {
		if strings.TrimSpace(v) != "" {
			c.Authentication.Password = v
			c.Authentication.PasswordHash = ""
		}
	}
	if v := os.Getenv("AUTHENTICATION_SECRET_KEY"); v != "" {
		c.Authentication.SecretKey = v
	}
	if v, ok := os.LookupEnv("AUTHENTICATION_API_KEY"); ok {
		c.Authentication.APIKey = strings.TrimSpace(v)
	}
	if v := os.Getenv("DEMO_MODE"); v != "" {
		c.DemoMode = parseBool(v)
	}
	if v := os.Getenv("ALREADY_DONATED"); v != "" {
		c.AlreadyDonated = parseBool(v)
	}
	if v, ok := os.LookupEnv("MCP_ENABLED"); ok {
		c.MCP.Enabled = parseBool(v)
	}
}

func (c *Config) derive(version string) {
	if c.App.Name == "" {
		c.App.Name = "NoteDiscovery"
	}
	c.App.Version = version
	if c.Server.Port == 0 {
		c.Server.Port = 8000
	}
	if len(c.Server.AllowedOrigins) == 0 {
		c.Server.AllowedOrigins = []string{"*"}
	}
	c.AutosaveDelayMs = clamp(c.UI.AutosaveDelayMs, 250, 60000)
	c.SharePublicOrigin = normalizeOrigin(c.Server.SharePublicOrigin)
	if c.Authentication.SessionMaxAge <= 0 {
		c.Authentication.SessionMaxAge = 604800
	}
	if c.Authentication.SecretKey == "" {
		c.Authentication.SecretKey = "insecure_default_key_change_this"
	}
	c.UploadMaxImageMB = envInt("UPLOAD_MAX_IMAGE_MB", 10)
	c.UploadMaxAudioMB = envInt("UPLOAD_MAX_AUDIO_MB", 50)
	c.UploadMaxVideoMB = envInt("UPLOAD_MAX_VIDEO_MB", 100)
	c.UploadMaxPDFMB = envInt("UPLOAD_MAX_PDF_MB", 20)
	c.UploadMaxNoteMB = envInt("UPLOAD_MAX_NOTE_MB", 10)
	c.ArchiveMaxFolderMB = envInt("ARCHIVE_MAX_FOLDER_MB", 500)
}

func (c *Config) prepareAuth() error {
	if c.Authentication.PasswordHash != "" {
		return nil
	}
	pw := strings.TrimSpace(c.Authentication.Password)
	if pw == "" {
		return nil
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	c.Authentication.PasswordHash = string(h)
	c.Authentication.Password = ""
	return nil
}

func normalizeOrigin(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func envInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
