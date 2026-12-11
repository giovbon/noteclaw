// Package httpapi implements the NoteDiscovery REST API and static page serving.
package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"html"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"noteclaw/internal/assets"
	"noteclaw/internal/config"
	"noteclaw/internal/share"
	"noteclaw/internal/vault"
)

// Server bundles the configuration and data stores behind the HTTP handlers.
type Server struct {
	cfg     *config.Config
	vault   *vault.Vault
	shares  *share.Store
	assets  *assets.Store
	handler http.Handler
	started time.Time
}

// New builds the HTTP server.
func New(cfg *config.Config, v *vault.Vault, sh *share.Store, a *assets.Store) *Server {
	// A bad default theme must not lock users out of the UI.
	if a.ThemeCSS(cfg.UI.DefaultTheme) == "" {
		cfg.UI.DefaultTheme = "light"
	}
	mime.AddExtensionType(".mjs", "text/javascript")
	mime.AddExtensionType(".js", "text/javascript")
	mime.AddExtensionType(".css", "text/css")
	mime.AddExtensionType(".woff", "font/woff")
	mime.AddExtensionType(".woff2", "font/woff2")
	mime.AddExtensionType(".csv", "text/csv; charset=utf-8")
	mime.AddExtensionType(".tsv", "text/tab-separated-values; charset=utf-8")
	mime.AddExtensionType(".db", "application/vnd.sqlite3")
	mime.AddExtensionType(".sqlite", "application/vnd.sqlite3")
	mime.AddExtensionType(".sqlite3", "application/vnd.sqlite3")

	s := &Server{cfg: cfg, vault: v, shares: sh, assets: a, started: time.Now()}
	s.handler = s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// Pages and PWA files.
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /manifest.json", s.handleManifest)
	mux.HandleFunc("GET /sw.js", s.handleServiceWorker)
	mux.HandleFunc("GET /health", s.handleHealth)

	staticFS := http.FileServer(http.FS(s.assets.FrontendFS()))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("v") || strings.HasPrefix(r.URL.Path, "/vendor/mermaid/chunks/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		staticFS.ServeHTTP(w, r)
	})))

	// Public share view.
	mux.HandleFunc("GET /share/{token}", s.handlePublicShare)

	// System / metadata.
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/themes", s.handleThemes)
	mux.HandleFunc("GET /api/themes/{theme_id}", s.handleTheme)
	mux.HandleFunc("GET /api/locales", s.handleLocales)
	mux.HandleFunc("GET /api/locales/{locale_code}", s.handleLocale)
	mux.HandleFunc("GET /api/plugins", s.handlePlugins)
	mux.HandleFunc("POST /api/plugins/{plugin_name}/toggle", s.handlePluginToggle)
	mux.HandleFunc("GET /api/plugins/{plugin_name}/calculate", s.handlePluginCalculate)
	mux.HandleFunc("GET /api/index/stats", s.handleIndexStats)
	mux.HandleFunc("GET /api/stats", s.handleStats)

	// Notes.
	mux.HandleFunc("GET /api/notes", s.handleListNotes)
	mux.HandleFunc("POST /api/notes/move", s.handleMoveNote)
	mux.HandleFunc("POST /api/notes/replace", s.handleReplaceInNote)
	mux.HandleFunc("GET /api/notes/{note_path...}", s.handleGetNote)
	mux.HandleFunc("POST /api/notes/{note_path...}", s.handleSaveNote)
	mux.HandleFunc("PATCH /api/notes/{note_path...}", s.handleAppendNote)
	mux.HandleFunc("DELETE /api/notes/{note_path...}", s.handleDeleteNote)

	// Folders.
	mux.HandleFunc("POST /api/folders", s.handleCreateFolder)
	mux.HandleFunc("POST /api/folders/move", s.handleMoveFolder)
	mux.HandleFunc("POST /api/folders/rename", s.handleRenameFolder)
	mux.HandleFunc("DELETE /api/folders/{folder_path...}", s.handleDeleteFolder)

	// Media.
	mux.HandleFunc("GET /api/media/{media_path...}", s.handleGetMedia)
	mux.HandleFunc("PUT /api/media/{media_path...}", s.handlePutMedia)
	mux.HandleFunc("POST /api/upload-media", s.handleUploadMedia)
	mux.HandleFunc("POST /api/media/move", s.handleMoveMedia)
	// SQLite viewer: schema listing, one page of rows per request, and cell
	// updates accepted for real tables that have a hidden rowid.
	mux.HandleFunc("GET /api/sqlite", s.handleSQLiteTables)
	mux.HandleFunc("GET /api/sqlite/rows", s.handleSQLiteRows)
	mux.HandleFunc("PUT /api/sqlite/cell", s.handleSQLiteUpdateCell)

	// Tags.
	mux.HandleFunc("GET /api/tags", s.handleTags)
	mux.HandleFunc("GET /api/tags-match", s.handleTagsMatch)
	mux.HandleFunc("GET /api/tags/{tag_name}", s.handleNotesByTag)

	// Templates.
	mux.HandleFunc("GET /api/templates", s.handleTemplates)
	mux.HandleFunc("GET /api/templates/{template_name}", s.handleTemplate)
	mux.HandleFunc("POST /api/templates/create-note", s.handleCreateFromTemplate)

	// Search and graph.
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/graph", s.handleGraph)

	// Export and archive.
	mux.HandleFunc("GET /api/export/{note_path...}", s.handleExport)
	mux.HandleFunc("GET /api/archive", s.handleArchive)

	// Sharing.
	mux.HandleFunc("POST /api/share/{note_path...}", s.handleCreateShare)
	mux.HandleFunc("GET /api/share/{note_path...}", s.handleShareStatus)
	mux.HandleFunc("DELETE /api/share/{note_path...}", s.handleRevokeShare)
	mux.HandleFunc("GET /api/share-slug", s.handleShareSlug)
	mux.HandleFunc("GET /api/shared-notes", s.handleSharedNotes)

	// SPA catch-all.
	mux.HandleFunc("GET /{full_path...}", s.handleSPA)

	return s.wrapMiddlewares(s.authMiddleware(mux))
}

