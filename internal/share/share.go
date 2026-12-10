// Package share stores public share links in <vault>/.share-tokens.json, in the
// same format the original Python backend used.
package share

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	SlugMinLength = 3
	SlugMaxLength = 64
	tokensFile    = ".share-tokens.json"
)

// SlugError carries a stable reason code the frontend translates.
type SlugError struct{ Reason string }

func (e *SlugError) Error() string { return e.Reason }

// TokenInfo is one entry in the token file.
type TokenInfo struct {
	Path    string `json:"path"`
	Theme   string `json:"theme"`
	Created string `json:"created"`
}

// Store manages the token file for one vault directory.
type Store struct {
	dir string
	mu  sync.Mutex
}

func New(notesDir string) *Store { return &Store{dir: notesDir} }

func (s *Store) filePath() string { return filepath.Join(s.dir, tokensFile) }

// ValidateSlug checks a custom slug and returns it trimmed.
func ValidateSlug(slug string) (string, error) {
	candidate := strings.TrimSpace(slug)
	if len(candidate) < SlugMinLength {
		return "", &SlugError{Reason: "too_short"}
	}
	if len(candidate) > SlugMaxLength {
		return "", &SlugError{Reason: "too_long"}
	}
	for _, r := range candidate {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return "", &SlugError{Reason: "invalid_chars"}
		}
	}
	return candidate, nil
}

func (s *Store) load() map[string]TokenInfo {
	tokens := map[string]TokenInfo{}
	b, err := os.ReadFile(s.filePath())
	if err != nil {
		return tokens
	}
	if err := json.Unmarshal(b, &tokens); err != nil {
		return map[string]TokenInfo{}
	}
	return tokens
}

func (s *Store) save(tokens map[string]TokenInfo) bool {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return false
	}
	b, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return false
	}
	b = append(b, '\n')
	if err := os.WriteFile(s.filePath(), b, 0o644); err != nil {
		return false
	}
	return true
}

func findConflict(tokens map[string]TokenInfo, slug, notePath string) (string, bool) {
	target := strings.ToLower(slug)
	for token, info := range tokens {
		if strings.ToLower(token) != target {
			continue
		}
		if notePath != "" && info.Path == notePath {
			continue
		}
		return token, true
	}
	return "", false
}

func (s *Store) accessible(rel string) bool {
	if rel == "" {
		return false
	}
	full := filepath.Join(s.dir, filepath.FromSlash(rel))
	rootAbs, err := filepath.Abs(s.dir)
	if err != nil {
		return false
	}
	realRoot, err := filepath.EvalSymlinks(rootAbs)
	if err == nil {
		rootAbs = realRoot
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return false
	}
	if real != rootAbs && !strings.HasPrefix(real, rootAbs+string(os.PathSeparator)) {
		return false
	}
	fi, err := os.Stat(real)
	return err == nil && fi.Mode().IsRegular()
}

// pruneUnsafe drops entries whose note no longer exists. Call while locked.
func (s *Store) pruneUnsafe() {
	tokens := s.load()
	if len(tokens) == 0 {
		return
	}
	kept := make(map[string]TokenInfo, len(tokens))
	for token, info := range tokens {
		if s.accessible(info.Path) {
			kept[token] = info
		}
	}
	if len(kept) != len(tokens) {
		s.save(kept)
	}
}

func randomToken() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	b := make([]byte, 16)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			b[i] = alphabet[i%len(alphabet)]
			continue
		}
		b[i] = alphabet[n.Int64()]
	}
	return string(b)
}

