package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"path"
	"strings"

	"noteclaw/internal/vault"
)

func (s *Server) handleGetMedia(w http.ResponseWriter, r *http.Request) {
	mediaPath := r.PathValue("media_path")
	abs, ok := s.vault.MediaFile(mediaPath)
	if !ok {
		if _, exists := s.vault.Resolve(mediaPath); !exists {
			writeError(w, http.StatusForbidden, "Access denied")
			return
		}
		writeError(w, http.StatusNotFound, "File not found")
		return
	}
	http.ServeFile(w, r, abs)
}

func (s *Server) handlePutMedia(w http.ResponseWriter, r *http.Request) {
	mediaPath := r.PathValue("media_path")
	// CSV/TSV are editable in the viewer; drawings are the other in-place type.
	if vault.MediaType(mediaPath) == "data" {
		s.handlePutDataFile(w, r, mediaPath)
		return
	}
	nameLower := strings.ToLower(path.Base(mediaPath))
	if !strings.HasPrefix(nameLower, "drawing-") || !strings.HasSuffix(nameLower, ".png") {
		writeError(w, http.StatusBadRequest, "Only drawing PNG files (drawing-*.png) can be updated in place")
		return
	}
	if !vault.IsMediaExt(path.Ext(nameLower)) {
		writeError(w, http.StatusBadRequest, "Not an allowed media file")
		return
	}
	abs, ok := s.vault.MediaFile(mediaPath)
	if !ok {
		writeError(w, http.StatusNotFound, "File not found")
		return
	}

	maxBytes := int64(s.cfg.UploadMaxImageMB) * 1024 * 1024
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+1)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Failed to read request body")
		return
	}
	if int64(len(body)) > maxBytes {
		writeError(w, http.StatusBadRequest,
			"File too large. Maximum size: "+itoa(s.cfg.UploadMaxImageMB)+"MB")
		return
	}
	if len(body) < 8 || string(body[:8]) != "\x89PNG\r\n\x1a\n" {
		writeError(w, http.StatusBadRequest, "Body must be a valid PNG image")
		return
	}
	if err := writeFile(abs, body); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save file")
		return
	}
	s.vault.Invalidate()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "path": mediaPath})
}

// handlePutDataFile overwrites a CSV/TSV with the text sent by the viewer.
// Only existing data files are writable; the extension gate lives in MediaFile.
func (s *Server) handlePutDataFile(w http.ResponseWriter, r *http.Request, mediaPath string) {
	abs, ok := s.vault.MediaFile(mediaPath)
	if !ok {
		writeError(w, http.StatusNotFound, "File not found")
		return
	}

	maxBytes := int64(s.cfg.UploadMaxPDFMB) * 1024 * 1024
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+1)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Failed to read request body")
		return
	}
	if int64(len(body)) > maxBytes {
		writeError(w, http.StatusBadRequest,
			"File too large. Maximum size: "+itoa(s.cfg.UploadMaxPDFMB)+"MB")
		return
	}
	// A NUL byte means this is not text; refuse rather than corrupt the file.
	if bytes.IndexByte(body, 0) >= 0 {
		writeError(w, http.StatusBadRequest, "Body must be UTF-8 text")
		return
	}
	if err := writeFile(abs, body); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save file")
		return
	}
	s.vault.Invalidate()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "path": mediaPath})
}

