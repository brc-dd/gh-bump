// Package commit parses Conventional Commits messages, git reverts/reapplies,
// breaking change footers, Release-As overrides, and issue/commit references.
package commit

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Commit is a parsed conventional commit message.
type Commit struct {
	Header     string      `json:"header"`
	Type       string      `json:"type"`
	Scope      string      `json:"scope,omitempty"`
	Subject    string      `json:"subject"`
	PR         int         `json:"pr,omitempty"`
	Breaking   []string    `json:"breaking,omitempty"`
	ReleaseAs  string      `json:"release_as,omitempty"`
	References []Reference `json:"references,omitempty"`
	Mentions   []Reference `json:"mentions,omitempty"`
	Reverts    *Revert     `json:"reverts,omitempty"`
}

// IsBreaking reports whether the commit has at least one breaking change note.
func (c Commit) IsBreaking() bool { return len(c.Breaking) > 0 }

// Reference points to an issue/PR (Number) or a commit (SHA), optionally in another repo.
type Reference struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	SHA    string `json:"sha,omitempty"`
}

// Revert identifies the commit undone by a revert or reapply commit.
type Revert struct {
	Header string `json:"header"`
	SHA    string `json:"sha,omitempty"`
}

var headerRe = regexp.MustCompile(`^(\w+)(?:\(([^()]*)\))?(!)?: (.+)$`)

// Parse parses a raw commit message. It returns false for non-conventional commits.
func Parse(message string) (Commit, bool) {
	lines := normalize(message)
	header, bodyLines := lines[0], lines[1:]
	if header == "" {
		return Commit{}, false
	}

	title, pr := SplitPRSuffix(header)
	sha := revertedSHA(bodyLines)

	if reverted, ok := matchRevert(title, sha); ok {
		if strings.TrimSpace(stripPRSuffix(reverted)) == "" {
			return Commit{}, false
		}
		return parseRevert(header, reverted, pr, sha, bodyLines), true
	}

	reapplied, isReapply := matchReapply(title)
	if isReapply && strings.TrimSpace(stripPRSuffix(reapplied)) == "" {
		return Commit{}, false
	}

	inner := title
	if isReapply {
		inner = stripPRSuffix(reapplied)
	}
	parsed, ok := parseHeader(inner)
	if !ok {
		if !isReapply {
			return Commit{}, false
		}
		parsed = parsedHeader{typ: "reapply", subject: strings.TrimSpace(inner)}
	}

	body := parseBody(bodyLines)
	c := Commit{
		Header:     header,
		Type:       parsed.typ,
		Scope:      parsed.scope,
		Subject:    parsed.subject,
		ReleaseAs:  body.releaseAs,
		References: body.references,
		Mentions:   body.mentions,
	}

	if isReapply {
		c.Breaking = nonEmpty(body.breaking)
		c.Reverts = &Revert{Header: `Revert "` + reapplied + `"`, SHA: sha}
	} else {
		c.PR = pr
		for _, note := range body.breaking {
			if note == "" {
				note = parsed.subject
			}
			c.Breaking = append(c.Breaking, note)
		}
	}
	if len(c.Breaking) == 0 && parsed.bang {
		c.Breaking = []string{parsed.subject}
	}
	return c, true
}

// Header returns the normalized first non-blank line of a commit message.
func Header(message string) string {
	return normalize(message)[0]
}

// SplitPRSuffix removes a trailing " (#123)" suffix from header.
func SplitPRSuffix(header string) (title string, pr int) {
	if !strings.HasSuffix(header, ")") {
		return header, 0
	}
	end := len(header) - 1
	start := end
	for start > 0 && isDigit(header[start-1]) {
		start--
	}
	if start == end || header[start] == '0' || !strings.HasSuffix(header[:start], " (#") {
		return header, 0
	}
	n, err := strconv.Atoi(header[start:end])
	if err != nil {
		return header, 0
	}
	return header[:start-len(" (#")], n
}

func stripPRSuffix(header string) string {
	title, _ := SplitPRSuffix(header)
	return title
}

type parsedHeader struct {
	typ, scope, subject string
	bang                bool
}

func parseHeader(title string) (parsedHeader, bool) {
	m := headerRe.FindStringSubmatch(title)
	if m == nil {
		return parsedHeader{}, false
	}
	h := parsedHeader{
		typ:     strings.ToLower(m[1]),
		scope:   strings.TrimSpace(m[2]),
		subject: strings.TrimSpace(m[4]),
		bang:    m[3] == "!",
	}
	if h.subject == "" {
		return parsedHeader{}, false
	}
	if h.scope == "*" {
		h.scope = ""
	}
	return h, true
}

