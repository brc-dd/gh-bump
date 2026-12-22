// Package version implements strict SemVer 2.0.0 parsing, release tag mapping,
// version bumping, and release channel calculation.
package version

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
)

// Version is a Semantic Versioning 2.0.0 version. The zero value is 0.0.0.
type Version struct {
	Major uint64
	Minor uint64
	Patch uint64
	Pre   string // pre-release identifiers without leading "-"
	Build string // build metadata without leading "+"
}

// Parse parses a strict SemVer 2.0.0 string without a leading "v".
func Parse(s string) (Version, error) {
	var v Version
	rest := s

	if core, build, ok := strings.Cut(rest, "+"); ok {
		if !validIdentifiers(build, false) {
			return Version{}, fmt.Errorf("invalid version %q: bad build metadata", s)
		}
		v.Build, rest = build, core
	}
	if core, pre, ok := strings.Cut(rest, "-"); ok {
		if !validIdentifiers(pre, true) {
			return Version{}, fmt.Errorf("invalid version %q: bad pre-release", s)
		}
		v.Pre, rest = pre, core
	}

	parts := strings.Split(rest, ".")
	if len(parts) != 3 {
		return Version{}, fmt.Errorf("invalid version %q: want MAJOR.MINOR.PATCH", s)
	}
	for i, dst := range []*uint64{&v.Major, &v.Minor, &v.Patch} {
		n, ok := parseUint(parts[i])
		if !ok {
			return Version{}, fmt.Errorf("invalid version %q: invalid number %q", s, parts[i])
		}
		*dst = n
	}
	return v, nil
}

// MustParse parses s or panics.
func MustParse(s string) Version {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

func (v Version) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		b.WriteByte('-')
		b.WriteString(v.Pre)
	}
	if v.Build != "" {
		b.WriteByte('+')
		b.WriteString(v.Build)
	}
	return b.String()
}

// IsPrerelease reports whether v has a pre-release suffix.
func (v Version) IsPrerelease() bool { return v.Pre != "" }

// Core returns v without pre-release or build metadata.
func (v Version) Core() Version {
	return Version{Major: v.Major, Minor: v.Minor, Patch: v.Patch}
}

// Compare orders versions by SemVer 2.0.0 precedence, ignoring build metadata.
func (v Version) Compare(o Version) int {
	if c := cmp.Or(
		cmp.Compare(v.Major, o.Major),
		cmp.Compare(v.Minor, o.Minor),
		cmp.Compare(v.Patch, o.Patch),
	); c != 0 {
		return c
	}
	return comparePre(v.Pre, o.Pre)
}

func comparePre(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(as), len(bs)) {
		if c := compareIdent(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(as), len(bs))
}

func compareIdent(a, b string) int {
	an, aNum := parseUint(a)
	bn, bNum := parseUint(b)
	switch {
	case aNum && bNum:
		return cmp.Compare(an, bn)
	case aNum:
		return -1
	case bNum:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

func parseUint(s string) (uint64, bool) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func validIdentifiers(s string, prerelease bool) bool {
	for id := range strings.SplitSeq(s, ".") {
		if id == "" {
			return false
		}
		digitsOnly := true
		for i := range len(id) {
			c := id[i]
			switch {
			case c >= '0' && c <= '9':
			case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-':
				digitsOnly = false
			default:
				return false
			}
		}
		if prerelease && digitsOnly && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}
