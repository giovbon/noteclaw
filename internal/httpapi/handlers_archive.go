package httpapi

import (
	"archive/zip"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"noteclaw/internal/export"
)

var storedArchiveExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true,
	".mp3": true, ".m4a": true, ".ogg": true, ".oga": true, ".opus": true, ".flac": true,
	".mp4": true, ".webm": true, ".mov": true, ".mkv": true, ".avi": true,
	".pdf": true, ".zip": true, ".gz": true, ".bz2": true, ".xz": true, ".7z": true, ".rar": true,
}

func (s *Server) handleArchive(w http.ResponseWriter, r *http.Request) {
	if s.cfg.DemoMode {
		writeError(w, http.StatusForbidden, "Archiving is disabled in demo mode")
		return
	}
	folderPath := strings.Trim(strings.TrimSpace(r.URL.Query().Get("folder")), "/")
	folderDir, ok := s.vault.ResolveDir(folderPath)
	if !ok {
		writeError(w, http.StatusNotFound, "Folder not found")
		return
	}

	type entry struct {
		abs     string
		arcname string
		size    int64
	}
	entries := make([]entry, 0)
	var total int64
	_ = filepath.WalkDir(folderDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == folderDir {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(folderDir, p)
		if err != nil {
			return nil
		}
		entries = append(entries, entry{abs: p, arcname: filepath.ToSlash(rel), size: info.Size()})
		total += info.Size()
		return nil
	})

	if len(entries) == 0 {
		writeError(w, http.StatusNotFound, "Folder has no files to archive")
		return
	}
	if total > int64(s.cfg.ArchiveMaxFolderMB)*1024*1024 {
		writeError(w, http.StatusRequestEntityTooLarge,
			"Folder is over the "+itoa(s.cfg.ArchiveMaxFolderMB)+" MB limit. Archive a subfolder instead, or raise ARCHIVE_MAX_FOLDER_MB.")
		return
	}

	tmp, err := os.CreateTemp("", "notediscovery-archive-*.zip")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to archive folder")
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	zw := zip.NewWriter(tmp)
	for _, e := range entries {
		method := zip.Deflate
		if storedArchiveExtensions[strings.ToLower(path.Ext(e.abs))] {
			method = zip.Store
		}
		info, err := os.Stat(e.abs)
		if err != nil {
			zw.Close()
			tmp.Close()
			writeError(w, http.StatusInternalServerError, "Failed to archive folder")
			return
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			continue
		}
		header.Name = e.arcname
		header.Method = method
		dst, err := zw.CreateHeader(header)
		if err != nil {
			continue
		}
		src, err := os.Open(e.abs)
		if err != nil {
			zw.Close()
			tmp.Close()
			writeError(w, http.StatusInternalServerError, "Failed to archive folder")
			return
		}
		_, copyErr := io.Copy(dst, src)
		src.Close()
		if copyErr != nil {
			zw.Close()
			tmp.Close()
			writeError(w, http.StatusInternalServerError, "Failed to archive folder")
			return
		}
	}
	if err := zw.Close(); err != nil {
		tmp.Close()
		writeError(w, http.StatusInternalServerError, "Failed to archive folder")
		return
	}
	if err := tmp.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to archive folder")
		return
	}

	label := path.Base(folderPath)
	if folderPath == "" || label == "." || label == "/" {
		label = s.cfg.App.Name
	}
	f, err := os.Open(tmpName)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to archive folder")
		return
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil {
		w.Header().Set("Content-Disposition", export.ContentDisposition(label+".zip"))
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Encoding", "identity")
		http.ServeContent(w, r, label+".zip", info.ModTime(), f)
		return
	}
	writeError(w, http.StatusInternalServerError, "Failed to archive folder")
}
