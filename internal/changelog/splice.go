package changelog

import (
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/brc-dd/gh-bump/internal/version"
)

// Section is the rendered markdown of a single release.
type Section struct {
	Version  string
	Markdown string
}

// releaseHeadingRe matches standard changelog release headings:
//   - ## [1.2.0](url) (2026-01-31)
//   - ## 1.2.0 (2026-01-31)
//   - ## <small>[1.2.1](url) (2026-01-31)</small>
//   - ## [1.2.0] - 2026-01-31
//   - ## v1.2.0 / ## 1.2.0
var releaseHeadingRe = regexp.MustCompile(
	`^#{1,3} (?:<small>)?(?:\[([^\]]+)\](?:\([^)]*\))?|(v?[0-9][0-9A-Za-z.+-]*))` +
		`(?: \(\d{4}-\d{2}-\d{2}\)| - \d{4}-\d{2}-\d{2})?(?:</small>)?$`,
)

type placed struct {
	version  string
	markdown string
	depth    int
	incoming bool
}

// FilterExistingPrereleases drops earlier pre-release sections from sections if
// they already exist in existing, preserving manual edits to published pre-releases.
func FilterExistingPrereleases(existing string, sections []Section) []Section {
	if len(sections) <= 1 || existing == "" {
		return sections
	}
	out := make([]Section, 0, len(sections))
	for i, sec := range sections {
		if i < len(sections)-1 {
			if _, found := Find(existing, sec.Version); found {
				continue
			}
		}
		out = append(out, sec)
	}
	return out
}

// Splice inserts or replaces sections in an existing changelog, ordered newest
// first with pre-releases nested one heading level below their stable release.
func Splice(existing string, sections []Section) string {
	head, older := parseChangelog(existing)
	replaced := make(map[string]bool, len(sections))
	for _, s := range sections {
		replaced[canonicalVersion(s.Version)] = true
	}

	all := toPlaced(sections, true)
	for _, s := range older {
		if replaced[s.version] {
			delete(replaced, s.version)
			continue
		}
		all = append(all, s)
	}
	return strings.Join(append([]string{head}, arrange(all, nil)...), "\n\n") + "\n"
}

// Assemble formats sections newest first without a file header.
func Assemble(sections []Section) string {
	if len(sections) == 0 {
		return ""
	}
	return strings.Join(arrange(toPlaced(sections, true), nil), "\n\n") + "\n"
}

// Find returns the raw section for version from a changelog file.
func Find(content, ver string) (string, bool) {
	want := canonicalVersion(ver)
	_, sections := parseChangelog(content)
	for _, s := range sections {
		if s.version == want {
			return s.markdown, true
		}
	}
	return "", false
}

// Notes returns the section for ver along with any nested pre-release sections.
func Notes(content, ver string) (string, bool) {
	want := canonicalVersion(ver)
	rel, err := parseVer(want)
	_, sections := parseChangelog(content)

	var parts []string
	found := false
	for _, s := range sections {
		switch {
		case s.version == want:
			parts = append([]string{s.markdown}, parts...)
			found = true
		case err == nil && !rel.IsPrerelease() && isPrereleaseOf(s.version, rel):
			parts = append(parts, s.markdown)
		}
	}
	if !found {
		return "", false
	}
	return strings.Join(parts, "\n\n") + "\n", true
}

// Newest returns the highest semantic version present in content.
func Newest(content string) (string, bool) {
	_, sections := parseChangelog(content)
	var (
		best    version.Version
		bestStr string
		found   bool
	)
	for _, s := range sections {
		v, err := parseVer(s.version)
		if err != nil {
			continue
		}
		if !found || v.Compare(best) > 0 {
			best, bestStr, found = v, s.version, true
		}
	}
	return bestStr, found
}

// Remove deletes the section for ver from content and re-arranges remaining sections.
func Remove(content, ver string) string {
	want := canonicalVersion(ver)
	head, sections := parseChangelog(content)
	kept := slices.DeleteFunc(slices.Clone(sections), func(s placed) bool { return s.version == want })
	if len(kept) == len(sections) {
		return content
	}
	var touched map[version.Version]bool
	if v, err := parseVer(want); err == nil && !v.IsPrerelease() {
		touched = map[version.Version]bool{v.Core(): true}
	}
	return strings.Join(append([]string{head}, arrange(kept, touched)...), "\n\n") + "\n"
}

// SplitHeading splits the first heading line of a section from its body.
func SplitHeading(section string) (heading, body string) {
	heading, body, _ = strings.Cut(strings.TrimLeft(section, "\n"), "\n")
	return strings.TrimRight(heading, " \t\r"), strings.Trim(body, "\n")
}

