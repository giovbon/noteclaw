package httpapi

import (
	"math"
	"net/http"
	"regexp"
	"strings"
)

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":               s.cfg.App.Name,
		"version":            s.appVersion(),
		"searchEnabled":      s.cfg.Search.Enabled,
		"demoMode":           s.cfg.DemoMode,
		"alreadyDonated":     s.cfg.AlreadyDonated,
		"autosaveDelayMs":    s.cfg.AutosaveDelayMs,
		"defaultTheme":       s.cfg.UI.DefaultTheme,
		"uploadMaxNoteMb":    s.cfg.UploadMaxNoteMB,
		"sharePublicOrigin":  s.cfg.SharePublicOrigin,
		"authentication":     map[string]any{"enabled": s.cfg.Authentication.Enabled},
	})
}

func (s *Server) handleThemes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"themes": s.assets.Themes()})
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("theme_id")
	css := s.assets.ThemeCSS(id)
	if css == "" {
		writeError(w, http.StatusNotFound, "Theme not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"css": css, "theme_id": id})
}

func (s *Server) handleLocales(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"locales": s.assets.Locales()})
}

var localeCodeRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func (s *Server) handleLocale(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("locale_code")
	if !localeCodeRe.MatchString(code) {
		writeError(w, http.StatusBadRequest, "Invalid locale code")
		return
	}
	body, ok := s.assets.LocaleJSON(code)
	if !ok {
		writeError(w, http.StatusNotFound, "Locale not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "healthy",
		"app":     s.cfg.App.Name,
		"version": s.appVersion(),
	})
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"plugins": []map[string]any{{
			"id":      "note_stats",
			"name":    "Note Statistics",
			"version": "1.0.0",
			"enabled": true,
		}},
	})
}

func (s *Server) handlePluginToggle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	_ = decodeJSON(r, &body)
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"plugin":  r.PathValue("plugin_name"),
		"enabled": body.Enabled,
	})
}

func (s *Server) handlePluginCalculate(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("plugin_name") != "note_stats" {
		writeError(w, http.StatusNotFound, "Plugin not found")
		return
	}
	content := r.URL.Query().Get("content")
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": true,
		"stats":   calculateStats(content),
	})
}

func (s *Server) handleIndexStats(w http.ResponseWriter, r *http.Request) {
	ix := s.vault.Index()
	writeJSON(w, http.StatusOK, map[string]any{
		"notes":      ix.NoteCount(),
		"folders":    ix.FolderCount(),
		"search_terms": ix.SearchTermCount(),
	})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	summary := s.vault.Summary()
	summary["templates_count"] = len(s.vault.Templates())
	summary["plugins_enabled"] = 1
	summary["version"] = s.appVersion()
	writeJSON(w, http.StatusOK, summary)
}

// ---------------------------------------------------------------------------
// Note statistics plugin (matches plugins/note_stats.py)
// ---------------------------------------------------------------------------

const wordsPerMinute = 200

var (
	taskItemPattern = regexp.MustCompile(`^\s*(?:(?:[-*+]|\d{1,9}[.)]) +|>\s*)*(?:[-*+]|\d{1,9}[.)]) +\[([ xX])\] `)
	fencePattern    = regexp.MustCompile("^\\s*(`{3,}|~{3,})")
	sentenceRe      = regexp.MustCompile(`[.!?]+(?:\s|$)`)
	listItemRe      = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d+\.)\s+(\[.\])?`)
	tableRe         = regexp.MustCompile(`(?m)^\s*\|(?:\s*:?-+:?\s*\|){1,}\s*$`)
	mdLinkRe        = regexp.MustCompile(`\[([^\]]+)\]\(([^\)]+)\)`)
	mdInternalRe    = regexp.MustCompile(`\[[^\]]+\]\([^\)]+\.md(?:#[^\)]*)?\)`)
	wikiLinkRe      = regexp.MustCompile(`\[\[([^\]|]+)(?:\|[^\]]+)?\]\]`)
	codeBlockRe     = regexp.MustCompile("(?s)```.*?```")
	inlineCodeRe    = regexp.MustCompile("`[^`]+`")
	h1Re            = regexp.MustCompile(`(?m)^# `)
	h2Re            = regexp.MustCompile(`(?m)^## `)
	h3Re            = regexp.MustCompile(`(?m)^### `)
	blockquoteRe    = regexp.MustCompile(`(?m)^> `)
	imageRe         = regexp.MustCompile(`!\[([^\]]*)\]\(([^\)]+)\)`)
	whitespaceRe    = regexp.MustCompile(`\s`)
	wordRe          = regexp.MustCompile(`\S+`)
)

