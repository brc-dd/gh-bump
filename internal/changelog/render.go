package changelog

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/brc-dd/gh-bump/internal/commit"
	"github.com/brc-dd/gh-bump/internal/github"
)

// Entry is a parsed, enriched commit belonging to a release.
type Entry struct {
	commit.Commit
	SHA     string   `json:"sha"`
	Authors []string `json:"authors,omitempty"`
}

// Release describes a single release to render into markdown.
type Release struct {
	Repo         github.Repo `json:"-"`
	Version      string      `json:"version"`
	Tag          string      `json:"tag"`
	PreviousTag  string      `json:"previous_tag,omitempty"`
	Date         time.Time   `json:"date"`
	Entries      []Entry     `json:"entries"`
	Dependencies []string    `json:"dependencies,omitempty"`
}

// Group maps commit types to a section heading.
type Group struct {
	Title string
	Types []string
}

// Options configures markdown rendering.
type Options struct {
	Groups        []Group
	BreakingTitle string
}

// DefaultOptions returns the standard changelog sections.
func DefaultOptions() Options {
	return Options{
		Groups: []Group{
			{Title: "Features", Types: []string{"feat", "feature"}},
			{Title: "Bug Fixes", Types: []string{"fix"}},
			{Title: "Performance Improvements", Types: []string{"perf"}},
			{Title: "Reverts", Types: []string{"revert"}},
		},
		BreakingTitle: "⚠ BREAKING CHANGES",
	}
}

// Lists reports whether commits of commitType appear in a section of their own.
func (o Options) Lists(commitType string) bool {
	for _, g := range o.Groups {
		if slices.Contains(g.Types, commitType) {
			return true
		}
	}
	return false
}

var mdParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()

// Render formats a single release section as markdown, ending with a newline.
func Render(rel Release, opts Options) string {
	entries := sortEntries(rel.Entries)

	var b strings.Builder
	b.WriteString("## ")
	date := rel.Date.UTC().Format("2006-01-02")
	if rel.PreviousTag == "" {
		b.WriteString(rel.Version + " (" + date + ")")
	} else {
		b.WriteString("[" + rel.Version + "](" + rel.Repo.CompareURL(rel.PreviousTag, rel.Tag) + ") (" + date + ")")
	}

	if opts.BreakingTitle != "" {
		var items []renderedItem
		for i := range entries {
			for _, note := range entries[i].Breaking {
				items = append(items, renderBreakingItem(rel.Repo, &entries[i], note))
			}
		}
		writeGroup(&b, opts.BreakingTitle, items)
	}

	for _, g := range opts.Groups {
		var items []renderedItem
		for i := range entries {
			if slices.Contains(g.Types, entries[i].Type) {
				items = append(items, renderCommitItem(rel.Repo, &entries[i]))
			}
		}
		writeGroup(&b, g.Title, items)
	}

	if len(rel.Dependencies) > 0 {
		items := make([]renderedItem, len(rel.Dependencies))
		for i, dep := range rel.Dependencies {
			items[i] = renderedItem{lines: []string{dep}}
		}
		writeGroup(&b, "Dependencies", items)
	}

	b.WriteByte('\n')
	return b.String()
}

type renderedItem struct {
	lines []string
	loose bool
}

func writeGroup(b *strings.Builder, title string, items []renderedItem) {
	if len(items) == 0 {
		return
	}
	b.WriteString("\n\n### " + title + "\n\n")
	for i, it := range items {
		if i > 0 {
			b.WriteByte('\n')
			if items[i-1].loose {
				b.WriteByte('\n')
			}
		}
		b.WriteByte('-')
		for j, line := range it.lines {
			switch {
			case j == 0 && line != "":
				b.WriteString(" " + line)
			case j > 0 && line == "":
				b.WriteByte('\n')
			case j > 0:
				b.WriteString("\n  " + line)
			}
		}
	}
}

func sortEntries(entries []Entry) []Entry {
	col := collate.New(language.English)
	sorted := slices.Clone(entries)
	slices.SortStableFunc(sorted, func(a, b Entry) int {
		return col.CompareString(a.Scope+a.Subject, b.Scope+b.Subject)
	})
	return sorted
}

