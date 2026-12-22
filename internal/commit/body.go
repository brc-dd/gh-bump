package commit

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/brc-dd/gh-bump/internal/version"
)

type parsedBody struct {
	breaking   []string
	releaseAs  string
	references []Reference
	mentions   []Reference
}

// parseBody extracts breaking notes, Release-As overrides, closing references,
// and mentions while ignoring fenced code blocks and HTML comments.
func parseBody(lines []string) parsedBody {
	hidden := maskLines(lines)

	var (
		notes   [][]string
		current = -1
		relAs   string
		visible strings.Builder
	)

	for i, line := range lines {
		if !hidden[i] {
			clean := stripHTMLComments(line)
			visible.WriteString(clean)
			visible.WriteByte('\n')

			if note, ok := breakingFooter(clean); ok {
				notes = append(notes, []string{strings.TrimLeftFunc(note, unicode.IsSpace)})
				current = len(notes) - 1
				continue
			}
			if v, ok := releaseAsFooter(clean); ok {
				relAs = v
				current = -1
				continue
			}
			if otherFooter(clean) || squashedCommitLine(clean) {
				current = -1
				continue
			}
		}
		if current >= 0 {
			notes[current] = append(notes[current], line)
		}
	}

	breaking := make([]string, len(notes))
	for i, note := range notes {
		breaking[i] = strings.Trim(strings.Join(note, "\n"), "\n")
	}

	text := visible.String()
	return parsedBody{
		breaking:   breaking,
		releaseAs:  relAs,
		references: scanReferences(text, closingRe, refItemRe),
		mentions:   scanReferences(text, mentionRe, mentionItemRe),
	}
}

// maskLines marks lines that lie inside fenced code blocks or multi-line HTML comments.
func maskLines(lines []string) []bool {
	hidden := make([]bool, len(lines))
	var (
		fenceChar byte
		fenceLen  int
		inComment bool
	)

	for i, line := range lines {
		if fenceLen > 0 {
			hidden[i] = true
			trimmed := strings.TrimLeft(line, " \t")
			if closesFence(trimmed, fenceChar, fenceLen) {
				fenceChar, fenceLen = 0, 0
			}
			continue
		}
		if inComment {
			hidden[i] = true
			if strings.Contains(line, "-->") {
				inComment = false
			}
			continue
		}

		// A breaking footer may open a fenced block on the same line.
		check := line
		if note, ok := breakingFooter(line); ok {
			check = strings.TrimLeftFunc(note, unicode.IsSpace)
		}
		if ch, n := opensFence(strings.TrimLeft(check, " \t")); n > 0 {
			fenceChar, fenceLen = ch, n
			// Only hide the opening line itself if it wasn't a breaking footer.
			if check == line {
				hidden[i] = true
			}
			continue
		}
		if start := strings.Index(line, "<!--"); start >= 0 && !strings.Contains(line[start+4:], "-->") {
			inComment = true
			if strings.TrimSpace(line[:start]) == "" {
				hidden[i] = true
			}
		}
	}
	return hidden
}

func opensFence(s string) (byte, int) {
	if len(s) < 3 || (s[0] != '`' && s[0] != '~') {
		return 0, 0
	}
	ch := s[0]
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	if n < 3 || (ch == '`' && strings.IndexByte(s[n:], '`') >= 0) {
		return 0, 0
	}
	return ch, n
}

func closesFence(s string, ch byte, minLen int) bool {
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	return n >= minLen && strings.Trim(s[n:], " \t") == ""
}

var inlineCommentRe = regexp.MustCompile(`<!--[\s\S]*?-->`)

func stripHTMLComments(s string) string {
	if !strings.Contains(s, "<!--") {
		return s
	}
	return inlineCommentRe.ReplaceAllString(s, "")
}

func breakingFooter(line string) (string, bool) {
	if strings.HasPrefix(line, "* ") || strings.HasPrefix(line, "- ") {
		line = line[2:]
	}
	for _, token := range []string{"BREAKING CHANGE:", "BREAKING-CHANGE:"} {
		if rest, ok := strings.CutPrefix(line, token); ok {
			return rest, true
		}
	}
	return "", false
}

