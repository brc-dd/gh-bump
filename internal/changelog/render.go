package changelog

import (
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
	Repo        github.Repo `json:"-"`
	Version     string      `json:"version"`
	Tag         string      `json:"tag"`
	PreviousTag string      `json:"previous_tag,omitempty"`
	Date        time.Time   `json:"date"`
	Entries     []Entry     `json:"entries"`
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
	if note == e.Subject {
		var b strings.Builder
		if e.Scope != "" {
			b.WriteString("**" + escapeInline(e.Scope+":") + "** ")
		}
		b.WriteString(renderSubject(repo, e.Subject, e.PR, nil))
		return renderedItem{lines: []string{b.String()}}
	}

	rewritten := autolinkMarkdown(repo, note, false, nil)
	lines := strings.Split(strings.Trim(rewritten, "\n"), "\n")
	if e.Scope != "" {
		scope := "**" + escapeInline(e.Scope+":") + "**"
		if len(lines) > 0 && !startsBlock(lines[0]) {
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
	line := autolinkMarkdown(repo, single, true, linked)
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

func startsBlock(line string) bool {
	trimmed := strings.TrimLeft(line, " \t")
	for _, p := range []string{"#", ">", "- ", "* ", "+ ", "```", "~~~"} {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

// autolinkMarkdown rewrites GitHub issue references (#123, GH-123, owner/repo#123)
// and @mentions inside markdown text nodes while skipping code blocks, code spans,
// links, and images. When escapeHTML is true, raw HTML tags are escaped as text.
func autolinkMarkdown(repo github.Repo, input string, escapeHTML bool, linked map[string]bool) string {
	if input == "" {
		return ""
	}
	src := []byte(input)
	doc := mdParser.Parse(text.NewReader(src))

	type spanEdit struct {
		start, end int
		replace    string
	}
	var edits []spanEdit

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.CodeSpan, *ast.CodeBlock, *ast.FencedCodeBlock, *ast.Image:
			return ast.WalkSkipChildren, nil
		case *ast.Link:
			if linked != nil {
				linked[strings.ToLower(string(v.Destination))] = true
			}
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			if linked != nil {
				linked[strings.ToLower(string(v.URL(src)))] = true
			}
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			if escapeHTML {
				segs := v.Segments
				for i := range segs.Len() {
					seg := segs.At(i)
					raw := string(seg.Value(src))
					escaped := strings.NewReplacer("<", `\<`, ">", `\>`).Replace(raw)
					edits = append(edits, spanEdit{seg.Start, seg.Stop, escaped})
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			seg := v.Segment
			chunk := string(seg.Value(src))
			for _, m := range findAutolinks(repo, chunk) {
				if linked != nil {
					linked[strings.ToLower(m.url)] = true
				}
				edits = append(edits, spanEdit{
					start:   seg.Start + m.start,
					end:     seg.Start + m.end,
					replace: "[" + m.label + "](" + m.url + ")",
				})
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
		b.Write(src[pos:e.start])
		b.WriteString(e.replace)
		pos = e.end
	}
	b.Write(src[pos:])
	return b.String()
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
		// Find the actual start of the matched token (skipping the leading boundary char).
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
			// Token starts at '#' or 'G'/'g' right before digits.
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
