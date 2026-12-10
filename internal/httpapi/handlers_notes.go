package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"noteclaw/internal/vault"
)

// ---------------------------------------------------------------------------
// Pagination helpers
// ---------------------------------------------------------------------------

func queryLimit(r *http.Request) (*int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return nil, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return nil, false
	}
	return &n, true
}

func queryOffset(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func queryBool(r *http.Request, name string, def bool) bool {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def
	}
	switch strings.ToLower(raw) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	}
	return def
}

func paginationInfo(total int, limit *int, offset int) map[string]any {
	if limit == nil {
		return nil
	}
	if offset > total {
		offset = total
	}
	end := offset + *limit
	return map[string]any{
		"limit":    *limit,
		"offset":   offset,
		"total":    total,
		"has_more": end < total,
	}
}

func pageBounds(total int, limit *int, offset int) (int, int) {
	if limit == nil {
		return 0, total
	}
	if offset > total {
		offset = total
	}
	end := offset + *limit
	if end > total {
		end = total
	}
	return offset, end
}

// ---------------------------------------------------------------------------
// Notes
// ---------------------------------------------------------------------------

func (s *Server) handleListNotes(w http.ResponseWriter, r *http.Request) {
	limit, ok := queryLimit(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid limit")
		return
	}
	offset := queryOffset(r)

	notes, folders := s.vault.Notes()
	folder := strings.Trim(r.URL.Query().Get("folder"), "/")
	if folder != "" {
		recursive := queryBool(r, "recursive", true)
		filtered := make([]vault.Note, 0, len(notes))
		for _, n := range notes {
			if vault.IsInFolder(n.Path, folder, recursive) {
				filtered = append(filtered, n)
			}
		}
		notes = filtered
		filteredFolders := make([]string, 0, len(folders))
		for _, f := range folders {
			if f == folder || vault.IsInFolder(f, folder, recursive) {
				filteredFolders = append(filteredFolders, f)
			}
		}
		folders = filteredFolders
	}

	sort.Slice(notes, func(i, j int) bool {
		return strings.ToLower(notes[i].Path) < strings.ToLower(notes[j].Path)
	})

	start, end := pageBounds(len(notes), limit, offset)
	response := map[string]any{
		"notes":   notes[start:end],
		"folders": folders,
	}
	if limit != nil {
		response["pagination"] = paginationInfo(len(notes), limit, offset)
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleGetNote(w http.ResponseWriter, r *http.Request) {
	notePath := r.PathValue("note_path")
	content, ok := s.vault.ReadNote(notePath)
	if !ok {
		writeError(w, http.StatusNotFound, "Note not found")
		return
	}
	response := map[string]any{
		"path":        notePath,
		"content":     content,
		"hash":        vault.HashContent(content),
		"frontmatter": vault.ParseFrontmatter(content),
		"metadata":    s.vault.Metadata(notePath),
	}
	if queryBool(r, "include_backlinks", true) {
		response["backlinks"] = s.vault.Backlinks(notePath)
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) refuseNoteNameClash(notePath string, creating bool) (int, string, bool) {
	if conflict := s.vault.NoteNameConflict(notePath); conflict != "" {
		return http.StatusConflict, "A note already exists at: " + conflict, false
	}
	if creating && s.vault.NoteExistsExact(notePath) {
		return http.StatusConflict, "A note already exists at: " + notePath, false
	}
	if vault.PathHasHash(notePath) && !s.vault.NoteExistsExact(notePath) {
		return http.StatusBadRequest, "Note name cannot contain '#'", false
	}
	return 0, "", true
}

func (s *Server) handleSaveNote(w http.ResponseWriter, r *http.Request) {
	notePath := r.PathValue("note_path")
	var body struct {
		Content  string  `json:"content"`
		BaseHash *string `json:"base_hash"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}

	if status, msg, ok := s.refuseNoteNameClash(notePath, false); !ok {
		writeError(w, status, msg)
		return
	}

	existing, exists := s.vault.ReadNote(notePath)
	isNew := !exists

	if body.BaseHash != nil && *body.BaseHash != "" && !isNew {
		currentHash := vault.HashContent(existing)
		if currentHash != *body.BaseHash {
			writeJSON(w, http.StatusConflict, map[string]any{
				"detail": "Note changed on disk since it was loaded",
				"hash":   currentHash,
			})
			return
		}
	}

	if err := s.vault.SaveNote(notePath, body.Content); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save note")
		return
	}

	message := "Note saved successfully"
	if isNew {
		message = "Note created successfully"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    notePath,
		"message": message,
		"content": body.Content,
		"hash":    vault.HashContent(body.Content),
	})
}

func (s *Server) handleAppendNote(w http.ResponseWriter, r *http.Request) {
	notePath := r.PathValue("note_path")
	var body struct {
		Content      string `json:"content"`
		AddTimestamp bool   `json:"add_timestamp"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.Content == "" {
		writeError(w, http.StatusBadRequest, "Content to append is required")
		return
	}
	existing, ok := s.vault.ReadNote(notePath)
	if !ok {
		writeError(w, http.StatusNotFound, "Note not found")
		return
	}
	appendContent := "\n\n" + body.Content
	if body.AddTimestamp {
		appendContent = "\n\n---\n\n**" + time.Now().Format("2006-01-02 15:04") + "**\n\n" + body.Content
	}
	if err := s.vault.SaveNote(notePath, existing+appendContent); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to append to note")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    notePath,
		"message": "Content appended successfully",
	})
}

func (s *Server) handleDeleteNote(w http.ResponseWriter, r *http.Request) {
	notePath := r.PathValue("note_path")
	if !s.vault.DeleteNote(notePath) {
		writeError(w, http.StatusNotFound, "Note not found")
		return
	}
	s.shares.Revoke(notePath)
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": "Note deleted successfully",
	})
}

