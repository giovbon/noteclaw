package vault

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	wikilinkRe = regexp.MustCompile(`\[\[([^\]|]+)(?:\|[^\]]+)?\]\]`)
	mdlinkRe   = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
)

// ExtractLinks pulls raw wikilink targets and markdown-link paths out of a note.
func ExtractLinks(content string) RawLinks {
	links := RawLinks{Wikilinks: []string{}, Mdlinks: []string{}}
	for _, m := range wikilinkRe.FindAllStringSubmatch(content, -1) {
		links.Wikilinks = append(links.Wikilinks, strings.TrimSpace(m[1]))
	}
	for _, m := range mdlinkRe.FindAllStringSubmatch(content, -1) {
		target := m[2]
		lower := strings.ToLower(target)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(target, "#") ||
			strings.HasPrefix(lower, "data:") {
			continue
		}
		links.Mdlinks = append(links.Mdlinks, target)
	}
	return links
}

func extractLinks(content string) RawLinks { return ExtractLinks(content) }

// ---------------------------------------------------------------------------
// Frontmatter
// ---------------------------------------------------------------------------

var fieldKeyRe = regexp.MustCompile(`^([a-zA-Z_][\p{L}\p{N}_-]*)\s*:\s*(.*)$`)
var dateOnlyRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func frontmatterBlock(content string) (string, bool) {
	if strings.TrimSpace(content) == "" || !strings.HasPrefix(strings.TrimSpace(content), "---") {
		return "", false
	}
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return strings.Join(lines[1:i], "\n"), true
		}
	}
	return "", false
}

type fmField struct {
	key   string
	block string
	raw   string
}

func splitFrontmatterFields(block string) []fmField {
	var fields []fmField
	var key, keyLine, inline string
	var continuations []string

	flush := func() {
		if key == "" {
			return
		}
		parts := []string{keyLine}
		parts = append(parts, continuations...)
		rawParts := continuations
		if inline != "" {
			rawParts = append([]string{inline}, continuations...)
		}
		fields = append(fields, fmField{
			key:   key,
			block: strings.Join(parts, "\n"),
			raw:   strings.TrimSpace(strings.Join(rawParts, "\n")),
		})
	}

	for _, line := range strings.Split(block, "\n") {
		if m := fieldKeyRe.FindStringSubmatch(line); m != nil {
			flush()
			key = m[1]
			inline = m[2]
			keyLine = line
			continuations = nil
		} else if key != "" {
			continuations = append(continuations, line)
		}
	}
	flush()
	return fields
}

// ParseFrontmatter returns the leading YAML block as a JSON-ready object.
func ParseFrontmatter(content string) map[string]any {
	block, ok := frontmatterBlock(content)
	if !ok {
		return nil
	}
	fields := splitFrontmatterFields(block)
	if len(fields) == 0 {
		return nil
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		var parsed map[string]any
		if err := yaml.Unmarshal([]byte(f.block), &parsed); err != nil || len(parsed) != 1 {
			if f.raw != "" {
				out[f.key] = f.raw
			} else {
				out[f.key] = nil
			}
			continue
		}
		var value any
		for _, v := range parsed {
			value = v
		}
		value = jsonReady(value, f.raw)
		if f.key == "tags" {
			value = uniqueTags(value)
		}
		out[f.key] = value
	}
	return out
}

func jsonReady(v any, raw string) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string, bool, int, int64, uint64, float64, float32:
		return x
	case time.Time:
		if dateOnlyRe.MatchString(strings.TrimSpace(raw)) {
			return x.Format("2006-01-02")
		}
		if x.Location() == time.UTC || x.Location().String() == "UTC" {
			return x.Format("2006-01-02T15:04:05") + "Z"
		}
		return x.Format(time.RFC3339)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = jsonReady(item, "")
		}
		return out
	case []any:
		out := make([]any, 0, len(x))
		for _, item := range x {
			out = append(out, jsonReady(item, ""))
		}
		return out
	default:
		return fmt.Sprint(x)
	}
}

func uniqueTags(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	seen := map[string]bool{}
	out := make([]any, 0, len(list))
	for _, item := range list {
		marker := fmt.Sprint(item)
		if s, ok := item.(string); ok {
			marker = strings.ToLower(s)
		}
		if seen[marker] {
			continue
		}
		seen[marker] = true
		out = append(out, item)
	}
	return out
}

func unquoteTag(tag string) string {
	tag = strings.TrimSpace(tag)
	if len(tag) >= 2 {
		first, last := tag[0], tag[len(tag)-1]
		if first == last && (first == '"' || first == '\'') {
			return strings.TrimSpace(tag[1 : len(tag)-1])
		}
	}
	return tag
}

// ParseTags extracts lowercased, unique, sorted tags from the frontmatter.
func ParseTags(content string) []string {
	tags := []string{}
	if !strings.HasPrefix(strings.TrimSpace(content), "---") {
		return tags
	}
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return tags
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end == -1 {
		return tags
	}
	inList := false
	for _, line := range lines[1:end] {
		stripped := strings.TrimSpace(line)
		if strings.HasPrefix(stripped, "tags:") {
			rest := strings.TrimSpace(stripped[5:])
			if strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") {
				inner := rest[1 : len(rest)-1]
				for _, t := range strings.Split(inner, ",") {
					t = strings.ToLower(unquoteTag(t))
					if t != "" {
						tags = append(tags, t)
					}
				}
				break
			} else if rest != "" {
				tags = append(tags, strings.ToLower(unquoteTag(rest)))
				break
			}
			inList = true
		} else if inList {
			if strings.HasPrefix(stripped, "-") {
				t := strings.ToLower(unquoteTag(stripped[1:]))
				if t != "" {
					tags = append(tags, t)
				}
			} else if stripped != "" && !strings.HasPrefix(stripped, "#") {
				break
			}
		}
	}
	return normalizeTagList(tags)
}