func renderCommitItem(repo github.Repo, e *Entry) renderedItem {
	linked := map[string]bool{}
	var b strings.Builder
	if e.Scope != "" {
		b.WriteString("**" + escapeInline(e.Scope+":") + "** ")
	}
	b.WriteString(renderSubject(repo, e.Subject, e.PR, linked))
	b.WriteString(" (" + recordLink(shortSHA(e.SHA), repo.CommitURL(e.SHA), linked) + ")")

	if e.Type == "revert" && e.Reverts != nil {
		if _, pr := commit.SplitPRSuffix(e.Reverts.Header); pr != 0 {
			b.WriteString(", reverts " + recordLink("#"+strconv.Itoa(pr), repo.IssueURL(pr), linked))
		}
	}

	for _, part := range []struct {
		prefix string
		refs   []commit.Reference
	}{{", closes ", e.References}, {", references ", e.Mentions}} {
		sep := part.prefix
		for _, ref := range part.refs {
			label, url, ok := resolveRef(repo, ref)
			if !ok || linked[strings.ToLower(url)] {
				continue
			}
			b.WriteString(sep + recordLink(label, url, linked))
			sep = " "
		}
	}
	return renderedItem{lines: []string{b.String()}}
}

func renderBreakingItem(repo github.Repo, e *Entry, note string) renderedItem {
	linked := map[string]bool{}
	if note == e.Subject {
		var b strings.Builder
		if e.Scope != "" {
			b.WriteString("**" + escapeInline(e.Scope+":") + "** ")
		}
		b.WriteString(renderSubject(repo, e.Subject, e.PR, linked))
		if e.SHA != "" {
			b.WriteString(" (" + recordLink(shortSHA(e.SHA), repo.CommitURL(e.SHA), linked) + ")")
		}
		return renderedItem{lines: []string{b.String()}}
	}

	closed := closeOpenFences(note)
	rewritten := autolinkMarkdown(repo, closed, false, true, linked)
	lines := strings.Split(strings.Trim(rewritten, "\n"), "\n")

	var suffix []string
	if e.PR != 0 && !linked[strings.ToLower(repo.IssueURL(e.PR))] {
		suffix = append(suffix, "("+recordLink("#"+strconv.Itoa(e.PR), repo.IssueURL(e.PR), linked)+")")
	}
	if e.SHA != "" && !linked[strings.ToLower(repo.CommitURL(e.SHA))] {
		suffix = append(suffix, "("+recordLink(shortSHA(e.SHA), repo.CommitURL(e.SHA), linked)+")")
	}
	if len(suffix) > 0 {
		refs := strings.Join(suffix, " ")
		if len(lines) == 1 && !startsBlock(lines[0]) {
			lines[0] += " " + refs
		} else {
			lines = append(lines, "", refs)
		}
	}

	if e.Scope != "" {
		scope := "**" + escapeInline(e.Scope+":") + "**"
		if !startsBlock(lines[0]) {
			lines[0] = scope + " " + lines[0]
		} else {
			lines = append([]string{scope, ""}, lines...)
		}
	}
	return renderedItem{
		lines: lines,
		loose: slices.Contains(lines, ""),
	}
}

func renderSubject(repo github.Repo, subject string, pr int, linked map[string]bool) string {
	single := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(subject))
	single = escapeSubjectPrefix(single)
	line := autolinkMarkdown(repo, single, true, false, linked)
	if pr != 0 {
		line += " (" + recordLink("#"+strconv.Itoa(pr), repo.IssueURL(pr), linked) + ")"
	}
	return line
}

func recordLink(label, url string, linked map[string]bool) string {
	if linked != nil {
		linked[strings.ToLower(url)] = true
	}
	return "[" + label + "](" + url + ")"
}

func resolveRef(repo github.Repo, ref commit.Reference) (label, url string, ok bool) {
	target := repo
	prefix := ""
	if ref.Repo != "" && !strings.EqualFold(ref.Repo, repo.NameWithOwner()) {
		owner, name, _ := strings.Cut(ref.Repo, "/")
		target = github.Repo{Host: repo.Host, Owner: owner, Name: name}
		prefix = ref.Repo
	}
	switch {
	case ref.Number > 0:
		return prefix + "#" + strconv.Itoa(ref.Number), target.IssueURL(ref.Number), true
	case ref.SHA != "":
		if prefix != "" {
			prefix += "@"
		}
		return prefix + shortSHA(ref.SHA), target.CommitURL(ref.SHA), true
	default:
		return "", "", false
	}
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func escapeInline(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `_`, `\_`, "`", "\\`").Replace(s)
}

var (
	orderedListRe   = regexp.MustCompile(`^\d{1,9}[.)](?:[ \t]|$)`)
	thematicBreakRe = regexp.MustCompile(`^(?:-[ \t]*){3,}$|^(?:\*[ \t]*){3,}$|^(?:_[ \t]*){3,}$`)
)