func (s *Server) handleReplaceInNote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path   string `json:"path"`
		OldStr string `json:"old_str"`
		NewStr *string `json:"new_str"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.Path == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}
	if body.OldStr == "" {
		writeError(w, http.StatusBadRequest, "old_str is required")
		return
	}
	if body.NewStr == nil {
		writeError(w, http.StatusBadRequest, "new_str is required (use an empty string to delete)")
		return
	}
	existing, ok := s.vault.ReadNote(body.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "Note not found")
		return
	}
	count := strings.Count(existing, body.OldStr)
	if count == 0 {
		writeError(w, http.StatusConflict, "old_str not found in note")
		return
	}
	if count > 1 {
		writeError(w, http.StatusConflict, fmt.Sprintf(
			"old_str found %d times; include more surrounding text to make it unique", count))
		return
	}
	updated := strings.Replace(existing, body.OldStr, *body.NewStr, 1)
	if err := s.vault.SaveNote(body.Path, updated); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save note")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    body.Path,
		"message": "Note updated successfully",
		"hash":    vault.HashContent(updated),
	})
}

func (s *Server) handleMoveNote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OldPath       string `json:"oldPath"`
		NewPath       string `json:"newPath"`
		ReportBroken  bool   `json:"reportBrokenLinks"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.OldPath == "" || body.NewPath == "" {
		writeError(w, http.StatusBadRequest, "Both oldPath and newPath required")
		return
	}
	ok, msg := s.vault.MoveNote(body.OldPath, body.NewPath)
	if !ok {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	s.shares.UpdatePath(body.OldPath, body.NewPath)
	response := map[string]any{
		"success": true,
		"oldPath": body.OldPath,
		"newPath": body.NewPath,
		"message": "Note moved successfully",
	}
	if body.ReportBroken {
		response["brokenLinksIn"] = []string{}
	}
	writeJSON(w, http.StatusOK, response)
}

// ---------------------------------------------------------------------------
// Folders
// ---------------------------------------------------------------------------

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.Path == "" {
		writeError(w, http.StatusBadRequest, "Folder path required")
		return
	}
	if conflict := s.vault.FolderNameConflict(body.Path); conflict != "" {
		writeError(w, http.StatusConflict, "A folder already exists at: "+conflict)
		return
	}
	if vault.PathHasHash(body.Path) && !s.vault.FolderExistsExact(body.Path) {
		writeError(w, http.StatusBadRequest, "Folder name cannot contain '#'")
		return
	}
	if !s.vault.CreateFolder(body.Path) {
		writeError(w, http.StatusInternalServerError, "Failed to create folder")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    body.Path,
		"message": "Folder created successfully",
	})
}

type folderMoveBody struct {
	OldPath      string `json:"oldPath"`
	NewPath      string `json:"newPath"`
	ReportBroken bool   `json:"reportBrokenLinks"`
}

func (s *Server) handleMoveFolder(w http.ResponseWriter, r *http.Request) {
	s.moveFolder(w, r, "Folder moved successfully")
}

func (s *Server) handleRenameFolder(w http.ResponseWriter, r *http.Request) {
	s.moveFolder(w, r, "Folder renamed successfully")
}