// ---------------------------------------------------------------------------
// Authentication
// ---------------------------------------------------------------------------

func (s *Server) authEnabled() bool { return s.cfg.Authentication.Enabled }

func (s *Server) isPublic(r *http.Request) bool {
	p := r.URL.Path
	switch p {
	case "/login", "/logout", "/manifest.json", "/sw.js", "/health":
		return true
	}
	if strings.HasPrefix(p, "/static/") {
		return true
	}
	if strings.HasPrefix(p, "/api/themes") || strings.HasPrefix(p, "/api/locales") {
		return true
	}
	if strings.HasPrefix(p, "/share/") && !strings.HasPrefix(p, "/api/") {
		return true
	}
	return false
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authEnabled() || s.isPublic(r) || s.authenticated(r) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			writeError(w, http.StatusUnauthorized, "Not authenticated")
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
}

func (s *Server) authenticated(r *http.Request) bool {
	if s.verifyAPIKey(bearerToken(r)) || s.verifyAPIKey(r.Header.Get("X-API-Key")) {
		return true
	}
	return s.validSession(r)
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func (s *Server) verifyAPIKey(key string) bool {
	configured := strings.TrimSpace(s.cfg.Authentication.APIKey)
	if configured == "" || key == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(key), []byte(configured)) == 1
}

func (s *Server) sessionSecret() []byte {
	return []byte(s.cfg.Authentication.SecretKey)
}