func toPlaced(sections []Section, incoming bool) []placed {
	out := make([]placed, len(sections))
	for i, s := range sections {
		out[i] = placed{
			version:  canonicalVersion(s.Version),
			markdown: strings.TrimRight(s.Markdown, " \t\r\n"),
			depth:    2,
			incoming: incoming,
		}
	}
	return out
}

func arrange(all []placed, touchedStable map[version.Version]bool) []string {
	vers := make([]version.Version, len(all))
	valid := make([]bool, len(all))
	stable := make(map[version.Version]bool)
	changedStable := make(map[version.Version]bool, len(touchedStable))
	for k, v := range touchedStable {
		changedStable[k] = v
	}
	for i, s := range all {
		v, err := parseVer(s.version)
		vers[i], valid[i] = v, err == nil
		if valid[i] && !v.IsPrerelease() {
			stable[v.Core()] = true
			if s.incoming {
				changedStable[v.Core()] = true
			}
		}
	}

	order := make([]int, len(all))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if !valid[a] || !valid[b] {
			if valid[a] == valid[b] {
				return 0
			}
			if !valid[a] {
				return -1
			}
			return 1
		}
		return vers[b].Compare(vers[a])
	})

	out := make([]string, 0, len(all))
	for _, i := range order {
		s := all[i]
		if valid[i] && vers[i].IsPrerelease() && (s.incoming || changedStable[vers[i].Core()]) {
			target := 2
			if stable[vers[i].Core()] {
				target = 3
			}
			s.markdown = shiftHeadings(s.markdown, target-s.depth)
		}
		out = append(out, s.markdown)
	}
	return out
}

func parseChangelog(existing string) (head string, sections []placed) {
	s := strings.TrimPrefix(existing, "\uFEFF")
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	src := []byte(s)

	type marker struct {
		offset  int
		depth   int
		version string
	}
	var markers []marker
	doc := mdParser.Parse(text.NewReader(src))
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		h, ok := n.(*ast.Heading)
		if !ok || h.Pos() < 0 {
			continue
		}
		at := h.Pos()
		end := at
		for end < len(src) && src[end] != '\n' {
			end++
		}
		line := strings.TrimRight(string(src[at:end]), " \t")
		m := releaseHeadingRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v, err := parseVer(m[1] + m[2])
		if err != nil {
			continue
		}
		markers = append(markers, marker{offset: at, depth: h.Level, version: v.String()})
	}

	headEnd := len(s)
	if len(markers) > 0 {
		headEnd = markers[0].offset
	}
	head = strings.TrimRight(s[:headEnd], " \t\r\n")
	if head == "" {
		head = "# Changelog"
	}

	for i, m := range markers {
		end := len(s)
		if i+1 < len(markers) {
			end = markers[i+1].offset
		}
		sections = append(sections, placed{
			version:  m.version,
			markdown: strings.TrimRight(s[m.offset:end], " \t\r\n"),
			depth:    m.depth,
		})
	}
	return head, sections
}

func shiftHeadings(md string, delta int) string {
	if delta == 0 {
		return md
	}
	src := []byte(md)
	doc := mdParser.Parse(text.NewReader(src))

	type edit struct {
		start, end int
		replace    string
	}
	var edits []edit
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		h, ok := n.(*ast.Heading)
		if !entering || !ok || h.Pos() < 0 || src[h.Pos()] != '#' {
			return ast.WalkContinue, nil
		}
		level := min(max(h.Level+delta, 1), 6)
		end := h.Pos()
		for end < len(src) && src[end] == '#' {
			end++
		}
		edits = append(edits, edit{h.Pos(), end, strings.Repeat("#", level)})
		return ast.WalkSkipChildren, nil
	})
	if len(edits) == 0 {
		return md
	}

	var b strings.Builder
	pos := 0
	for _, e := range edits {
		b.Write(src[pos:e.start])
		b.WriteString(e.replace)
		pos = e.end
	}
	b.Write(src[pos:])
	return strings.TrimRight(b.String(), " \t\r\n")
}

func parseVer(s string) (version.Version, error) {
	return version.Parse(strings.TrimPrefix(strings.TrimSpace(s), "v"))
}

func canonicalVersion(s string) string {
	if v, err := parseVer(s); err == nil {
		return v.String()
	}
	return s
}

func isPrereleaseOf(ver string, stable version.Version) bool {
	v, err := parseVer(ver)
	return err == nil && v.IsPrerelease() && v.Core() == stable.Core()
}
