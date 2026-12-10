package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Vault owns the notes directory and its in-memory index.
type Vault struct {
	root string

	mu       sync.RWMutex
	idx      *Index
	lastScan time.Time

	scanTTL time.Duration
}

// New creates a Vault rooted at notesDir. The directory is created when missing.
func New(notesDir string) (*Vault, error) {
	abs, err := filepath.Abs(notesDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		real = abs
	}
	return &Vault{root: real, scanTTL: time.Second}, nil
}

// Root is the absolute, symlink-resolved notes directory.
func (v *Vault) Root() string { return v.root }

// Invalidate drops the cached index so the next read rescans the vault.
func (v *Vault) Invalidate() {
	v.mu.Lock()
	v.idx = nil
	v.mu.Unlock()
}

// Index returns the current index, rebuilding it when stale.
func (v *Vault) Index() *Index {
	v.mu.RLock()
	ix, last := v.idx, v.lastScan
	v.mu.RUnlock()
	if ix != nil && time.Since(last) < v.scanTTL {
		return ix
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.idx != nil && time.Since(v.lastScan) < v.scanTTL {
		return v.idx
	}
	ix = v.scan()
	v.idx = ix
	v.lastScan = time.Now()
	return ix
}

// ---------------------------------------------------------------------------
// Path safety
// ---------------------------------------------------------------------------

// CleanRel turns a user-supplied vault path into a slash-separated path with no
// leading slash and no "." segments.
func CleanRel(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "/")
	p = path.Clean(p)
	if p == "." {
		return ""
	}
	return p
}

// Resolve maps a vault-relative path to an absolute one and reports whether it
// stays inside the vault. Symlinks are resolved when the path exists; when it
// does not, the parent is checked so a new file cannot be created through one.
func (v *Vault) Resolve(rel string) (string, bool) {
	rel = CleanRel(rel)
	if rel == "" || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
		return "", false
	}
	abs := filepath.Join(v.root, filepath.FromSlash(rel))
	if !v.inside(abs) {
		return "", false
	}

	// The target may not exist yet (a new note or folder). Resolve the nearest
	// existing ancestor and rebuild the path from there, so a symlinked parent
	// cannot smuggle the write outside the vault.
	real, err := filepath.EvalSymlinks(abs)
	if err == nil {
		if !v.inside(real) {
			return "", false
		}
		return abs, true
	}

	var tail []string
	current := abs
	for {
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		tail = append([]string{filepath.Base(current)}, tail...)
		current = parent
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			rebuilt := filepath.Join(append([]string{resolved}, tail...)...)
			if !v.inside(rebuilt) {
				return "", false
			}
			return abs, true
		}
	}
}

func (v *Vault) inside(abs string) bool {
	return abs == v.root || strings.HasPrefix(abs, v.root+string(os.PathSeparator))
}

// ResolveDir resolves a folder path, rejecting symlinks and dot-components.
func (v *Vault) ResolveDir(rel string) (string, bool) {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		fi, err := os.Stat(v.root)
		if err != nil || !fi.IsDir() {
			return "", false
		}
		return v.root, true
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || strings.HasPrefix(part, ".") || part == ".." {
			return "", false
		}
	}
	abs, ok := v.Resolve(rel)
	if !ok {
		return "", false
	}
	fi, err := os.Lstat(abs)
	if err != nil || !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
		return "", false
	}
	return abs, true
}

// ---------------------------------------------------------------------------
// Reading
// ---------------------------------------------------------------------------