func (s *Server) signSession(payload string) string {
	mac := hmac.New(sha256.New, s.sessionSecret())
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie("session")
	if err != nil {
		return false
	}
	parts := strings.SplitN(c.Value, ".", 2)
	if len(parts) != 2 {
		return false
	}
	payload, sig := parts[0], parts[1]
	if !hmac.Equal([]byte(sig), []byte(s.signSession(payload))) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return false
	}
	var data struct {
		Authenticated bool  `json:"authenticated"`
		Expires       int64 `json:"expires"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return false
	}
	return data.Authenticated && time.Now().Unix() < data.Expires
}

func (s *Server) setSession(w http.ResponseWriter) {
	expires := time.Now().Add(time.Duration(s.cfg.Authentication.SessionMaxAge) * time.Second)
	raw, _ := json.Marshal(map[string]any{"authenticated": true, "expires": expires.Unix()})
	payload := base64.RawURLEncoding.EncodeToString(raw)
	value := payload + "." + s.signSession(payload)
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    value,
		Path:     "/",
		MaxAge:   s.cfg.Authentication.SessionMaxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Expires:  expires,
	})
}

func (s *Server) clearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() || s.validSession(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	content, err := s.assets.FrontendFile("login.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	page := strings.ReplaceAll(string(content), "__APP_NAME__", html.EscapeString(s.cfg.App.Name))
	page = strings.ReplaceAll(page, "__DEFAULT_THEME__", s.cfg.UI.DefaultTheme)
	s.serveHTMLPage(w, r, page)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.authEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/login?error=incorrect_password", http.StatusSeeOther)
		return
	}
	password := r.FormValue("password")
	if s.verifyPassword(password) {
		s.setSession(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/login?error=incorrect_password", http.StatusSeeOther)
}

func (s *Server) verifyPassword(password string) bool {
	hash := s.cfg.Authentication.PasswordHash
	if hash == "" || password == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.clearSession(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// Pages
// ---------------------------------------------------------------------------

func (s *Server) serveHTMLPage(w http.ResponseWriter, r *http.Request, page string) {
	sum := sha256.Sum256([]byte(page))
	etag := `"` + hex.EncodeToString(sum[:])[:16] + `"`
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	for _, tag := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		tag = strings.TrimSpace(strings.TrimPrefix(tag, "W/"))
		if tag == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/static/") {
		writeError(w, http.StatusNotFound, "Not found")
		return
	}
	content, err := s.assets.FrontendFile("index.html")
	if err != nil {
		http.Error(w, "index.html missing", http.StatusInternalServerError)
		return
	}
	page := strings.ReplaceAll(string(content), "__APP_NAME__", html.EscapeString(s.cfg.App.Name))
	page = strings.ReplaceAll(page, "__APP_VERSION__", url.QueryEscape(s.assets.Version))
	page = strings.ReplaceAll(page, "__DEFAULT_THEME__", s.cfg.UI.DefaultTheme)
	s.serveHTMLPage(w, r, page)
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	content, err := s.assets.FrontendFile("manifest.json")
	if err != nil {
		writeError(w, http.StatusNotFound, "Manifest not found")
		return
	}
	encoded, _ := json.Marshal(s.cfg.App.Name)
	name := strings.Trim(string(encoded), `"`)
	body := strings.ReplaceAll(string(content), "__APP_NAME__", name)
	w.Header().Set("Content-Type", "application/manifest+json")
	_, _ = w.Write([]byte(body))
}

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	content, err := s.assets.FrontendFile("sw.js")
	if err != nil {
		writeError(w, http.StatusNotFound, "Service worker not found")
		return
	}
	body := strings.ReplaceAll(string(content), "__APP_VERSION__", url.QueryEscape(s.assets.Version))
	w.Header().Set("Content-Type", "application/javascript")
	_, _ = w.Write([]byte(body))
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, detail any) {
	writeJSON(w, status, map[string]any{"detail": detail})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}

func (s *Server) appVersion() string {
	if s.assets.Version != "" {
		return s.assets.Version
	}
	return s.cfg.App.Version
}

func itoa(n int) string { return strconv.Itoa(n) }

func writeFile(name string, data []byte) error {
	return os.WriteFile(name, data, 0o644)
}
