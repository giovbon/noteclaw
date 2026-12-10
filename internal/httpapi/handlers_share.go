package httpapi

import (
	"errors"
	"net/http"
	"path"
	"strings"

	"noteclaw/internal/export"
	"noteclaw/internal/share"
)

func (s *Server) shareBaseURL(r *http.Request) string {
	if s.cfg.SharePublicOrigin != "" {
		return s.cfg.SharePublicOrigin
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func withMD(notePath string) string {
	if !strings.HasSuffix(notePath, ".md") {
		return notePath + ".md"
	}
	return notePath
}

func (s *Server) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	notePath := withMD(r.PathValue("note_path"))
	if _, ok := s.vault.ReadNote(notePath); !ok {
		writeError(w, http.StatusNotFound, "Note not found")
		return
	}

	var body struct {
		Theme string `json:"theme"`
		Slug  string `json:"slug"`
	}
	_ = decodeJSON(r, &body)
	theme := body.Theme
	if theme == "" {
		theme = "light"
	}

	token, err := s.shares.Create(notePath, theme, body.Slug)
	if err != nil {
		var slugErr *share.SlugError
		if errors.As(err, &slugErr) {
			status := http.StatusBadRequest
			if slugErr.Reason == "taken" {
				status = http.StatusConflict
			}
			writeError(w, status, map[string]any{
				"reason":  slugErr.Reason,
				"message": "Share slug rejected: " + slugErr.Reason,
			})
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to create share token")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"token":   token,
		"url":     s.shareBaseURL(r) + "/share/" + token,
		"path":    notePath,
		"theme":   theme,
	})
}

func (s *Server) handleShareStatus(w http.ResponseWriter, r *http.Request) {
	notePath := withMD(r.PathValue("note_path"))
	info := s.shares.Info(notePath)
	if shared, _ := info["shared"].(bool); shared {
		token, _ := info["token"].(string)
		info["url"] = s.shareBaseURL(r) + "/share/" + token
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleRevokeShare(w http.ResponseWriter, r *http.Request) {
	notePath := withMD(r.PathValue("note_path"))
	ok := s.shares.Revoke(notePath)
	message := "Note was not shared"
	if ok {
		message = "Share revoked"
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": ok, "message": message})
}

func (s *Server) handleShareSlug(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("slug")
	owner := r.URL.Query().Get("note_path")
	if owner != "" {
		owner = withMD(owner)
	}
	candidate, err := share.ValidateSlug(slug)
	if err != nil {
		var slugErr *share.SlugError
		reason := "invalid_chars"
		if errors.As(err, &slugErr) {
			reason = slugErr.Reason
		}
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "reason": reason})
		return
	}
	if !s.shares.SlugAvailable(candidate, owner) {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "reason": "taken"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "reason": nil})
}

func (s *Server) handleSharedNotes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"paths": s.shares.AllPaths()})
}

// themeFor returns a usable theme id and its CSS with the data-theme selector stripped.
func (s *Server) themeFor(name string) (string, string) {
	css := s.assets.ThemeCSS(name)
	if css == "" {
		name = "light"
		css = s.assets.ThemeCSS("light")
	}
	return name, export.StripThemeSelectors(css, name)
}

func (s *Server) handlePublicShare(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	notePath, theme, ok := s.shares.ByToken(token)
	if !ok {
		writeError(w, http.StatusNotFound, "Shared note not found or link expired")
		return
	}
	content, ok := s.vault.ReadNote(notePath)
	if !ok {
		s.shares.Revoke(notePath)
		writeError(w, http.StatusNotFound, "Note no longer exists")
		return
	}
	theme, themeCSS := s.themeFor(theme)
	prepared := export.Prepare(content, notePath, s.vault.Root())
	page := export.HTML(export.Options{
		Title:       strings.TrimSuffix(path.Base(notePath), path.Ext(notePath)),
		Content:     prepared,
		ThemeCSS:    themeCSS,
		PreviewCSS:  s.assets.MarkdownPreviewCSS(),
		IsDark:      export.IsDarkTheme(theme),
		LocalAssets: true,
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	notePath := r.PathValue("note_path")
	content, ok := s.vault.ReadNote(notePath)
	if !ok {
		writeError(w, http.StatusNotFound, "Note not found")
		return
	}
	themeName := r.URL.Query().Get("theme")
	if themeName == "" {
		themeName = "light"
	}
	theme, themeCSS := s.themeFor(themeName)
	prepared := export.Prepare(content, notePath, s.vault.Root())
	title := strings.TrimSuffix(path.Base(notePath), path.Ext(notePath))

	download := queryBool(r, "download", true)
	page := export.HTML(export.Options{
		Title:           title,
		Content:         prepared,
		ThemeCSS:        themeCSS,
		PreviewCSS:      s.assets.MarkdownPreviewCSS(),
		IsDark:          export.IsDarkTheme(theme),
		ShowPrintButton: !download,
		LocalAssets:     !download,
	})

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if download {
		w.Header().Set("Content-Disposition", export.ContentDisposition(title+".html"))
	}
	_, _ = w.Write([]byte(page))
}
