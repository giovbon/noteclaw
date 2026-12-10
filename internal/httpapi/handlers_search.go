package httpapi

import (
	"net/http"
	"sort"
	"strings"

	"noteclaw/internal/vault"
)

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Search.Enabled {
		writeError(w, http.StatusForbidden, "Search is disabled")
		return
	}
	q := r.URL.Query().Get("q")
	if strings.TrimSpace(q) == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"results": []vault.SearchResult{},
			"query":   q,
			"message": "No search term provided",
		})
		return
	}

	results := []vault.SearchResult{}
	if len([]rune(strings.TrimSpace(q))) >= 2 {
		results = s.vault.Search(q)
	}

	folder := strings.Trim(r.URL.Query().Get("folder"), "/")
	if folder != "" {
		recursive := queryBool(r, "recursive", true)
		filtered := make([]vault.SearchResult, 0, len(results))
		for _, res := range results {
			if vault.IsInFolder(res.Path, folder, recursive) {
				filtered = append(filtered, res)
			}
		}
		results = filtered
	}

	sort.Slice(results, func(i, j int) bool {
		return strings.ToLower(results[i].Path) < strings.ToLower(results[j].Path)
	})

	limit, ok := queryLimit(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid limit")
		return
	}
	offset := queryOffset(r)
	start, end := pageBounds(len(results), limit, offset)

	response := map[string]any{
		"results": results[start:end],
		"query":   q,
	}
	if limit != nil {
		response["pagination"] = paginationInfo(len(results), limit, offset)
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleGraph(w http.ResponseWriter, r *http.Request) {
	includeSystem := queryBool(r, "include_system_folders", true)
	nodes, edges := s.vault.Graph(includeSystem)
	writeJSON(w, http.StatusOK, map[string]any{
		"nodes": nodes,
		"edges": edges,
	})
}