// Create returns the token for a note, creating or renaming it as needed.
func (s *Store) Create(notePath, theme, slug string) (string, error) {
	var desired string
	if slug != "" {
		v, err := ValidateSlug(slug)
		if err != nil {
			return "", err
		}
		desired = v
	}
	if theme == "" {
		theme = "light"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := s.load()

	for token, info := range tokens {
		if info.Path != notePath {
			continue
		}
		if desired == "" || desired == token {
			s.pruneUnsafe()
			return token, nil
		}
		if _, taken := findConflict(tokens, desired, notePath); taken {
			return "", &SlugError{Reason: "taken"}
		}
		tokens[desired] = info
		delete(tokens, token)
		if s.save(tokens) {
			s.pruneUnsafe()
			return desired, nil
		}
		s.pruneUnsafe()
		return "", errors.New("failed to save share token")
	}

	token := desired
	if token == "" {
		token = randomToken()
		for {
			if _, exists := tokens[token]; !exists {
				break
			}
			token = randomToken()
		}
	} else if _, taken := findConflict(tokens, token, notePath); taken {
		return "", &SlugError{Reason: "taken"}
	}

	tokens[token] = TokenInfo{
		Path:    notePath,
		Theme:   theme,
		Created: time.Now().UTC().Format("2006-01-02T15:04:05.000000") + "+00:00",
	}
	if s.save(tokens) {
		s.pruneUnsafe()
		return token, nil
	}
	s.pruneUnsafe()
	return "", errors.New("failed to save share token")
}

// Info reports the share state for a note.
func (s *Store) Info(notePath string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := s.load()
	for token, info := range tokens {
		if info.Path == notePath {
			theme := info.Theme
			if theme == "" {
				theme = "light"
			}
			return map[string]any{
				"shared":  true,
				"token":   token,
				"theme":   theme,
				"created": info.Created,
			}
		}
	}
	return map[string]any{"shared": false}
}

// ByToken resolves a public token to its note and theme.
func (s *Store) ByToken(token string) (notePath, theme string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, found := s.load()[token]
	if !found {
		return "", "", false
	}
	theme = info.Theme
	if theme == "" {
		theme = "light"
	}
	return info.Path, theme, true
}

// AllPaths lists shared note paths.
func (s *Store) AllPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0)
	for _, info := range s.load() {
		if info.Path != "" {
			out = append(out, info.Path)
		}
	}
	return out
}

// Revoke removes the token for a note.
func (s *Store) Revoke(notePath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := s.load()
	for token, info := range tokens {
		if info.Path == notePath {
			delete(tokens, token)
			if !s.save(tokens) {
				s.pruneUnsafe()
				return false
			}
			s.pruneUnsafe()
			return true
		}
	}
	s.pruneUnsafe()
	return false
}

// UpdatePath retargets one note's token after a move.
func (s *Store) UpdatePath(oldPath, newPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := s.load()
	for token, info := range tokens {
		if info.Path == oldPath {
			info.Path = newPath
			tokens[token] = info
			return s.save(tokens)
		}
	}
	return false
}

func normalizeStoragePath(p string) string {
	return strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
}

func retarget(p, oldPrefix, newPrefix string) (string, bool) {
	if p == oldPrefix {
		return newPrefix, true
	}
	marker := oldPrefix + "/"
	if strings.HasPrefix(p, marker) {
		rest := p[len(marker):]
		if newPrefix == "" {
			return rest, true
		}
		return newPrefix + "/" + rest, true
	}
	return "", false
}

// UpdatePrefix retargets tokens under a folder after a move/rename.
func (s *Store) UpdatePrefix(oldPrefix, newPrefix string) int {
	oldPrefix = normalizeStoragePath(oldPrefix)
	newPrefix = normalizeStoragePath(newPrefix)
	if oldPrefix == "" || oldPrefix == newPrefix {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := s.load()
	changed := 0
	for token, info := range tokens {
		if info.Path == "" {
			continue
		}
		rewritten, ok := retarget(normalizeStoragePath(info.Path), oldPrefix, newPrefix)
		if !ok || rewritten == info.Path {
			continue
		}
		info.Path = rewritten
		tokens[token] = info
		changed++
	}
	if changed == 0 {
		return 0
	}
	if !s.save(tokens) {
		return 0
	}
	return changed
}

// DeleteUnderPrefix drops tokens for notes inside a deleted folder.
func (s *Store) DeleteUnderPrefix(prefix string) int {
	prefix = normalizeStoragePath(prefix)
	if prefix == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := s.load()
	kept := map[string]TokenInfo{}
	for token, info := range tokens {
		if info.Path == "" {
			kept[token] = info
			continue
		}
		if _, inside := retarget(normalizeStoragePath(info.Path), prefix, prefix); !inside {
			kept[token] = info
		}
	}
	removed := len(tokens) - len(kept)
	if removed > 0 && !s.save(kept) {
		return 0
	}
	return removed
}

// SlugAvailable reports whether a slug can be used, ignoring a note's own token.
func (s *Store) SlugAvailable(slug, notePath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, taken := findConflict(s.load(), slug, notePath)
	return !taken
}