func calculateStats(content string) map[string]any {
	words := len(wordRe.FindAllString(content, -1))
	chars := len(whitespaceRe.ReplaceAllString(content, ""))
	totalChars := len([]rune(content))
	readingTime := int(math.Max(1, math.Floor(float64(words)/wordsPerMinute+0.5)))
	lines := len(strings.Split(content, "\n"))
	paragraphs := 0
	for _, p := range strings.Split(content, "\n\n") {
		if strings.TrimSpace(p) != "" {
			paragraphs++
		}
	}
	sentences := len(sentenceRe.FindAllStringIndex(content, -1))

	listItems := 0
	for _, m := range listItemRe.FindAllStringSubmatch(content, -1) {
		if m[1] == "" {
			listItems++
		}
	}
	tables := len(tableRe.FindAllStringIndex(content, -1))
	markdownLinks := len(mdLinkRe.FindAllStringIndex(content, -1))
	markdownInternal := len(mdInternalRe.FindAllStringIndex(content, -1))
	wikilinks := len(wikiLinkRe.FindAllStringIndex(content, -1))
	links := markdownLinks + wikilinks
	internalLinks := markdownInternal + wikilinks

	codeBlocks := len(codeBlockRe.FindAllStringIndex(content, -1))
	stripped := codeBlockRe.ReplaceAllString(content, "")
	inlineCode := len(inlineCodeRe.FindAllStringIndex(stripped, -1))

	h1 := len(h1Re.FindAllStringIndex(content, -1))
	h2 := len(h2Re.FindAllStringIndex(content, -1))
	h3 := len(h3Re.FindAllStringIndex(content, -1))

	totalTasks, completedTasks := countTasks(content)
	images := len(imageRe.FindAllStringIndex(content, -1))
	blockquotes := len(blockquoteRe.FindAllStringIndex(content, -1))

	completion := 0
	if totalTasks > 0 {
		completion = int(math.Round(float64(completedTasks) / float64(totalTasks) * 100))
	}

	return map[string]any{
		"words":                words,
		"sentences":            sentences,
		"characters":           chars,
		"total_characters":     totalChars,
		"reading_time_minutes": readingTime,
		"lines":                lines,
		"paragraphs":           paragraphs,
		"list_items":           listItems,
		"tables":               tables,
		"links":                links,
		"internal_links":       internalLinks,
		"external_links":       links - internalLinks,
		"wikilinks":            wikilinks,
		"code_blocks":          codeBlocks,
		"inline_code":          inlineCode,
		"headings": map[string]int{
			"h1": h1, "h2": h2, "h3": h3, "total": h1 + h2 + h3,
		},
		"tasks": map[string]int{
			"total": totalTasks, "completed": completedTasks,
			"pending": totalTasks - completedTasks, "completion_rate": completion,
		},
		"images":      images,
		"blockquotes": blockquotes,
	}
}

func countTasks(content string) (int, int) {
	lines := strings.Split(content, "\n")
	start := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				start = i + 1
				break
			}
		}
	}
	total, completed := 0, 0
	openFence := ""
	for _, line := range lines[start:] {
		fence := fencePattern.FindStringSubmatch(line)
		if openFence != "" {
			if fence != nil && fence[1][0] == openFence[0] && len(fence[1]) >= len(openFence) {
				openFence = ""
			}
			continue
		}
		if fence != nil {
			openFence = fence[1]
			continue
		}
		task := taskItemPattern.FindStringSubmatch(line)
		if task != nil {
			total++
			if task[1] != " " {
				completed++
			}
		}
	}
	return total, completed
}