func parseRevert(header, reverted string, pr int, sha string, bodyLines []string) Commit {
	innerTitle := stripPRSuffix(reverted)
	body := parseBody(bodyLines)
	c := Commit{
		Header:     header,
		Type:       "revert",
		PR:         pr,
		Breaking:   nonEmpty(body.breaking),
		ReleaseAs:  body.releaseAs,
		References: body.references,
		Mentions:   body.mentions,
		Reverts:    &Revert{Header: reverted, SHA: sha},
	}
	if inner, ok := parseHeader(innerTitle); ok {
		c.Scope, c.Subject = inner.scope, inner.subject
	} else {
		c.Subject = strings.TrimSpace(innerTitle)
	}
	return c
}

func matchRevert(title, sha string) (string, bool) {
	// Git default: `Revert "<header>"`
	if hasPrefixFold(title, `revert "`) && len(title) >= len(`revert "`)+2 && strings.HasSuffix(title, `"`) {
		return title[len(`revert "`) : len(title)-1], true
	}
	// Conventional revert: `revert: <header>` (when <header> is conventional or body has a reverted SHA).
	if hasPrefixFold(title, "revert: ") && len(title) > len("revert: ") {
		rest := title[len("revert: "):]
		if len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"' {
			rest = rest[1 : len(rest)-1]
		}
		if _, ok := parseHeader(stripPRSuffix(rest)); ok || sha != "" {
			return rest, true
		}
	}
	return "", false
}

func matchReapply(title string) (string, bool) {
	const prefix = `reapply "`
	if !hasPrefixFold(title, prefix) {
		return "", false
	}
	rest := title[len(prefix):]
	if len(rest) >= 2 && strings.HasSuffix(rest, `"`) {
		return rest[:len(rest)-1], true
	}
	// Git keeps a trailing `" (#N)` from the reverted revert.
	if stripped, pr := SplitPRSuffix(rest); pr != 0 && len(stripped) >= 2 && strings.HasSuffix(stripped, `"`) {
		return stripped[:len(stripped)-1], true
	}
	return "", false
}

func revertedSHA(body []string) string {
	const prefix = "this reverts commit "
	for _, line := range body {
		if !hasPrefixFold(line, prefix) {
			continue
		}
		rest := line[len(prefix):]
		n := 0
		for n < len(rest) && isHex(rest[n]) {
			n++
		}
		if n >= 7 && n <= 64 && (n == len(rest) || !isWordByte(rest[n])) {
			return strings.ToLower(rest[:n])
		}
	}
	return ""
}

// normalize strips invisible control/bidi characters, normalizes line endings,
// trims leading/trailing blank lines, and trims trailing space on the header.
func normalize(message string) []string {
	s := strings.Map(func(r rune) rune {
		if isInvisible(r) {
			return -1
		}
		return r
	}, message)
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if strings.Trim(line, " \t") == "" {
			lines[i] = ""
		}
	}
	first, last := 0, len(lines)
	for first < last && lines[first] == "" {
		first++
	}
	for last > first && lines[last-1] == "" {
		last--
	}
	if first == last {
		return []string{""}
	}
	lines = lines[first:last]
	lines[0] = strings.TrimRightFunc(lines[0], unicode.IsSpace)
	return lines
}

func isInvisible(r rune) bool {
	switch {
	case r <= 0x08, r == 0x0b, r == 0x0c, 0x0e <= r && r <= 0x1f, 0x7f <= r && r <= 0x9f:
		return true
	case r == 0xad, r == 0x200b, r == 0x200c, r == 0x200e, r == 0x200f, r == 0xfeff:
		return true
	}
	return (0x2028 <= r && r <= 0x202e) || (0x2060 <= r && r <= 0x2064) || (0x2066 <= r && r <= 0x2069)
}

func nonEmpty(items []string) []string {
	var out []string
	for _, s := range items {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func hasPrefixFold(s, lowerPrefix string) bool {
	if len(s) < len(lowerPrefix) {
		return false
	}
	for i := range len(lowerPrefix) {
		if lowerASCII(s[i]) != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func isDigit(c byte) bool    { return '0' <= c && c <= '9' }
func isLetter(c byte) bool   { return 'a' <= lowerASCII(c) && lowerASCII(c) <= 'z' }
func isHex(c byte) bool      { return isDigit(c) || ('a' <= lowerASCII(c) && lowerASCII(c) <= 'f') }
func isWordByte(c byte) bool { return isDigit(c) || isLetter(c) || c == '_' }