// ReadNote returns the stored content of a note without touching the index.
func (v *Vault) ReadNote(rel string) (string, bool) {
	abs, ok := v.Resolve(rel)
	if !ok {
		return "", false
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// HashContent is the optimistic-concurrency fingerprint. Line endings are
// normalised the way a text-mode read sees them.
func HashContent(content string) string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// Metadata returns the fields GET /api/notes/{path} reports under "metadata".
func (v *Vault) Metadata(rel string) map[string]any {
	abs, ok := v.Resolve(rel)
	if !ok {
		return map[string]any{}
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return map[string]any{}
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return map[string]any{}
	}
	lines := strings.Count(string(b), "\n")
	if len(b) > 0 && b[len(b)-1] != '\n' {
		lines++
	}
	return map[string]any{
		"created":  isoUTC(createdTime(fi)),
		"modified": isoUTC(fi.ModTime()),
		"size":     fi.Size(),
		"lines":    lines,
	}
}

// ---------------------------------------------------------------------------
// Scanning
// ---------------------------------------------------------------------------

func (v *Vault) scan() *Index {
	ix := newIndex()
	_ = filepath.WalkDir(v.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == v.root {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relOS, err := filepath.Rel(v.root, p)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if d.IsDir() {
			ix.folders[rel] = true
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		mt := mediaType(name)
		isMD := strings.EqualFold(filepath.Ext(name), ".md")
		if !isMD && mt == "" {
			return nil
		}
		typ := mt
		if isMD {
			typ = "note"
		}
		folder := path.Dir(rel)
		if folder == "." {
			folder = ""
		}
		n := &Note{
			Name:     strings.TrimSuffix(name, filepath.Ext(name)),
			Path:     rel,
			Folder:   folder,
			Modified: isoUTC(info.ModTime()),
			Size:     info.Size(),
			Type:     typ,
			Tags:     []string{},
			mtime:    info.ModTime(),
		}
		ix.notes[rel] = n
		if isMD {
			content, rerr := os.ReadFile(p)
			if rerr == nil {
				text := string(content)
				n.Tags = parseTags(text)
				raw := extractLinks(text)
				ix.rawLinks[rel] = raw
				ix.addSearchTerms(rel, text)
			}
		}
		return nil
	})
	ix.resolveLinks()
	return ix
}

// Notes returns every note/media record and every folder path.
func (v *Vault) Notes() ([]Note, []string) {
	ix := v.Index()
	notes := make([]Note, 0, len(ix.notes))
	for _, n := range ix.notes {
		c := *n
		if c.Tags == nil {
			c.Tags = []string{}
		}
		notes = append(notes, c)
	}
	sort.Slice(notes, func(i, j int) bool {
		return strings.ToLower(notes[i].Path) < strings.ToLower(notes[j].Path)
	})
	folders := make([]string, 0, len(ix.folders))
	for f := range ix.folders {
		folders = append(folders, f)
	}
	sort.Strings(folders)
	return notes, folders
}

// NoteRecord returns the index record for one path.
func (v *Vault) NoteRecord(rel string) (*Note, bool) {
	n, ok := v.Index().notes[rel]
	return n, ok
}

// NoteTimes returns mtime for sorting.
func (n *Note) MTime() time.Time { return n.mtime }

// ---------------------------------------------------------------------------
// Writing
// ---------------------------------------------------------------------------

// withMDExtension mirrors Path.with_suffix('.md').
func withMDExtension(p string) string {
	ext := path.Ext(p)
	if strings.EqualFold(ext, ".md") {
		return p
	}
	if ext == "" {
		return p + ".md"
	}
	return strings.TrimSuffix(p, ext) + ".md"
}

// SaveNote writes a note, creating parent folders as needed.
func (v *Vault) SaveNote(rel, content string) error {
	rel = withMDExtension(CleanRel(rel))
	abs, ok := v.Resolve(rel)
	if !ok {
		return errors.New("invalid path")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		return err
	}
	v.Invalidate()
	return nil
}

// DeleteNote removes a note.
func (v *Vault) DeleteNote(rel string) bool {
	abs, ok := v.Resolve(rel)
	if !ok {
		return false
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if err := os.Remove(abs); err != nil {
		return false
	}
	v.Invalidate()
	return true
}

// MoveNote renames a note. It returns (ok, user-facing error message).
func (v *Vault) MoveNote(oldRel, newRel string) (bool, string) {
	oldAbs, ok := v.Resolve(oldRel)
	if !ok {
		return false, "Invalid source path"
	}
	newAbs, ok := v.Resolve(newRel)
	if !ok {
		return false, "Invalid destination path"
	}
	if _, err := os.Stat(oldAbs); err != nil {
		return false, fmt.Sprintf("Source note does not exist: %s", oldRel)
	}
	if _, err := os.Stat(newAbs); err == nil {
		return false, fmt.Sprintf("A note already exists at: %s", newRel)
	}
	if conflict := v.NoteNameConflict(newRel); conflict != "" &&
		strings.ToLower(CleanRel(conflict)) != strings.ToLower(CleanRel(oldRel)) {
		return false, fmt.Sprintf("A note already exists at: %s", conflict)
	}
	if err := os.MkdirAll(filepath.Dir(newAbs), 0o755); err != nil {
		return false, fmt.Sprintf("Failed to move file: %v", err)
	}
	if err := os.Rename(oldAbs, newAbs); err != nil {
		return false, fmt.Sprintf("Failed to move file: %v", err)
	}
	v.Invalidate()
	return true, ""
}

// CreateFolder creates a folder inside the vault.
func (v *Vault) CreateFolder(rel string) bool {
	abs, ok := v.Resolve(rel)
	if !ok {
		return false
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return false
	}
	v.Invalidate()
	return true
}

// MoveFolder moves a folder. It returns (ok, user-facing error message).
func (v *Vault) MoveFolder(oldRel, newRel string) (bool, string) {
	oldRel = CleanRel(oldRel)
	newRel = CleanRel(newRel)
	if oldRel == "" {
		return false, "Invalid source path"
	}
	if newRel == "" {
		return false, "Invalid destination path"
	}
	oldAbs, ok := v.Resolve(oldRel)
	if !ok {
		return false, "Invalid source path"
	}
	newAbs, ok := v.Resolve(newRel)
	if !ok {
		return false, "Invalid destination path"
	}
	fi, err := os.Stat(oldAbs)
	if err != nil || !fi.IsDir() {
		return false, fmt.Sprintf("Source folder does not exist: %s", oldRel)
	}
	if _, err := os.Stat(newAbs); err == nil {
		return false, fmt.Sprintf("A folder already exists at: %s", newRel)
	}
	if conflict := v.FolderNameConflict(newRel); conflict != "" &&
		strings.ToLower(CleanRel(conflict)) != strings.ToLower(oldRel) {
		return false, fmt.Sprintf("A folder already exists at: %s", conflict)
	}
	if err := os.MkdirAll(filepath.Dir(newAbs), 0o755); err != nil {
		return false, fmt.Sprintf("Failed to move folder: %v", err)
	}
	if err := os.Rename(oldAbs, newAbs); err != nil {
		return false, fmt.Sprintf("Failed to move folder: %v", err)
	}
	v.Invalidate()
	return true, ""
}

// DeleteFolder removes a folder and everything under it.
func (v *Vault) DeleteFolder(rel string) bool {
	rel = CleanRel(rel)
	if rel == "" {
		return false
	}
	abs, ok := v.Resolve(rel)
	if !ok {
		return false
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.IsDir() {
		return false
	}
	if err := os.RemoveAll(abs); err != nil {
		return false
	}
	v.Invalidate()
	return true
}

// FolderIsEmpty reports whether a folder has no entries at all.
func (v *Vault) FolderIsEmpty(rel string) bool {
	abs, ok := v.Resolve(rel)
	if !ok {
		return false
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.IsDir() {
		return false
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return false
	}
	return len(entries) == 0
}

// ---------------------------------------------------------------------------
// Case-insensitive name conflicts (Windows/macOS parity)
// ---------------------------------------------------------------------------

// PathHasHash reports whether any path segment contains '#'.
func PathHasHash(p string) bool {
	for _, part := range strings.Split(CleanRel(p), "/") {
		if strings.Contains(part, "#") {
			return true
		}
	}
	return false
}

func matchingChild(dir, name string, wantDir bool) string {
	if !wantDir {
		// Same `is_dir` check as Python: a file is expected.
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	fallback := ""
	lower := strings.ToLower(name)
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 {
			continue
		}
		if wantDir != e.IsDir() {
			continue
		}
		if e.Name() == name {
			return e.Name()
		}
		if strings.ToLower(e.Name()) == lower {
			fallback = e.Name()
		}
	}
	return fallback
}

func (v *Vault) resolveExistingDir(relDir string) (string, bool) {
	current := v.root
	if relDir == "" {
		return current, true
	}
	for _, part := range strings.Split(relDir, "/") {
		if part == "" || part == "." {
			continue
		}
		match := matchingChild(current, part, true)
		if match == "" {
			return "", false
		}
		current = filepath.Join(current, match)
	}
	return current, true
}

// NoteNameConflict returns an existing path that differs from rel only by case.
func (v *Vault) NoteNameConflict(rel string) string {
	normalized := withMDExtension(CleanRel(rel))
	if _, ok := v.Resolve(normalized); !ok {
		return ""
	}
	parentRel := path.Dir(normalized)
	if parentRel == "." {
		parentRel = ""
	}
	parent, ok := v.resolveExistingDir(parentRel)
	if !ok {
		return ""
	}
	name := path.Base(normalized)
	match := matchingChild(parent, name, false)
	if match == "" || match == name {
		return ""
	}
	realParent, err := filepath.Rel(v.root, parent)
	if err != nil {
		realParent = parentRel
	}
	realParent = filepath.ToSlash(realParent)
	if realParent == "." {
		realParent = ""
	}
	if realParent != "" {
		return realParent + "/" + match
	}
	return match
}

// FolderNameConflict returns an existing folder that differs from rel only by case.
func (v *Vault) FolderNameConflict(rel string) string {
	normalized := CleanRel(rel)
	if normalized == "" {
		return ""
	}
	parentRel := path.Dir(normalized)
	if parentRel == "." {
		parentRel = ""
	}
	parent, ok := v.resolveExistingDir(parentRel)
	if !ok {
		return ""
	}
	name := path.Base(normalized)
	match := matchingChild(parent, name, true)
	if match == "" || match == name {
		return ""
	}
	realParent, err := filepath.Rel(v.root, parent)
	if err != nil {
		realParent = parentRel
	}
	realParent = filepath.ToSlash(realParent)
	if realParent == "." {
		realParent = ""
	}
	if realParent != "" {
		return realParent + "/" + match
	}
	return match
}

// NoteExistsExact reports whether the note is stored under exactly this name.
func (v *Vault) NoteExistsExact(rel string) bool {
	normalized := withMDExtension(CleanRel(rel))
	if _, ok := v.Resolve(normalized); !ok {
		return false
	}
	parentRel := path.Dir(normalized)
	if parentRel == "." {
		parentRel = ""
	}
	parent, ok := v.resolveExistingDir(parentRel)
	if !ok {
		return false
	}
	return matchingChild(parent, path.Base(normalized), false) == path.Base(normalized)
}

// FolderExistsExact reports whether every segment matches exactly.
func (v *Vault) FolderExistsExact(rel string) bool {
	normalized := CleanRel(rel)
	if normalized == "" {
		return false
	}
	current := v.root
	for _, part := range strings.Split(normalized, "/") {
		match := matchingChild(current, part, true)
		if match != part {
			return false
		}
		current = filepath.Join(current, match)
	}
	return true
}

// IsInFolder reports whether a vault path sits under folder.
func IsInFolder(p, folder string, recursive bool) bool {
	parent := path.Dir(p)
	if parent == "." {
		parent = ""
	}
	if parent == folder {
		return true
	}
	if !recursive {
		return false
	}
	if folder == "" {
		return true
	}
	return strings.HasPrefix(parent, folder+"/")
}

func isoUTC(t time.Time) string {
	// Python's datetime.isoformat() on an aware UTC value ends in +00:00.
	return t.UTC().Format("2006-01-02T15:04:05.000000") + "+00:00"
}
