package vault

import (
	"time"
)

// Note is one file in the vault: a markdown note or a media attachment.
type Note struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Folder   string   `json:"folder"`
	Modified string   `json:"modified"`
	Size     int64    `json:"size"`
	Type     string   `json:"type"`
	Tags     []string `json:"tags"`

	mtime time.Time
}

// RawLinks are the link targets extracted from one note's source.
type RawLinks struct {
	Wikilinks []string `json:"wikilinks"`
	Mdlinks   []string `json:"mdlinks"`
}

// BacklinkReference is one line-level occurrence of a link.
type BacklinkReference struct {
	LineNumber int    `json:"line_number"`
	Context    string `json:"context"`
	Type       string `json:"type"`
}

// Backlink is one note that links to the requested note.
type Backlink struct {
	Path       string              `json:"path"`
	Name       string              `json:"name"`
	References []BacklinkReference `json:"references"`
}

// SearchMatch is one matched line inside a search result.
type SearchMatch struct {
	LineNumber int    `json:"line_number"`
	Context    string `json:"context"`
}

// SearchResult is one note returned by /api/search.
type SearchResult struct {
	Name    string        `json:"name"`
	Path    string        `json:"path"`
	Folder  string        `json:"folder"`
	Matches []SearchMatch `json:"matches"`
}

// GraphNode and GraphEdge are the shapes /api/graph returns.
type GraphNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type GraphEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Type   string `json:"type"`
}
