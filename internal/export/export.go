// Package export turns a note into the standalone HTML that /export and /share
// serve, matching the original Python export module.
package export

import (
	"embed"
	"encoding/base64"
	"fmt"
	"html"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

//go:embed templates/*.html
var templates embed.FS

type Options struct {
	Title          string
	Content        string
	ThemeCSS       string
	PreviewCSS     string
	IsDark         bool
	ShowPrintButton bool
	LocalAssets    bool
}

// HTML renders the export page.
func HTML(opt Options) string {
	name := "templates/"
	if opt.LocalAssets {
		name += "inline-"
	} else {
		name += "cdn-"
	}
	if opt.IsDark {
		name += "dark.html"
	} else {
		name += "light.html"
	}
	b, err := templates.ReadFile(name)
	if err != nil {
		return ""
	}
	page := string(b)

	escaped := strings.NewReplacer(
		`\`, `\\`,
		"`", "\\`",
		"$", `\$`,
		"</", `<\/`,
	).Replace(opt.Content)

	page = strings.ReplaceAll(page, "@@ND_TITLE@@", html.EscapeString(opt.Title))
	page = strings.ReplaceAll(page, "@@ND_CONTENT@@", escaped)
	page = strings.ReplaceAll(page, "@@ND_THEMECSS@@", opt.ThemeCSS)
	page = strings.ReplaceAll(page, "@@ND_PREVIEW_CSS@@", opt.PreviewCSS)
	return page
}

// StripThemeSelectors rewrites :root[data-theme="x"] to :root for a standalone page.
func StripThemeSelectors(css, theme string) string {
	css = strings.ReplaceAll(css, `:root[data-theme="`+theme+`"]`, ":root")
	css = strings.ReplaceAll(css, `:root[data-theme="light"]`, ":root")
	css = strings.ReplaceAll(css, `:root[data-theme="dark"]`, ":root")
	return css
}

// IsDarkTheme mirrors the original heuristic.
func IsDarkTheme(theme string) bool {
	lower := strings.ToLower(theme)
	if strings.Contains(lower, "dark") {
		return true
	}
	switch theme {
	case "dracula", "nord", "monokai", "cobalt2", "gruvbox-dark":
		return true
	}
	return false
}

// ContentDisposition builds a download header that survives non-Latin-1 names.
func ContentDisposition(filename string) string {
	encoded := url.QueryEscape(filename)
	// QueryEscape uses '+' for spaces; RFC 5987 wants %20.
	encoded = strings.ReplaceAll(encoded, "+", "%20")
	if encoded != filename {
		return "attachment; filename*=utf-8''" + encoded
	}
	return `attachment; filename="` + filename + `"`
}

// ---------------------------------------------------------------------------
// Media handling
// ---------------------------------------------------------------------------

var sizeRe = regexp.MustCompile(`^(\d+)(?:[xX](\d+))?$`)

func parseImageSizeSpec(text string, allowSolo bool) (string, int, int) {
	if text == "" {
		return "", 0, 0
	}
	trimmed := strings.TrimSpace(text)
	if allowSolo {
		if m := sizeRe.FindStringSubmatch(trimmed); m != nil {
			w, _ := strconv.Atoi(m[1])
			h := 0
			if m[2] != "" {
				h, _ = strconv.Atoi(m[2])
			}
			return "", w, h
		}
	}
	idx := strings.LastIndex(trimmed, "|")
	if idx == -1 {
		return trimmed, 0, 0
	}
	m := sizeRe.FindStringSubmatch(strings.TrimSpace(trimmed[idx+1:]))
	if m == nil {
		return trimmed, 0, 0
	}
	w, _ := strconv.Atoi(m[1])
	h := 0
	if m[2] != "" {
		h, _ = strconv.Atoi(m[2])
	}
	return strings.TrimSpace(trimmed[:idx]), w, h
}

func mimeFor(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".ogg":
		return "audio/ogg"
	case ".m4a":
		return "audio/mp4"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".avi":
		return "video/x-msvideo"
	case ".pdf":
		return "application/pdf"
	case ".csv":
		return "text/csv"
	case ".tsv":
		return "text/tab-separated-values"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return ""
}

func base64Data(abs string) (string, bool) {
	mimeType := mimeFor(abs)
	if mimeType == "" {
		return "", false
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", false
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(b), true
}

func isMediaType(name string) string {
	lower := strings.ToLower(path.Base(name))
	if strings.HasPrefix(lower, "drawing-") && strings.HasSuffix(lower, ".png") {
		return "drawing"
	}
	ext := strings.ToLower(path.Ext(lower))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return "image"
	case ".mp3", ".wav", ".ogg", ".m4a":
		return "audio"
	case ".mp4", ".webm", ".mov", ".avi":
		return "video"
	case ".pdf":
		return "document"
	case ".csv", ".tsv":
		return "data"
	case ".db", ".sqlite", ".sqlite3":
		return "database"
	}
	return ""
}

func inside(root, candidate string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(rootAbs); err == nil {
		rootAbs = real
	}
	real, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return false
	}
	return real == rootAbs || strings.HasPrefix(real, rootAbs+string(os.PathSeparator))
}

type exporter struct {
	notesDir   string
	noteFolder string
}

func (e *exporter) findMedia(mediaName string) string {
	var candidates []string
	candidates = append(candidates,
		filepath.Join(e.noteFolder, filepath.FromSlash(mediaName)),
		filepath.Join(e.noteFolder, "_attachments", filepath.FromSlash(mediaName)),
		filepath.Join(e.notesDir, "_attachments", filepath.FromSlash(mediaName)),
	)
	current := e.noteFolder
	rootAbs, _ := filepath.Abs(e.notesDir)
	for {
		parent := filepath.Dir(current)
		if current == rootAbs || parent == current {
			break
		}
		candidates = append(candidates, filepath.Join(current, "_attachments", filepath.FromSlash(mediaName)))
		current = parent
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode().IsRegular() && inside(e.notesDir, c) {
			return c
		}
	}
	// Fallback: any _attachments folder in the vault.
	_ = filepath.WalkDir(e.notesDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if filepath.Base(filepath.Dir(p)) == "_attachments" && filepath.Base(p) == path.Base(mediaName) {
			if inside(e.notesDir, p) {
				candidates = append(candidates, p)
			}
		}
		return nil
	})
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode().IsRegular() {
			return c
		}
	}
	return ""
}

func placeholder(mediaType, altText string) string {
	safe := strings.NewReplacer(`"`, "&quot;", "<", "&lt;", ">", "&gt;").Replace(altText)
	icons := map[string]string{"audio": "🎵", "video": "🎬", "document": "📄", "data": "📊", "database": "🗄️"}
	labels := map[string]string{"audio": "Audio file", "video": "Video file", "document": "PDF document", "data": "Data file (CSV/TSV)", "database": "SQLite database"}
	icon, ok := icons[mediaType]
	if !ok {
		icon = "📎"
	}
	label, ok := labels[mediaType]
	if !ok {
		label = "Media file"
	}
	return fmt.Sprintf(`<div style="margin:1.5rem 0;padding:1.5rem;background:linear-gradient(135deg,var(--bg-tertiary,#f8f9fa) 0%%,var(--bg-secondary,#e9ecef) 100%%);border:1px solid var(--border-primary,#dee2e6);border-radius:0.5rem;display:flex;align-items:center;gap:1rem;">
<span style="font-size:2rem;">%s</span>
<div>
<div style="font-weight:600;color:var(--text-primary,#212529);">%s</div>
<div style="font-size:0.875rem;color:var(--text-secondary,#6c757d);">%s — not available in exported view</div>
</div>
</div>`, icon, safe, label)
}

var (
	wikiMediaRe = regexp.MustCompile(`!\[\[([^\]|]+)(?:\|([^\]]+))?\]\]`)
	mdImageRe   = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]+)\)`)
)

// ProcessMedia embeds images as data URLs and replaces audio/video/PDF with placeholders.
func (e *exporter) ProcessMedia(markdown string) string {
	markdown = wikiMediaRe.ReplaceAllStringFunc(markdown, func(match string) string {
		m := wikiMediaRe.FindStringSubmatch(match)
		mediaName := strings.TrimSpace(m[1])
		rawAlt := ""
		if m[2] != "" {
			rawAlt = strings.TrimSpace(m[2])
		}
		cleanAlt, width, height := parseImageSizeSpec(rawAlt, true)
		altText := cleanAlt
		if altText == "" {
			base := path.Base(mediaName)
			altText = strings.TrimSuffix(base, path.Ext(base))
		}

		mediaType := isMediaType(mediaName)
		if mediaType == "audio" || mediaType == "video" || mediaType == "document" || mediaType == "data" || mediaType == "database" {
			return placeholder(mediaType, altText)
		}

		resolved := e.findMedia(mediaName)
		if resolved == "" {
			return `<span style="color:var(--text-tertiary,#999);opacity:0.7;" title="Image not found">🖼️ ` +
				html.EscapeString(altText) + `</span>`
		}
		url, ok := base64Data(resolved)
		if !ok {
			return `<span style="color:var(--text-tertiary,#999);opacity:0.7;" title="Image not found">🖼️ ` +
				html.EscapeString(altText) + `</span>`
		}
		if width > 0 || height > 0 {
			safeAlt := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(altText)
			attrs := ""
			var styles []string
			if width > 0 {
				attrs += fmt.Sprintf(` width="%d"`, width)
				styles = append(styles, fmt.Sprintf("width:%dpx", width))
			}
			if height > 0 {
				attrs += fmt.Sprintf(` height="%d"`, height)
				styles = append(styles, fmt.Sprintf("height:%dpx", height))
			}
			if len(styles) > 0 {
				attrs += ` style="` + strings.Join(styles, ";") + `"`
			}
			return `<img src="` + url + `" alt="` + safeAlt + `" title="` + safeAlt + `"` + attrs + `>`
		}
		return "![" + altText + "](" + url + ")"
	})

	markdown = mdImageRe.ReplaceAllStringFunc(markdown, func(match string) string {
		m := mdImageRe.FindStringSubmatch(match)
		altText, mediaPath := m[1], m[2]

		if strings.HasPrefix(mediaPath, "http://") || strings.HasPrefix(mediaPath, "https://") {
			if isMediaType(mediaPath) == "document" {
				display := altText
				if display == "" {
					base := path.Base(mediaPath)
					display = strings.TrimSuffix(base, path.Ext(base))
				}
				safeName := strings.NewReplacer(`"`, "&quot;", "<", "&lt;", ">", "&gt;").Replace(display)
				safeURL := strings.ReplaceAll(mediaPath, `"`, "&quot;")
				return `<a href="` + safeURL + `" target="_blank" rel="noopener noreferrer" style="display:flex;flex-direction:column;gap:0.25rem;padding:1rem 1.25rem;margin:1rem 0;background:linear-gradient(135deg,var(--bg-tertiary,#f8f9fa) 0%,var(--bg-secondary,#e9ecef) 100%);border:1px solid var(--border-primary,#dee2e6);border-radius:0.5rem;color:var(--text-primary,#212529);text-decoration:none;">
<span style="font-weight:600;">📄 ` + safeName + `</span>
<span style="font-size:0.75rem;color:var(--text-secondary,#6c757d);">Opens in new tab</span>
</a>`
			}
			return match
		}
		if strings.HasPrefix(mediaPath, "data:") || mediaPath == "" {
			return match
		}

		displayAlt := altText
		if displayAlt == "" {
			base := path.Base(mediaPath)
			displayAlt = strings.TrimSuffix(base, path.Ext(base))
		}
		mediaType := isMediaType(mediaPath)
		if mediaType == "audio" || mediaType == "video" || mediaType == "document" || mediaType == "database" {
			return placeholder(mediaType, displayAlt)
		}

		var resolved string
		switch {
		case strings.HasPrefix(mediaPath, "/api/media/"):
			resolved = filepath.Join(e.notesDir, filepath.FromSlash(strings.TrimPrefix(mediaPath, "/api/media/")))
		case strings.HasPrefix(mediaPath, "/api/images/"):
			resolved = filepath.Join(e.notesDir, filepath.FromSlash(strings.TrimPrefix(mediaPath, "/api/images/")))
		default:
			decoded, err := url.PathUnescape(mediaPath)
			if err != nil {
				decoded = mediaPath
			}
			resolved = filepath.Join(e.noteFolder, filepath.FromSlash(decoded))
		}
		if fi, err := os.Stat(resolved); err != nil || !fi.Mode().IsRegular() {
			if found := e.findMedia(path.Base(mediaPath)); found != "" {
				resolved = found
			} else {
				return match
			}
		}
		if !inside(e.notesDir, resolved) {
			return match
		}
		url, ok := base64Data(resolved)
		if !ok {
			return match
		}
		return "![" + displayAlt + "](" + url + ")"
	})

	return markdown
}

