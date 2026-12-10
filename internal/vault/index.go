package vault

import (
	"html"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Index is an immutable snapshot of the vault's derived data.
type Index struct {
	notes     map[string]*Note
	folders   map[string]bool
	rawLinks  map[string]RawLinks
	linksFwd  map[string]map[string]string
	linksBack map[string]map[string]bool

	wikilinkTokens map[string]map[string]bool
	searchTerms    map[string]map[string]bool

	built bool
}

func newIndex() *Index {
	return &Index{
		notes:          map[string]*Note{},
		folders:        map[string]bool{},
		rawLinks:       map[string]RawLinks{},
		linksFwd:       map[string]map[string]string{},
		linksBack:      map[string]map[string]bool{},
		wikilinkTokens: map[string]map[string]bool{},
		searchTerms:    map[string]map[string]bool{},
	}
}

// ---------------------------------------------------------------------------
// Search folding / tokenization
// ---------------------------------------------------------------------------

var searchTokenRe = regexp.MustCompile(`[\p{L}\p{N}_-]{2,}`)

// FoldForSearch lowercases and drops accents.
func FoldForSearch(s string) string {
	decomposed := norm.NFD.String(strings.ToLower(s))
	var b strings.Builder
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (ix *Index) addSearchTerms(rel, content string) {
	for _, term := range searchTokenRe.FindAllString(FoldForSearch(content), -1) {
		bucket := ix.searchTerms[term]
		if bucket == nil {
			bucket = map[string]bool{}
			ix.searchTerms[term] = bucket
		}
		bucket[rel] = true
	}
}

// ---------------------------------------------------------------------------
// Link resolution (mirrors note_index._Resolver)
// ---------------------------------------------------------------------------

type resolver struct {
	paths       map[string]bool
	pathsLower  map[string]string
	namesLower  map[string]string
}

func newResolver(notePaths map[string]bool) *resolver {
	r := &resolver{
		paths:      notePaths,
		pathsLower: map[string]string{},
		namesLower: map[string]string{},
	}
	for p := range notePaths {
		r.pathsLower[strings.ToLower(p)] = p
		if strings.HasSuffix(p, ".md") {
			r.pathsLower[strings.ToLower(strings.TrimSuffix(p, ".md"))] = p
		}
		base := path.Base(p)
		r.namesLower[strings.ToLower(strings.TrimSuffix(base, path.Ext(base)))] = p
		r.namesLower[strings.ToLower(base)] = p
	}
	return r
}

func (r *resolver) resolveWikilink(target, sourceFolder string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	targetLower := strings.ToLower(target)

	if sourceFolder != "" && !strings.Contains(target, "/") {
		rel := sourceFolder + "/" + target
		if r.paths[rel] {
			if strings.HasSuffix(rel, ".md") {
				return rel
			}
			return rel + ".md"
		}
		if r.paths[rel+".md"] {
			return rel + ".md"
		}
		if p, ok := r.pathsLower[strings.ToLower(rel)]; ok {
			return p
		}
		if p, ok := r.pathsLower[strings.ToLower(rel+".md")]; ok {
			return p
		}
	}

	if r.paths[target] {
		if strings.HasSuffix(target, ".md") {
			return target
		}
		return target + ".md"
	}
	if r.paths[target+".md"] {
		return target + ".md"
	}
	if p, ok := r.pathsLower[targetLower]; ok {
		return p
	}
	if p, ok := r.pathsLower[targetLower+".md"]; ok {
		return p
	}
	if p, ok := r.namesLower[targetLower]; ok {
		return p
	}
	return ""
}

func (r *resolver) resolveMdlink(linkPath, sourceFolder string) string {
	if linkPath == "" {
		return ""
	}
	linkPath = strings.SplitN(linkPath, "#", 2)[0]
	if linkPath == "" {
		return ""
	}
	linkPath = urlUnquote(linkPath)
	linkPath = strings.TrimPrefix(linkPath, "./")
	withMD := linkPath
	if !strings.HasSuffix(strings.ToLower(withMD), ".md") {
		withMD += ".md"
	}

	if sourceFolder != "" && !strings.HasPrefix(linkPath, "/") {
		rel := sourceFolder + "/" + linkPath
		relMD := sourceFolder + "/" + withMD
		if r.paths[rel] {
			if strings.HasSuffix(rel, ".md") {
				return rel
			}
			return rel + ".md"
		}
		if r.paths[relMD] {
			return relMD
		}
		if p, ok := r.pathsLower[strings.ToLower(rel)]; ok {
			return p
		}
		if p, ok := r.pathsLower[strings.ToLower(relMD)]; ok {
			return p
		}
	}

	if r.paths[linkPath] {
		if strings.HasSuffix(linkPath, ".md") {
			return linkPath
		}
		return linkPath + ".md"
	}
	if r.paths[withMD] {
		return withMD
	}
	if p, ok := r.pathsLower[strings.ToLower(linkPath)]; ok {
		return p
	}
	if p, ok := r.pathsLower[strings.ToLower(withMD)]; ok {
		return p
	}
	return ""
}

func urlUnquote(s string) string {
	// Handles %20 and friends without pulling in net/url for every call.
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := hexVal(s[i+1])
			lo, ok2 := hexVal(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func (ix *Index) resolveLinks() {
	notePaths := map[string]bool{}
	for p, n := range ix.notes {
		if n.Type == "note" {
			notePaths[p] = true
		}
	}
	res := newResolver(notePaths)

	for source, raw := range ix.rawLinks {
		folder := path.Dir(source)
		if folder == "." {
			folder = ""
		}
		targets := map[string]string{}

		for _, target := range raw.Wikilinks {
			resolved := res.resolveWikilink(target, folder)
			if resolved != "" && resolved != source {
				if _, exists := targets[resolved]; !exists {
					targets[resolved] = "wikilink"
				}
			}
			lower := strings.ToLower(strings.TrimSpace(target))
			if lower != "" {
				ix.addToken(lower, source)
				noExt := strings.TrimSuffix(lower, ".md")
				if noExt != lower {
					ix.addToken(noExt, source)
				}
			}
		}
		for _, linkPath := range raw.Mdlinks {
			resolved := res.resolveMdlink(linkPath, folder)
			if resolved != "" && resolved != source {
				if _, exists := targets[resolved]; !exists {
					targets[resolved] = "markdown"
				}
			}
		}
		if len(targets) > 0 {
			ix.linksFwd[source] = targets
			for t := range targets {
				bucket := ix.linksBack[t]
				if bucket == nil {
					bucket = map[string]bool{}
					ix.linksBack[t] = bucket
				}
				bucket[source] = true
			}
		}
	}
	ix.built = true
}

func (ix *Index) addToken(token, source string) {
	bucket := ix.wikilinkTokens[token]
	if bucket == nil {
		bucket = map[string]bool{}
		ix.wikilinkTokens[token] = bucket
	}
	bucket[source] = true
}

// ---------------------------------------------------------------------------
// Search
// ---------------------------------------------------------------------------

func (ix *Index) searchCandidates(query string) (map[string]bool, bool) {
	tokens := searchTokenRe.FindAllString(FoldForSearch(query), -1)
	if len(tokens) == 0 {
		return nil, false
	}
	buckets := make([]map[string]bool, len(tokens))
	for i := range buckets {
		buckets[i] = map[string]bool{}
	}
	for term, paths := range ix.searchTerms {
		for i, token := range tokens {
			if strings.Contains(term, token) {
				for p := range paths {
					buckets[i][p] = true
				}
			}
		}
	}
	result := buckets[0]
	for _, bucket := range buckets[1:] {
		for p := range result {
			if !bucket[p] {
				delete(result, p)
			}
		}
	}
	return result, true
}

type span struct{ start, end int } // rune offsets

func foldedSpans(content, foldedQuery string, limit int) []span {
	origRunes := []rune(content)
	folded := make([]rune, 0, len(origRunes))
	origin := make([]int, 0, len(origRunes))
	for i, r := range origRunes {
		f := foldRune(r)
		for _, fr := range f {
			folded = append(folded, fr)
			origin = append(origin, i)
		}
	}
	needle := []rune(foldedQuery)
	if len(needle) == 0 {
		return nil
	}
	var out []span
	for pos := 0; pos+len(needle) <= len(folded); {
		match := true
		for k := 0; k < len(needle); k++ {
			if folded[pos+k] != needle[k] {
				match = false
				break
			}
		}
		if !match {
			pos++
			continue
		}
		start := origin[pos]
		stop := origin[pos+len(needle)-1] + 1
		for stop < len(origRunes) && unicode.Is(unicode.Mn, origRunes[stop]) {
			stop++
		}
		out = append(out, span{start, stop})
		if len(out) >= limit {
			break
		}
		pos += len(needle)
	}
	return out
}

func foldRune(r rune) []rune {
	decomposed := norm.NFD.String(strings.ToLower(string(r)))
	out := make([]rune, 0, len(decomposed))
	for _, dr := range decomposed {
		if unicode.Is(unicode.Mn, dr) {
			continue
		}
		out = append(out, dr)
	}
	return out
}

// Search returns notes whose content contains the query, accent/case
// insensitively, with up to three highlighted snippets each.
func (v *Vault) Search(query string) []SearchResult {
	ix := v.Index()
	foldedQuery := FoldForSearch(query)
	if foldedQuery == "" {
		return []SearchResult{}
	}

	var candidates map[string]bool
	indexed := false
	if c, ok := ix.searchCandidates(query); ok {
		candidates = c
		indexed = true
	}

	paths := make([]string, 0)
	if indexed {
		for p := range candidates {
			if n := ix.notes[p]; n != nil && n.Type == "note" {
				paths = append(paths, p)
			}
		}
	} else {
		for p, n := range ix.notes {
			if n.Type == "note" {
				paths = append(paths, p)
			}
		}
	}
	sort.Slice(paths, func(i, j int) bool {
		a, b := ix.notes[paths[i]], ix.notes[paths[j]]
		if !a.mtime.Equal(b.mtime) {
			return a.mtime.After(b.mtime)
		}
		return paths[i] < paths[j]
	})

	results := make([]SearchResult, 0)
	for _, p := range paths {
		content, ok := v.ReadNote(p)
		if !ok {
			continue
		}
		spans := foldedSpans(content, foldedQuery, 3)
		if len(spans) == 0 {
			continue
		}
		runes := []rune(content)
		matches := make([]SearchMatch, 0, len(spans))
		for _, sp := range spans {
			ctxStart := sp.start - 15
			if ctxStart < 0 {
				ctxStart = 0
			}
			ctxEnd := sp.end + 15
			if ctxEnd > len(runes) {
				ctxEnd = len(runes)
			}
			before := strings.ReplaceAll(string(runes[ctxStart:sp.start]), "\n", " ")
			matched := strings.ReplaceAll(string(runes[sp.start:sp.end]), "\n", " ")
			after := strings.ReplaceAll(string(runes[ctxEnd:ctxEnd]), "\n", " ")
			_ = after
			tail := ""
			if sp.end < ctxEnd {
				tail = strings.ReplaceAll(string(runes[sp.end:ctxEnd]), "\n", " ")
			}
			snippet := html.EscapeString(before) + `<mark class="search-highlight">` +
				html.EscapeString(matched) + `</mark>` + html.EscapeString(tail)
			if ctxStart > 0 {
				snippet = "..." + snippet
			}
			if ctxEnd < len(runes) {
				snippet += "..."
			}
			line := 1 + strings.Count(string(runes[:sp.start]), "\n")
			matches = append(matches, SearchMatch{LineNumber: line, Context: snippet})
		}
		n := ix.notes[p]
		folder := path.Dir(p)
		if folder == "." {
			folder = ""
		}
		results = append(results, SearchResult{
			Name:    n.Name,
			Path:    p,
			Folder:  folder,
			Matches: matches,
		})
	}
	return results
}

// ---------------------------------------------------------------------------
// Tags
// ---------------------------------------------------------------------------

// Tags returns {tag: note count}.
func (v *Vault) Tags() map[string]int {
	ix := v.Index()
	out := map[string]int{}
	for path, n := range ix.notes {
		if n.Type != "note" {
			continue
		}
		_ = path
		for _, t := range n.Tags {
			out[t]++
		}
	}
	return out
}

// NotesByTags returns notes carrying all/any of the tags.
func (v *Vault) NotesByTags(tags []string, match string) []Note {
	ix := v.Index()
	lowered := make([]string, 0, len(tags))
	for _, t := range tags {
		lowered = append(lowered, strings.ToLower(strings.TrimSpace(t)))
	}

	var paths map[string]bool
	for _, t := range lowered {
		set := map[string]bool{}
		for p, n := range ix.notes {
			if n.Type != "note" {
				continue
			}
			for _, nt := range n.Tags {
				if nt == t {
					set[p] = true
					break
				}
			}
		}
		if paths == nil {
			paths = set
			continue
		}
		if match == "any" {
			for p := range set {
				paths[p] = true
			}
		} else {
			for p := range paths {
				if !set[p] {
					delete(paths, p)
				}
			}
		}
	}
	if paths == nil {
		return []Note{}
	}
	out := make([]Note, 0, len(paths))
	for p := range paths {
		if n := ix.notes[p]; n != nil {
			c := *n
			if c.Tags == nil {
				c.Tags = []string{}
			}
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mtime.After(out[j].mtime) })
	return out
}

// ---------------------------------------------------------------------------
// Backlinks
// ---------------------------------------------------------------------------

// Backlinks returns the notes that link to target.
func (v *Vault) Backlinks(target string) []Backlink {
	ix := v.Index()
	targetLower := strings.ToLower(target)
	targetNoExt := strings.TrimSuffix(targetLower, ".md")
	stem := strings.ToLower(strings.TrimSuffix(path.Base(target), path.Ext(target)))
	refs := map[string]bool{targetLower: true, targetNoExt: true, stem: true}

	candidates := map[string]bool{}
	for p := range ix.linksBack[target] {
		candidates[p] = true
	}
	for _, key := range []string{targetLower, targetNoExt, stem} {
		for p := range ix.wikilinkTokens[key] {
			candidates[p] = true
		}
	}
	delete(candidates, target)

	type pair struct {
		path string
		rec  *Note
	}
	list := make([]pair, 0, len(candidates))
	for p := range candidates {
		if n := ix.notes[p]; n != nil && n.Type == "note" {
			list = append(list, pair{p, n})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].rec.mtime.After(list[j].rec.mtime) })

	out := []Backlink{}
	for _, item := range list {
		content, ok := v.ReadNote(item.path)
		if !ok {
			continue
		}
		found := extractBacklinkReferences(content, item.path, target, targetLower, targetNoExt, refs)
		if len(found) > 3 {
			found = found[:3]
		}
		if len(found) == 0 {
			continue
		}
		out = append(out, Backlink{
			Path:       item.path,
			Name:       strings.TrimSuffix(item.rec.Name, ".md"),
			References: found,
		})
	}
	return out
}

func extractBacklinkReferences(content, sourcePath, target, targetLower, targetNoExt string, wikiRefs map[string]bool) []BacklinkReference {
	sourceFolder := path.Dir(sourcePath)
	if sourceFolder == "." {
		sourceFolder = ""
	}
	found := []BacklinkReference{}

	for i, line := range strings.Split(content, "\n") {
		for _, m := range wikilinkRe.FindAllStringSubmatchIndex(line, -1) {
			raw := line[m[2]:m[3]]
			linkTarget := strings.ToLower(strings.TrimSpace(raw))
			linkNoExt := strings.TrimSuffix(linkTarget, ".md")
			if wikiRefs[linkTarget] || wikiRefs[linkNoExt] {
				found = append(found, BacklinkReference{
					LineNumber: i + 1,
					Context:    contextAround(line, m[0], m[1]),
					Type:       "wikilink",
				})
			}
		}
		for _, m := range mdlinkRe.FindAllStringSubmatchIndex(line, -1) {
			linkPath := line[m[4]:m[5]]
			linkPath = strings.SplitN(linkPath, "#", 2)[0]
			if linkPath == "" {
				continue
			}
			lower := strings.ToLower(linkPath)
			if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
				strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "data:") ||
				strings.HasPrefix(linkPath, "#") {
				continue
			}
			linkPath = urlUnquote(linkPath)
			linkPath = strings.TrimPrefix(linkPath, "./")
			withMD := linkPath
			if !strings.HasSuffix(strings.ToLower(withMD), ".md") {
				withMD += ".md"
			}
			matched := false
			if sourceFolder != "" && !strings.HasPrefix(linkPath, "/") {
				if strings.ToLower(sourceFolder+"/"+withMD) == targetLower ||
					strings.ToLower(sourceFolder+"/"+linkPath) == targetNoExt {
					matched = true
				}
			}
			if !matched {
				if strings.ToLower(withMD) == targetLower || strings.ToLower(linkPath) == targetNoExt {
					matched = true
				}
			}
			if matched {
				found = append(found, BacklinkReference{
					LineNumber: i + 1,
					Context:    contextAround(line, m[0], m[1]),
					Type:       "markdown",
				})
			}
		}
	}
	return found
}

func contextAround(line string, start, end int) string {
	if start > 30 {
		start -= 30
	} else {
		start = 0
	}
	end += 30
	if end > len(line) {
		end = len(line)
	}
	// Keep UTF-8 boundaries intact.
	for start > 0 && (line[start]&0xC0) == 0x80 {
		start--
	}
	for end < len(line) && (line[end]&0xC0) == 0x80 {
		end++
	}
	ctx := line[start:end]
	if start > 0 {
		ctx = "..." + ctx
	}
	if end < len(line) {
		ctx += "..."
	}
	return ctx
}

// ---------------------------------------------------------------------------
// Graph
// ---------------------------------------------------------------------------

func hasSystemFolder(p string) bool {
	parent := path.Dir(p)
	if parent == "." {
		return false
	}
	for _, part := range strings.Split(parent, "/") {
		if strings.HasPrefix(part, "_") {
			return true
		}
	}
	return false
}

// Graph returns the node/edge view of the vault.
func (v *Vault) Graph(includeSystem bool) ([]GraphNode, []GraphEdge) {
	ix := v.Index()
	nodes := make([]GraphNode, 0)
	kept := map[string]bool{}
	for p, n := range ix.notes {
		if n.Type != "note" {
			continue
		}
		if !includeSystem && hasSystemFolder(p) {
			continue
		}
		kept[p] = true
		label := n.Name
		nodes = append(nodes, GraphNode{ID: p, Label: label})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	edges := make([]GraphEdge, 0)
	for src, targets := range ix.linksFwd {
		if !kept[src] {
			continue
		}
		for tgt, typ := range targets {
			if !kept[tgt] {
				continue
			}
			edges = append(edges, GraphEdge{Source: src, Target: tgt, Type: typ})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Source != edges[j].Source {
			return edges[i].Source < edges[j].Source
		}
		if edges[i].Target != edges[j].Target {
			return edges[i].Target < edges[j].Target
		}
		return edges[i].Type < edges[j].Type
	})
	return nodes, edges
}

// Summary mirrors the fields /api/stats needs.
func (v *Vault) Summary() map[string]any {
	ix := v.Index()
	notes, media := 0, 0
	var total int64
	var lastModified string
	var lastTime int64
	for _, n := range ix.notes {
		total += n.Size
		if n.Type == "note" {
			notes++
			// Compare through the formatted timestamp by re-reading mtime.
			if t := n.mtime.UnixNano(); t > lastTime {
				lastTime = t
				lastModified = n.Modified
			}
		} else {
			media++
		}
	}
	return map[string]any{
		"notes_count":      notes,
		"media_count":      media,
		"folders_count":    len(ix.folders),
		"tags_count":       len(v.Tags()),
		"total_size_bytes": total,
		"last_modified":    lastModified,
	}
}

// NoteCount is the number of scanned notes and media files.
func (ix *Index) NoteCount() int { return len(ix.notes) }

// FolderCount is the number of scanned folders.
func (ix *Index) FolderCount() int { return len(ix.folders) }

// SearchTermCount is the size of the inverted search index.
func (ix *Index) SearchTermCount() int { return len(ix.searchTerms) }