func parseTags(content string) []string { return ParseTags(content) }

func normalizeTagList(tags []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Templates
// ---------------------------------------------------------------------------

// Template is one entry in GET /api/templates.
type Template struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Modified string `json:"modified"`
}

// Templates lists every markdown file in _templates.
func (v *Vault) Templates() []Template {
	dir := filepath.Join(v.root, "_templates")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []Template{}
	}
	out := make([]Template, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Template{
			Name:     strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())),
			Path:     "_templates/" + e.Name(),
			Modified: isoUTC(info.ModTime()),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// TemplateContent returns the raw template text.
func (v *Vault) TemplateContent(name string) (string, bool) {
	if strings.ContainsAny(name, "/\\") || name == "" {
		return "", false
	}
	abs := filepath.Join(v.root, "_templates", name+".md")
	if !v.inside(abs) {
		return "", false
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", false
	}
	return string(b), true
}

var strftimePlaceholderRe = regexp.MustCompile(`\{\{(date|time|datetime):([^{}]+)\}\}`)

// ApplyTemplatePlaceholders fills {{date}}, {{time}} and friends.
func ApplyTemplatePlaceholders(content, notePath string) string {
	now := time.Now()
	content = strftimePlaceholderRe.ReplaceAllStringFunc(content, func(m string) string {
		parts := strftimePlaceholderRe.FindStringSubmatch(m)
		return strftime(now, parts[2])
	})

	note := path.Base(notePath)
	title := strings.TrimSuffix(note, path.Ext(note))
	parent := path.Dir(notePath)
	folder := path.Base(parent)
	if parent == "." || parent == "/" || parent == "" {
		folder = "Root"
	}

	repl := map[string]string{
		"{{date}}":      now.Format("2006-01-02"),
		"{{time}}":      now.Format("15:04:05"),
		"{{datetime}}":  now.Format("2006-01-02 15:04:05"),
		"{{timestamp}}": fmt.Sprintf("%d", now.Unix()),
		"{{year}}":      now.Format("2006"),
		"{{month}}":     now.Format("01"),
		"{{day}}":       now.Format("02"),
		"{{title}}":     title,
		"{{folder}}":    folder,
	}
	for k, val := range repl {
		content = strings.ReplaceAll(content, k, val)
	}
	return content
}

// strftime implements the subset of Python's strftime used by templates.
func strftime(t time.Time, format string) string {
	var b strings.Builder
	runes := []rune(format)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '%' || i+1 >= len(runes) {
			b.WriteRune(runes[i])
			continue
		}
		i++
		switch runes[i] {
		case 'a':
			b.WriteString(t.Format("Mon"))
		case 'A':
			b.WriteString(t.Format("Monday"))
		case 'b':
			b.WriteString(t.Format("Jan"))
		case 'B':
			b.WriteString(t.Format("January"))
		case 'c':
			b.WriteString(t.Format("Mon Jan  2 15:04:05 2006"))
		case 'd':
			b.WriteString(t.Format("02"))
		case 'e':
			b.WriteString(fmt.Sprintf("%2d", t.Day()))
		case 'H':
			b.WriteString(t.Format("15"))
		case 'I':
			b.WriteString(t.Format("03"))
		case 'j':
			b.WriteString(fmt.Sprintf("%03d", t.YearDay()))
		case 'm':
			b.WriteString(t.Format("01"))
		case 'M':
			b.WriteString(t.Format("04"))
		case 'p':
			if t.Hour() < 12 {
				b.WriteString("AM")
			} else {
				b.WriteString("PM")
			}
		case 'S':
			b.WriteString(t.Format("05"))
		case 'U':
			b.WriteString(fmt.Sprintf("%02d", (t.YearDay()+6-int(t.Weekday()))/7))
		case 'V':
			_, week := t.ISOWeek()
			b.WriteString(fmt.Sprintf("%02d", week))
		case 'w':
			b.WriteString(fmt.Sprintf("%d", int(t.Weekday())))
		case 'W':
			b.WriteString(fmt.Sprintf("%02d", (t.YearDay()+6-(int(t.Weekday())+6)%7)/7))
		case 'x':
			b.WriteString(t.Format("01/02/06"))
		case 'X':
			b.WriteString(t.Format("15:04:05"))
		case 'y':
			b.WriteString(t.Format("06"))
		case 'Y':
			b.WriteString(t.Format("2006"))
		case 'z':
			b.WriteString(t.Format("-0700"))
		case 'Z':
			b.WriteString(t.Format("MST"))
		case 's':
			b.WriteString(fmt.Sprintf("%d", t.Unix()))
		case '%':
			b.WriteRune('%')
		default:
			b.WriteRune('%')
			b.WriteRune(runes[i])
		}
	}
	return b.String()
}
