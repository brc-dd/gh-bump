package version

import (
	"cmp"
	"regexp"
	"slices"
)

// DefaultPrefix is the tag prefix used when no existing tags establish one.
const DefaultPrefix = "v"

// Tag is a release tag split into its prefix and semantic version.
type Tag struct {
	Prefix  string
	Version Version
}

func (t Tag) String() string { return t.Prefix + t.Version.String() }

var versionStart = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`)

// ParseTag splits a tag at its first MAJOR.MINOR.PATCH. Tags that do not end
// in a valid SemVer 2.0.0 version (such as "v1" or "latest") return false.
func ParseTag(s string) (Tag, bool) {
	loc := versionStart.FindStringIndex(s)
	if loc == nil {
		return Tag{}, false
	}
	v, err := Parse(s[loc[0]:])
	if err != nil {
		return Tag{}, false
	}
	return Tag{Prefix: s[:loc[0]], Version: v}, true
}

// DetectPrefix infers "v" or "" from the highest matching tag in tags.
// Tags with other prefixes are ignored; DefaultPrefix is returned if none match.
func DetectPrefix(tags []string) string {
	var (
		best  Tag
		found bool
	)
	for _, s := range tags {
		t, ok := ParseTag(s)
		if !ok || (t.Prefix != "v" && t.Prefix != "") {
			continue
		}
		if !found || cmp.Or(t.Version.Compare(best.Version), cmp.Compare(t.Prefix, best.Prefix)) > 0 {
			best, found = t, true
		}
	}
	if !found {
		return DefaultPrefix
	}
	return best.Prefix
}

// LatestTag returns the highest-version tag matching prefix. If stableOnly is
// true, pre-releases are ignored. If below is non-nil, only strictly lower
// versions are considered.
func LatestTag(tags []string, prefix string, stableOnly bool, below *Version) (string, bool) {
	var (
		best    string
		bestTag Tag
		found   bool
	)
	for _, s := range tags {
		t, ok := ParseTag(s)
		if !ok || t.Prefix != prefix {
			continue
		}
		if stableOnly && t.Version.IsPrerelease() {
			continue
		}
		if below != nil && t.Version.Compare(*below) >= 0 {
			continue
		}
		if !found || cmp.Or(t.Version.Compare(bestTag.Version), cmp.Compare(s, best)) > 0 {
			best, bestTag, found = s, t, true
		}
	}
	return best, found
}

// TagsInRange returns all tags with prefix whose versions lie strictly between
// lower and upper (nil bounds are open), sorted oldest version first.
func TagsInRange(tags []string, prefix string, lower, upper *Version) []string {
	type item struct {
		raw string
		ver Version
	}
	var matched []item
	for _, s := range tags {
		t, ok := ParseTag(s)
		if !ok || t.Prefix != prefix {
			continue
		}
		if lower != nil && t.Version.Compare(*lower) <= 0 {
			continue
		}
		if upper != nil && t.Version.Compare(*upper) >= 0 {
			continue
		}
		matched = append(matched, item{s, t.Version})
	}
	slices.SortStableFunc(matched, func(a, b item) int { return a.ver.Compare(b.ver) })

	out := make([]string, len(matched))
	for i, m := range matched {
		out[i] = m.raw
	}
	return out
}