func releaseAsFooter(line string) (string, bool) {
	const prefix = "release-as:"
	if !hasPrefixFold(line, prefix) {
		return "", false
	}
	raw := strings.TrimSpace(line[len(prefix):])
	raw = strings.TrimPrefix(raw, "v")
	v, err := version.Parse(raw)
	if err != nil {
		return "", false
	}
	return v.String(), true
}

func otherFooter(line string) bool {
	if line == "" || !isLetter(line[0]) {
		return false
	}
	i := 1
	for i < len(line) && (isWordByte(line[i]) || line[i] == '-') {
		i++
	}
	rest := line[i:]
	return len(rest) > 2 && (strings.HasPrefix(rest, ": ") || strings.HasPrefix(rest, " #"))
}

var squashedTypes = map[string]bool{
	"build": true, "chore": true, "ci": true, "docs": true, "feat": true,
	"feature": true, "fix": true, "perf": true, "refactor": true,
	"revert": true, "style": true, "test": true,
}

func squashedCommitLine(line string) bool {
	rest, ok := strings.CutPrefix(line, "* ")
	if !ok {
		return false
	}
	h, ok := parseHeader(rest)
	return ok && squashedTypes[h.typ]
}

const (
	issuePrefix = `https://github\.com/([\w.-]+/[\w.-]+)/(?:issues|pull)/|([\w.-]+/[\w.-]+)?#`
	refItem     = `(?:` + issuePrefix + `)(\d+)\b`
	mentionItem = `(?:` + issuePrefix + `|gh-)(\d+)\b|` +
		`(?:https://github\.com/([\w.-]+/[\w.-]+)/commit/|([\w.-]+/[\w.-]+)@)?([0-9a-f]{7,64})\b`
)

var (
	refItemRe     = regexp.MustCompile(refItem)
	mentionItemRe = regexp.MustCompile(mentionItem)
	closingRe     = keywordListRe(`close[sd]?|fix(?:e[sd])?|resolve[sd]?`, refItem)
	mentionRe     = keywordListRe(
		`refs?|references?|see(?:[ \t]+also)?|related(?:[ \t]+to)?|relates[ \t]+to|part[ \t]+of|x-?ref|cross-ref(?:erence)?`,
		mentionItem,
	)
)

func keywordListRe(keywords, item string) *regexp.Regexp {
	items := `(?:` + item + `)`
	return regexp.MustCompile(`(?:^|[^\w./-])(?:` + keywords + `):?[ \t]+(` +
		items + `(?:(?:[ \t]*,[ \t]*|[ \t]+)(?:and[ \t]+)?` + items + `)*)`)
}

func scanReferences(text string, listRe, itemRe *regexp.Regexp) []Reference {
	lower := lowerASCIIString(text)
	var refs []Reference
	for _, loc := range listRe.FindAllStringSubmatchIndex(lower, -1) {
		start, end := loc[2], loc[3]
		for _, m := range itemRe.FindAllStringSubmatchIndex(lower[start:end], -1) {
			group := func(i int) (string, bool) {
				if 2*i >= len(m) || m[2*i] < 0 {
					return "", false
				}
				return text[start+m[2*i] : start+m[2*i+1]], true
			}
			var ref Reference
			if sha, ok := group(6); ok {
				ref.SHA = strings.ToLower(sha)
				ref.Repo = firstNonEmpty(group, 4, 5)
			} else {
				digits, _ := group(3)
				n, err := strconv.Atoi(digits)
				if err != nil || n == 0 {
					continue
				}
				ref.Number = n
				ref.Repo = firstNonEmpty(group, 1, 2)
			}
			refs = append(refs, ref)
		}
	}
	return UniqueReferences(refs)
}

func firstNonEmpty(group func(int) (string, bool), idxs ...int) string {
	for _, i := range idxs {
		if s, ok := group(i); ok {
			return s
		}
	}
	return ""
}

// UniqueReferences deduplicates refs while preserving order.
func UniqueReferences(refs []Reference) []Reference {
	if len(refs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(refs))
	var out []Reference
	for _, r := range refs {
		var key string
		if r.SHA != "" {
			key = strings.ToLower(r.Repo + "@" + r.SHA)
		} else {
			key = strings.ToLower(r.Repo) + "#" + strconv.Itoa(r.Number)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

func lowerASCIIString(s string) string {
	b := []byte(s)
	for i, c := range b {
		b[i] = lowerASCII(c)
	}
	return string(b)
}