func (s *Server) moveFolder(w http.ResponseWriter, r *http.Request, message string) {
	var body folderMoveBody
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.OldPath == "" || body.NewPath == "" {
		writeError(w, http.StatusBadRequest, "Both oldPath and newPath required")
		return
	}
	ok, msg := s.vault.MoveFolder(body.OldPath, body.NewPath)
	if !ok {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	s.shares.UpdatePrefix(body.OldPath, body.NewPath)
	response := map[string]any{
		"success": true,
		"oldPath": body.OldPath,
		"newPath": body.NewPath,
		"message": message,
	}
	if body.ReportBroken {
		response["brokenLinksIn"] = []string{}
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleDeleteFolder(w http.ResponseWriter, r *http.Request) {
	folderPath := r.PathValue("folder_path")
	if folderPath == "" {
		writeError(w, http.StatusBadRequest, "Folder path required")
		return
	}
	if queryBool(r, "require_empty", false) {
		if !s.vault.FolderIsEmpty(folderPath) {
			if _, ok := s.vault.ResolveDir(folderPath); ok {
				writeError(w, http.StatusConflict, "Folder is not empty: "+folderPath)
				return
			}
		}
	}
	if !s.vault.DeleteFolder(folderPath) {
		writeError(w, http.StatusInternalServerError, "Failed to delete folder")
		return
	}
	s.shares.DeleteUnderPrefix(folderPath)
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    folderPath,
		"message": "Folder deleted successfully",
	})
}

// ---------------------------------------------------------------------------
// Tags
// ---------------------------------------------------------------------------

func (s *Server) handleTags(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tags": s.vault.Tags()})
}

func (s *Server) handleTagsMatch(w http.ResponseWriter, r *http.Request) {
	tags := r.URL.Query()["tags"]
	if len(tags) == 0 {
		writeError(w, http.StatusBadRequest, "At least one tag required")
		return
	}
	limit, ok := queryLimit(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid limit")
		return
	}
	offset := queryOffset(r)
	match := r.URL.Query().Get("match")
	if match == "" {
		match = "all"
	}
	if match != "any" {
		match = "all"
	}

	notes := s.vault.NotesByTags(tags, match)
	sort.Slice(notes, func(i, j int) bool {
		return strings.ToLower(notes[i].Path) < strings.ToLower(notes[j].Path)
	})
	start, end := pageBounds(len(notes), limit, offset)
	response := map[string]any{
		"tags":  tags,
		"match": match,
		"count": len(notes),
		"notes": notes[start:end],
	}
	if limit != nil {
		response["pagination"] = paginationInfo(len(notes), limit, offset)
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleNotesByTag(w http.ResponseWriter, r *http.Request) {
	tag := r.PathValue("tag_name")
	limit, ok := queryLimit(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid limit")
		return
	}
	offset := queryOffset(r)
	notes := s.vault.NotesByTags([]string{tag}, "all")
	sort.Slice(notes, func(i, j int) bool {
		return strings.ToLower(notes[i].Path) < strings.ToLower(notes[j].Path)
	})
	start, end := pageBounds(len(notes), limit, offset)
	response := map[string]any{
		"tag":   tag,
		"count": len(notes),
		"notes": notes[start:end],
	}
	if limit != nil {
		response["pagination"] = paginationInfo(len(notes), limit, offset)
	}
	writeJSON(w, http.StatusOK, response)
}

// ---------------------------------------------------------------------------
// Templates
// ---------------------------------------------------------------------------

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"templates": s.vault.Templates()})
}

func (s *Server) handleTemplate(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("template_name")
	content, ok := s.vault.TemplateContent(name)
	if !ok {
		writeError(w, http.StatusNotFound, "Template not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "content": content})
}

func (s *Server) handleCreateFromTemplate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TemplateName string `json:"templateName"`
		NotePath     string `json:"notePath"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if body.TemplateName == "" || body.NotePath == "" {
		writeError(w, http.StatusBadRequest, "Template name and note path required")
		return
	}
	if status, msg, ok := s.refuseNoteNameClash(body.NotePath, true); !ok {
		writeError(w, status, msg)
		return
	}
	content, ok := s.vault.TemplateContent(body.TemplateName)
	if !ok {
		writeError(w, http.StatusNotFound, "Template not found")
		return
	}
	finalContent := vault.ApplyTemplatePlaceholders(content, body.NotePath)
	if err := s.vault.SaveNote(body.NotePath, finalContent); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create note from template")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"path":    body.NotePath,
		"message": "Note created from template successfully",
		"content": finalContent,
	})
}