var (
	codeFenceRe = regexp.MustCompile("(?s)```.*?```")
	codeSpanRe  = regexp.MustCompile("`[^`]+`")
	wikiLinkRe  = regexp.MustCompile(`(!?)\[\[([^\]|]+)(?:\|([^\]]+))?\]\]`)
)

// ConvertWikilinks turns [[note|label]] into decorative anchors.
func ConvertWikilinks(markdown string) string {
	var stashed []string
	protected := codeFenceRe.ReplaceAllStringFunc(markdown, func(m string) string {
		stashed = append(stashed, m)
		return fmt.Sprintf("\x00CODEBLOCK%d\x00", len(stashed)-1)
	})
	protected = codeSpanRe.ReplaceAllStringFunc(protected, func(m string) string {
		stashed = append(stashed, m)
		return fmt.Sprintf("\x00CODEBLOCK%d\x00", len(stashed)-1)
	})

	protected = wikiLinkRe.ReplaceAllStringFunc(protected, func(match string) string {
		m := wikiLinkRe.FindStringSubmatch(match)
		if m[1] == "!" {
			return match
		}
		target := strings.TrimSpace(m[2])
		display := target
		if m[3] != "" {
			display = strings.TrimSpace(m[3])
		}
		safeTarget := html.EscapeString(target)
		safeDisplay := html.EscapeString(display)
		return `<a href="#" class="wikilink" title="` + safeTarget +
			`" style="color: var(--accent-primary, #0366d6); text-decoration: none; border-bottom: 1px dashed currentColor;">` +
			safeDisplay + `</a>`
	})

	for i, block := range stashed {
		protected = strings.ReplaceAll(protected, fmt.Sprintf("\x00CODEBLOCK%d\x00", i), block)
	}
	return protected
}

// Prepare runs the whole pipeline: strip frontmatter, embed media, convert links.
func Prepare(content, notePath, notesDir string) string {
	content = stripFrontmatter(content)
	e := &exporter{
		notesDir:   notesDir,
		noteFolder: filepath.Dir(filepath.Join(notesDir, filepath.FromSlash(notePath))),
	}
	content = e.ProcessMedia(content)
	return ConvertWikilinks(content)
}

func stripFrontmatter(content string) string {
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