func (s *Server) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	maxMB := s.cfg.UploadMaxVideoMB
	for _, n := range []int{s.cfg.UploadMaxAudioMB, s.cfg.UploadMaxPDFMB, s.cfg.UploadMaxImageMB} {
		if n > maxMB {
			maxMB = n
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(maxMB)*1024*1024+8*1024*1024)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "Upload too large or malformed")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "File is required")
		return
	}
	defer file.Close()

	filename := header.Filename
	ext := strings.ToLower(path.Ext(filename))
	contentType := header.Header.Get("Content-Type")
	allowedMIME := map[string]bool{
		"image/jpeg": true, "image/jpg": true, "image/png": true,
		"image/gif": true, "image/webp": true,
		"audio/mpeg": true, "audio/mp3": true, "audio/wav": true,
		"audio/ogg": true, "audio/m4a": true, "audio/x-m4a": true,
		"video/mp4": true, "video/webm": true, "video/quicktime": true,
		"video/x-msvideo": true, "application/pdf": true,
		// CSV/TSV: browsers disagree on the MIME (text/csv, application/csv,
		// and the legacy application/vnd.ms-excel), so the extension is the real gate.
		"text/csv": true, "application/csv": true,
		"text/tab-separated-values": true, "application/vnd.ms-excel": true,
		// SQLite databases; the extension remains the real gate.
		"application/vnd.sqlite3": true, "application/x-sqlite3": true,
	}
	if !allowedMIME[contentType] && !vault.IsMediaExt(ext) {
		writeError(w, http.StatusBadRequest,
			"Invalid file type. Allowed: images, audio, video, PDF, CSV, TSV, SQLite. Got: "+contentType)
		return
	}

	data, err := io.ReadAll(file)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Failed to read upload")
		return
	}

	mediaType := vault.MediaType(filename)
	limitMB := s.cfg.UploadMaxImageMB
	switch mediaType {
	case "audio":
		limitMB = s.cfg.UploadMaxAudioMB
	case "video":
		limitMB = s.cfg.UploadMaxVideoMB
	case "document", "data", "database":
		limitMB = s.cfg.UploadMaxPDFMB
	}
	if int64(len(data)) > int64(limitMB)*1024*1024 {
		label := mediaType
		if label == "" {
			label = "this type"
		}
		if label == "data" {
			label = "CSV/TSV"
		}
		if label == "database" {
			label = "SQLite"
		}
		writeError(w, http.StatusBadRequest,
			"File too large. Maximum size for "+label+": "+itoa(limitMB)+"MB")
		return
	}

	nextToNotes := strings.TrimSpace(r.FormValue("next_to_notes")) == "1"
	contentFolder := r.FormValue("content_folder")
	notePath := r.FormValue("note_path")

	if nextToNotes {
		isPNG := contentType == "image/png" || strings.HasSuffix(strings.ToLower(filename), ".png")
		if !isPNG {
			writeError(w, http.StatusBadRequest, "next_to_notes requires a PNG file")
			return
		}
		saved, err := s.vault.SaveUpload("", filename, data, &contentFolder)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to save drawing")
			return
		}
		outName := path.Base(saved)
		returnType := vault.MediaType(outName)
		if returnType == "" {
			returnType = "drawing"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":  true,
			"path":     saved,
			"filename": outName,
			"type":     returnType,
			"message":  "Drawing created",
		})
		return
	}

	saved, err := s.vault.SaveUpload(notePath, filename, data, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save file")
		return
	}
	message := "File uploaded successfully"
	if mediaType != "" {
		message = strings.ToUpper(mediaType[:1]) + mediaType[1:] + " uploaded successfully"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"path":     saved,
		"filename": path.Base(saved),
		"type":     mediaType,
		"message":  message,
	})
}

func (s *Server) handleMoveMedia(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OldPath string `json:"oldPath"`
		NewPath string `json:"newPath"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.OldPath == "" || body.NewPath == "" {
		writeError(w, http.StatusBadRequest, "Both oldPath and newPath required")
		return
	}
	if msg := s.vault.MoveMedia(body.OldPath, body.NewPath); msg != "" {
		status := http.StatusBadRequest
		switch {
		case strings.HasPrefix(msg, "Media file not found"):
			status = http.StatusNotFound
		case strings.HasPrefix(msg, "A file already exists"):
			status = http.StatusConflict
		}
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Media moved successfully",
		"newPath": body.NewPath,
	})
}
