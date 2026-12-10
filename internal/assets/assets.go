// Package assets embeds the NoteDiscovery frontend, themes, locales and VERSION
// file, and serves them with an optional on-disk override for development.
package assets

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

//go:embed all:web
var embedded embed.FS

// Store gives access to the bundled web assets.
type Store struct {
	frontend   fs.FS
	diskRoot   string // set when ./frontend exists (development)
	themesDisk string // ./themes when present
	localDisk  string // ./locales when present
	Version    string
}

// New builds a Store. A ./frontend, ./themes or ./locales directory in the
// working directory takes precedence over the embedded copy, matching the
// original project's "mount your own file" behaviour.
func New() *Store {
	s := &Store{}

	front, err := fs.Sub(embedded, "web/frontend")
	if err == nil {
		s.frontend = front
	}
	if st, err := os.Stat(filepath.Join("frontend", "index.html")); err == nil && !st.IsDir() {
		s.diskRoot = "frontend"
		s.frontend = os.DirFS("frontend")
	}
	if st, err := os.Stat("themes"); err == nil && st.IsDir() {
		s.themesDisk = "themes"
	}
	if st, err := os.Stat("locales"); err == nil && st.IsDir() {
		s.localDisk = "locales"
	}

	if b, err := os.ReadFile("VERSION"); err == nil {
		s.Version = strings.TrimSpace(string(b))
	} else if b, err := fs.ReadFile(embedded, "web/VERSION"); err == nil {
		s.Version = strings.TrimSpace(string(b))
	} else {
		s.Version = "dev"
	}
	return s
}

// FrontendFS returns the filesystem that backs /static.
func (s *Store) FrontendFS() fs.FS { return s.frontend }

// FrontendFile reads one file from the frontend bundle.
func (s *Store) FrontendFile(name string) ([]byte, error) {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	return fs.ReadFile(s.frontend, name)
}

// Theme is the JSON shape the UI expects from GET /api/themes.
type Theme struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Builtin bool   `json:"builtin"`
}

var themeIcons = map[string]string{
	"light":            "🌞",
	"dark":             "🌙",
	"dracula":          "🧛",
	"nord":             "❄️",
	"monokai":          "🎞️",
	"vue-high-contrast": "💚",
	"cobalt2":          "🌊",
	"vs-blue":          "🔷",
	"gruvbox-dark":     "🟫",
	"matcha-light":     "🍵",
	"hacker":           "🖥️",
	"ubuntu":           "🟠",
}

var themeIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// Themes lists every .css theme available, sorted by id.
func (s *Store) Themes() []Theme {
	names := map[string]bool{}
	if s.themesDisk != "" {
		if entries, err := os.ReadDir(s.themesDisk); err == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".css") {
					names[strings.TrimSuffix(e.Name(), ".css")] = true
				}
			}
		}
	} else if entries, err := fs.ReadDir(embedded, "web/themes"); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".css") {
				names[strings.TrimSuffix(e.Name(), ".css")] = true
			}
		}
	}

	out := make([]Theme, 0, len(names))
	for id := range names {
		icon := themeIcons[id]
		if icon == "" {
			icon = "🎨"
		}
		out = append(out, Theme{
			ID:      id,
			Name:    icon + " " + titleWords(strings.NewReplacer("-", " ", "_", " ").Replace(id)),
			Type:    s.themeType(id),
			Builtin: false,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ThemeCSS returns the CSS for a theme id, or "" when it does not exist.
func (s *Store) ThemeCSS(id string) string {
	if !themeIDRe.MatchString(id) {
		return ""
	}
	name := id + ".css"
	if s.themesDisk != "" {
		if b, err := os.ReadFile(filepath.Join(s.themesDisk, name)); err == nil {
			return string(b)
		}
		return ""
	}
	if b, err := fs.ReadFile(embedded, "web/themes/"+name); err == nil {
		return string(b)
	}
	return ""
}

func (s *Store) themeType(id string) string {
	css := s.ThemeCSS(id)
	for i, line := range strings.Split(css, "\n") {
		if i > 10 {
			break
		}
		if idx := strings.Index(line, "@theme-type:"); idx >= 0 {
			rest := strings.TrimSpace(line[idx+len("@theme-type:"):])
			if strings.HasPrefix(rest, "light") {
				return "light"
			}
			if strings.HasPrefix(rest, "dark") {
				return "dark"
			}
		}
	}
	return "dark"
}

func titleWords(s string) string {
	parts := strings.Fields(s)
	for i, p := range parts {
		r := []rune(strings.ToLower(p))
		if len(r) > 0 {
			r[0] = []rune(strings.ToUpper(string(r[0])))[0]
		}
		parts[i] = string(r)
	}
	return strings.Join(parts, " ")
}

// Locale is the JSON shape the UI expects from GET /api/locales.
type Locale struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Flag string `json:"flag"`
}

var localeCodeRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

type localeMeta struct {
	Meta struct {
		Code string `json:"code"`
		Name string `json:"name"`
		Flag string `json:"flag"`
	} `json:"_meta"`
}

// Locales lists installed locale files.
func (s *Store) Locales() []Locale {
	var files []string
	if s.localDisk != "" {
		if entries, err := os.ReadDir(s.localDisk); err == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
					files = append(files, e.Name())
				}
			}
		}
	} else if entries, err := fs.ReadDir(embedded, "web/locales"); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				files = append(files, e.Name())
			}
		}
	}
	sort.Strings(files)

	out := make([]Locale, 0, len(files))
	for _, f := range files {
		b, err := s.localeFile(f)
		if err != nil {
			continue
		}
		var meta localeMeta
		if err := json.Unmarshal(b, &meta); err != nil {
			continue
		}
		code := meta.Meta.Code
		if code == "" {
			code = strings.TrimSuffix(f, ".json")
		}
		name := meta.Meta.Name
		if name == "" {
			name = strings.TrimSuffix(f, ".json")
		}
		flag := meta.Meta.Flag
		if flag == "" {
			flag = "🌐"
		}
		out = append(out, Locale{Code: code, Name: name, Flag: flag})
	}
	return out
}

// LocaleJSON returns the raw translations for a code.
func (s *Store) LocaleJSON(code string) ([]byte, bool) {
	if !localeCodeRe.MatchString(code) {
		return nil, false
	}
	b, err := s.localeFile(code + ".json")
	if err != nil {
		return nil, false
	}
	return b, true
}

func (s *Store) localeFile(name string) ([]byte, error) {
	if s.localDisk != "" {
		return os.ReadFile(filepath.Join(s.localDisk, name))
	}
	return fs.ReadFile(embedded, "web/locales/"+name)
}

// MarkdownPreviewCSS is the shared preview stylesheet, inlined into exports.
func (s *Store) MarkdownPreviewCSS() string {
	b, err := s.FrontendFile("markdown-preview.css")
	if err != nil {
		return ""
	}
	return string(b)
}

func (s *Store) String() string { return fmt.Sprintf("assets(%s)", s.Version) }
