package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Media extensions, split the way the UI groups them.
var mediaExtensions = map[string][]string{
	"image":    {".jpg", ".jpeg", ".png", ".gif", ".webp"},
	"audio":    {".mp3", ".wav", ".ogg", ".m4a"},
	"video":    {".mp4", ".webm", ".mov", ".avi"},
	"document": {".pdf"},
	"data":     {".csv", ".tsv"},
	"database": {".db", ".sqlite", ".sqlite3"},
}

// MediaType returns "image", "audio", "video", "document", "data", "drawing" or "".
func MediaType(filename string) string {
	name := strings.ToLower(path.Base(filename))
	if strings.HasPrefix(name, "drawing-") && strings.HasSuffix(name, ".png") {
		return "drawing"
	}
	ext := strings.ToLower(path.Ext(name))
	for typ, exts := range mediaExtensions {
		for _, e := range exts {
			if e == ext {
				return typ
			}
		}
	}
	return ""
}

func mediaType(filename string) string { return MediaType(filename) }

// IsMediaExt reports whether the extension is one of the video/audio/image/pdf/data/database set.
func IsMediaExt(ext string) bool {
	ext = strings.ToLower(ext)
	for _, exts := range mediaExtensions {
		for _, e := range exts {
			if e == ext {
				return true
			}
		}
	}
	return false
}

var unsafeFilenameRe = regexp.MustCompile(`[^\w.\-]+`)

// SanitizeFilename keeps an uploaded name safe for the filesystem.
func SanitizeFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = unsafeFilenameRe.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._")
	if name == "" {
		name = "file"
	}
	return name
}

// AttachmentDir is the _attachments directory that belongs to a note.
func (v *Vault) AttachmentDir(notePath string) string {
	folder := path.Dir(CleanRel(notePath))
	if folder == "." || folder == "" {
		return filepath.Join(v.root, "_attachments")
	}
	return filepath.Join(v.root, filepath.FromSlash(folder), "_attachments")
}

// SaveUpload stores a media file. When siblingFolder is non-nil the file is
// saved as drawing-<timestamp>.png directly in that folder instead.
func (v *Vault) SaveUpload(notePath, filename string, data []byte, siblingFolder *string) (string, error) {
	if siblingFolder != nil {
		cf := strings.TrimSpace(strings.ReplaceAll(*siblingFolder, "\\", "/"))
		segments := make([]string, 0)
		for _, p := range strings.Split(cf, "/") {
			if p == "" || p == "." {
				continue
			}
			if p == ".." {
				return "", errors.New("invalid folder")
			}
			segments = append(segments, p)
		}
		destRel := strings.Join(segments, "/")
		var abs string
		if destRel == "" {
			abs = v.root
		} else {
			var ok bool
			abs, ok = v.Resolve(destRel)
			if !ok {
				return "", errors.New("invalid folder")
			}
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", err
		}
		name := "drawing-" + time.Now().Format("20060102150405") + ".png"
		full := filepath.Join(abs, name)
		if err := os.WriteFile(full, data, 0o644); err != nil {
			return "", err
		}
		v.Invalidate()
		return joinRel(destRel, name), nil
	}

	safe := SanitizeFilename(filename)
	ext := path.Ext(safe)
	stem := strings.TrimSuffix(safe, ext)
	finalName := fmt.Sprintf("%s-%s%s", stem, time.Now().Format("20060102150405"), ext)

	dir := v.AttachmentDir(notePath)
	if !v.inside(dir) {
		return "", errors.New("invalid path")
	}
	relDir, err := filepath.Rel(v.root, dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, finalName), data, 0o644); err != nil {
		return "", err
	}
	v.Invalidate()
	return joinRel(filepath.ToSlash(relDir), finalName), nil
}

func joinRel(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return strings.TrimSuffix(dir, "/") + "/" + name
}

// WriteMediaRaw overwrites an existing drawing PNG.
func (v *Vault) WriteMediaRaw(rel string, data []byte) bool {
	abs, ok := v.Resolve(rel)
	if !ok {
		return false
	}
	if err := os.WriteFile(abs, data, 0o644); err != nil {
		return false
	}
	v.Invalidate()
	return true
}

// MediaFile returns the absolute path of an allowed media file.
func (v *Vault) MediaFile(rel string) (string, bool) {
	if !IsMediaExt(path.Ext(rel)) {
		return "", false
	}
	abs, ok := v.Resolve(rel)
	if !ok {
		return "", false
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	return abs, true
}

// MoveMedia renames or moves a media file. It returns a user-facing error
// message. When the basename changes, wikilinks and relative markdown links in
// notes are rewritten so embeds keep working.
func (v *Vault) MoveMedia(oldRel, newRel string) string {
	oldRel = CleanRel(oldRel)
	newRel = CleanRel(newRel)
	if !IsMediaExt(path.Ext(oldRel)) {
		return "Not a valid media file"
	}
	oldAbs, ok := v.Resolve(oldRel)
	if !ok {
		return "Invalid source path"
	}
	newAbs, ok := v.Resolve(newRel)
	if !ok {
		return "Invalid destination path"
	}
	if _, err := os.Stat(oldAbs); err != nil {
		return "Media file not found: " + oldRel
	}
	if _, err := os.Stat(newAbs); err == nil {
		return "A file already exists at: " + newRel
	}
	if err := os.MkdirAll(filepath.Dir(newAbs), 0o755); err != nil {
		return "Failed to move file"
	}
	if err := os.Rename(oldAbs, newAbs); err != nil {
		return "Failed to move file"
	}

	oldName := path.Base(oldRel)
	newName := path.Base(newRel)
	if oldName != newName {
		v.rewriteMediaLinks(oldRel, newRel, oldName, newName)
	}
	v.Invalidate()
	return ""
}

// rewriteMediaLinks updates references to a renamed media file. It is
// best-effort: a note that cannot be read or written is left untouched.
func (v *Vault) rewriteMediaLinks(oldRel, newRel, oldName, newName string) {
	oldTargets := []string{oldName, oldRel}
	newTargets := []string{newName, newRel}

	_ = filepath.WalkDir(v.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == v.root {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}

		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil
		}

		text := string(data)
		updated := text
		for i, oldTarget := range oldTargets {
			newTarget := newTargets[i]
			// Wikilinks, including aliases and the leading "!" used for embeds:
			// [[old]] / ![[old]] / [[old|alias]].
			updated = strings.ReplaceAll(updated, "[["+oldTarget+"]]", "[["+newTarget+"]]")
			updated = strings.ReplaceAll(updated, "[["+oldTarget+"|", "[["+newTarget+"|")
			// Relative markdown links: [label](old) and ![alt](old).
			updated = strings.ReplaceAll(updated, "]("+oldTarget+")", "]("+newTarget+")")
		}
		if updated == text {
			return nil
		}
		if writeErr := os.WriteFile(p, []byte(updated), info.Mode().Perm()); writeErr != nil {
			return nil
		}
		return nil
	})
}

// createdTime is the filesystem creation time where available, else mtime.
func createdTime(fi os.FileInfo) time.Time {
	return fi.ModTime()
}

// StripFrontmatter removes a leading YAML block.
func StripFrontmatter(content string) string {
	if !strings.HasPrefix(strings.TrimSpace(content), "---") {
		return content
	}
	lines := strings.Split(content, "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return content
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
		}
	}
	return content
}