func startsBlock(line string) bool {
	if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
		return true
	}
	trimmed := strings.TrimLeft(line, " ")
	for _, p := range []string{"#", ">", "- ", "* ", "+ ", "```", "~~~"} {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return orderedListRe.MatchString(trimmed) || thematicBreakRe.MatchString(trimmed)
}

func escapeSubjectPrefix(s string) string {
	if s == "" {
		return s
	}
	switch {
	case strings.HasPrefix(s, "#"),
		strings.HasPrefix(s, ">"),
		strings.HasPrefix(s, "```"),
		strings.HasPrefix(s, "~~~"),
		strings.HasPrefix(s, "- "), s == "-",
		strings.HasPrefix(s, "+ "), s == "+",
		strings.HasPrefix(s, "* "), s == "*",
		strings.HasPrefix(s, "[ ] "), s == "[ ]",
		strings.HasPrefix(s, "[x] "), s == "[x]",
		strings.HasPrefix(s, "[X] "), s == "[X]",
		thematicBreakRe.MatchString(s):
		return `\` + s
	}
	if orderedListRe.MatchString(s) {
		idx := strings.IndexAny(s, ".)")
		return s[:idx] + `\` + s[idx:]
	}
	// Prevent a leading HTML tag or comment from turning the whole line into an HTMLBlock.
	if len(s) >= 2 && s[0] == '<' && !strings.HasPrefix(s, "<http://") && !strings.HasPrefix(s, "<https://") {
		c := s[1]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '/' || c == '!' {
			if closeIdx := strings.IndexByte(s, '>'); closeIdx > 0 {
				return `\` + s[:closeIdx] + `\>` + s[closeIdx+1:]
			}
			return `\` + s
		}
	}
	return s
}

func closeOpenFences(s string) string {
	var (
		fenceChar byte
		fenceLen  int
	)
	for line := range strings.SplitSeq(s, "\n") {
		spaces := 0
		for spaces < len(line) && line[spaces] == ' ' {
			spaces++
		}
		if spaces > 3 || (spaces < len(line) && line[spaces] == '\t') {
			continue
		}
		trimmed := line[spaces:]
		if fenceLen > 0 {
			n := 0
			for n < len(trimmed) && trimmed[n] == fenceChar {
				n++
			}
			if n >= fenceLen && strings.Trim(trimmed[n:], " \t") == "" {
				fenceChar, fenceLen = 0, 0
			}
			continue
		}
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if n >= 3 && (ch != '`' || strings.IndexByte(trimmed[n:], '`') < 0) {
				fenceChar, fenceLen = ch, n
			}
		}
	}
	if fenceLen == 0 {
		return s
	}
	return strings.TrimRight(s, "\n") + "\n" + strings.Repeat(string(fenceChar), fenceLen)
}

const maxMarkdownBytes = 64 * 1024

// autolinkMarkdown rewrites GitHub issue references (#123, GH-123, owner/repo#123),
// GitHub URLs, and @mentions inside markdown text nodes while skipping code blocks,
// code spans, links, and images. When escapeHTML is true, raw HTML is escaped as text.
// When unwrap is true, soft line breaks inside paragraphs (outside blockquotes) are folded.
func autolinkMarkdown(repo github.Repo, input string, escapeHTML, unwrap bool, linked map[string]bool) string {
	if input == "" || len(input) > maxMarkdownBytes {
		return input
	}
	src := []byte(input)
	doc := mdParser.Parse(text.NewReader(src))

	type spanEdit struct {
		start, end int
		replace    string
		isLink     bool
	}
	var (
		edits           []spanEdit
		cursor          int
		blockquoteDepth int
	)

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := n.(*ast.Blockquote); ok {
			if entering {
				blockquoteDepth++
			} else {
				blockquoteDepth--
			}
			return ast.WalkContinue, nil
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.CodeSpan, *ast.CodeBlock, *ast.FencedCodeBlock:
			advanceCursor(n, src, &cursor)
			return ast.WalkSkipChildren, nil
		case *ast.Image:
			advanceCursor(n, src, &cursor)
			return ast.WalkSkipChildren, nil
		case *ast.Link:
			if linked != nil {
				linked[strings.ToLower(string(v.Destination))] = true
			}
			advanceCursor(n, src, &cursor)
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			rawURL := string(v.URL(src))
			if linked != nil {
				linked[strings.ToLower(rawURL)] = true
			}
			labelBytes := v.Label(src)
			if v.AutoLinkType == ast.AutoLinkURL && len(labelBytes) > 0 {
				if idx := bytes.Index(src[cursor:], labelBytes); idx >= 0 {
					start := cursor + idx
					end := start + len(labelBytes)
					if start > 0 && end < len(src) && src[start-1] == '<' && src[end] == '>' {
						start--
						end++
					}
					cursor = end
					if short, ok := shortenGitHubURL(repo, rawURL); ok {
						edits = append(edits, spanEdit{
							start:   start,
							end:     end,
							replace: "[" + short + "](" + rawURL + ")",
							isLink:  true,
						})
					}
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.HTMLBlock:
			advanceCursor(n, src, &cursor)
			if escapeHTML {
				lines := v.Lines()
				for i := range lines.Len() {
					seg := lines.At(i)
					raw := string(seg.Value(src))
					escaped := strings.NewReplacer("<", `\<`, ">", `\>`).Replace(raw)
					edits = append(edits, spanEdit{start: seg.Start, end: seg.Stop, replace: escaped})
				}
				if v.HasClosure() {
					seg := v.ClosureLine
					raw := string(seg.Value(src))
					escaped := strings.NewReplacer("<", `\<`, ">", `\>`).Replace(raw)
					edits = append(edits, spanEdit{start: seg.Start, end: seg.Stop, replace: escaped})
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			advanceCursor(n, src, &cursor)
			if escapeHTML {
				segs := v.Segments
				for i := range segs.Len() {
					seg := segs.At(i)
					raw := string(seg.Value(src))
					escaped := strings.NewReplacer("<", `\<`, ">", `\>`).Replace(raw)
					edits = append(edits, spanEdit{start: seg.Start, end: seg.Stop, replace: escaped})
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			seg := v.Segment
			if seg.Stop > cursor {
				cursor = seg.Stop
			}
			chunk := string(seg.Value(src))
			for _, m := range findAutolinks(repo, chunk) {
				if linked != nil {
					linked[strings.ToLower(m.url)] = true
				}
				edits = append(edits, spanEdit{
					start:   seg.Start + m.start,
					end:     seg.Start + m.end,
					replace: "[" + m.label + "](" + m.url + ")",
					isLink:  true,
				})
			}
			if unwrap && blockquoteDepth == 0 && v.SoftLineBreak() && !v.HardLineBreak() {
				if _, inPara := v.Parent().(*ast.Paragraph); inPara {
					end := seg.Stop
					for end < len(src) && (src[end] == ' ' || src[end] == '\t') {
						end++
					}
					if end < len(src) && src[end] == '\n' {
						end++
						for end < len(src) && (src[end] == ' ' || src[end] == '\t') {
							end++
						}
						edits = append(edits, spanEdit{start: seg.Stop, end: end, replace: " "})
					}
				}
			}
		}
		return ast.WalkContinue, nil
	})

	if len(edits) == 0 {
		return input
	}
	slices.SortFunc(edits, func(a, b spanEdit) int { return a.start - b.start })

	var b strings.Builder
	pos := 0
	for _, e := range edits {
		if e.start < pos {
			continue
		}
		if e.isLink && e.start > pos && src[e.start-1] == '!' && !isEscaped(src, e.start-1) {
			b.Write(src[pos : e.start-1])
			b.WriteString(`\!`)
		} else {
			b.Write(src[pos:e.start])
		}
		b.WriteString(e.replace)
		pos = e.end
	}
	b.Write(src[pos:])
	return b.String()
}

func advanceCursor(n ast.Node, src []byte, cursor *int) {
	bump := func(pos int) {
		if pos > *cursor {
			*cursor = pos
		}
	}
	switch v := n.(type) {
	case *ast.CodeBlock, *ast.FencedCodeBlock:
		lines := v.Lines()
		if lines.Len() > 0 {
			bump(lines.At(lines.Len() - 1).Stop)
		}
	case *ast.HTMLBlock:
		lines := v.Lines()
		if lines.Len() > 0 {
			bump(lines.At(lines.Len() - 1).Stop)
		}
		if v.HasClosure() {
			bump(v.ClosureLine.Stop)
		}
	case *ast.RawHTML:
		if v.Segments.Len() > 0 {
			bump(v.Segments.At(v.Segments.Len() - 1).Stop)
		}
	case *ast.CodeSpan, *ast.Link, *ast.Image:
		_ = ast.Walk(n, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
			if entering {
				if t, ok := child.(*ast.Text); ok {
					bump(t.Segment.Stop)
				}
			}
			return ast.WalkContinue, nil
		})
		var dest []byte
		switch v := v.(type) {
		case *ast.Link:
			dest = v.Destination
		case *ast.Image:
			dest = v.Destination
		}
		if len(dest) > 0 {
			if idx := bytes.Index(src[*cursor:], dest); idx >= 0 {
				bump(*cursor + idx + len(dest))
			}
		}
	}
}

func isEscaped(src []byte, idx int) bool {
	bs := 0
	for i := idx - 1; i >= 0 && src[i] == '\\'; i-- {
		bs++
	}
	return bs%2 == 1
}

func shortenGitHubURL(repo github.Repo, raw string) (string, bool) {
	rest := raw
	switch {
	case strings.HasPrefix(rest, "https://"):
		rest = rest[len("https://"):]
	case strings.HasPrefix(rest, "http://"):
		rest = rest[len("http://"):]
	default:
		return "", false
	}
	wantHost := repo.Host
	if wantHost == "" {
		wantHost = "github.com"
	}
	host, pathPart, ok := strings.Cut(rest, "/")
	if !ok || !strings.EqualFold(host, wantHost) {
		return "", false
	}
	pathPart, frag, _ := strings.Cut(pathPart, "#")
	pathPart, _, _ = strings.Cut(pathPart, "?")
	parts := strings.Split(pathPart, "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	slug := parts[0] + "/" + parts[1]
	sameRepo := strings.EqualFold(slug, repo.NameWithOwner())

	switch parts[2] {
	case "issues", "pull":
		n, err := strconv.Atoi(parts[3])
		if err != nil || n <= 0 {
			return "", false
		}
		label := "#" + parts[3]
		if !sameRepo {
			label = slug + label
		}
		if strings.HasPrefix(frag, "issuecomment-") ||
			strings.HasPrefix(frag, "discussion_r") ||
			strings.HasPrefix(frag, "pullrequestreview-") {
			label += " (comment)"
		}
		return label, true

	case "commit":
		sha := parts[3]
		if len(sha) < 7 || len(sha) > 64 || !isHexString(sha) {
			return "", false
		}
		if sameRepo {
			return shortSHA(sha), true
		}
		return slug + "@" + shortSHA(sha), true

	case "compare":
		spec := parts[3]
		if !strings.Contains(spec, "...") || spec == "..." {
			return "", false
		}
		if sameRepo {
			return spec, true
		}
		return slug + "@" + spec, true
	}
	return "", false
}

func isHexString(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

type autolinkMatch struct {
	start, end int
	label      string
	url        string
}

// Matches cross-repo issues (owner/repo#123), local issues (#123, GH-123),
// and user mentions (@user, excluding @scope/pkg).
var autolinkRe = regexp.MustCompile(
	`(?:^|[^\w/.-])(?:([A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[\w.-]+)#([1-9]\d*)|(?:#|[Gg][Hh]-)([1-9]\d*)|@([A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?))`,
)

func findAutolinks(repo github.Repo, s string) []autolinkMatch {
	var out []autolinkMatch
	for _, loc := range autolinkRe.FindAllStringSubmatchIndex(s, -1) {
		var start, end int
		var label, url string

		switch {
		case loc[2] >= 0: // owner/repo#num
			start, end = loc[2], loc[5]
			slug := s[loc[2]:loc[3]]
			num, _ := strconv.Atoi(s[loc[4]:loc[5]])
			if strings.HasSuffix(strings.ToLower(slug), ".git") {
				continue
			}
			owner, name, _ := strings.Cut(slug, "/")
			target := github.Repo{Host: repo.Host, Owner: owner, Name: name}
			label = s[start:end]
			if strings.EqualFold(slug, repo.NameWithOwner()) {
				label = "#" + s[loc[4]:loc[5]]
			}
			url = target.IssueURL(num)

		case loc[6] >= 0: // #num or GH-num
			end = loc[7]
			if loc[6] >= 1 && s[loc[6]-1] == '#' {
				start = loc[6] - 1
			} else {
				start = loc[6] - 3
			}
			if end < len(s) && isWordChar(s[end]) {
				continue
			}
			num, _ := strconv.Atoi(s[loc[6]:loc[7]])
			label = s[start:end]
			url = repo.IssueURL(num)

		case loc[8] >= 0: // @user
			start = loc[8] - 1
			end = loc[9]
			// Skip @scope/pkg, emails, or tokens followed by word/slash/hyphen.
			if end < len(s) && (s[end] == '/' || s[end] == '-' || isWordChar(s[end])) {
				continue
			}
			if start > 0 && s[start-1] == '@' {
				continue
			}
			login := s[loc[8]:loc[9]]
			label = "@" + login
			url = repo.UserURL(login)
		}
		out = append(out, autolinkMatch{start: start, end: end, label: label, url: url})
	}
	return out
}

func isWordChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}
