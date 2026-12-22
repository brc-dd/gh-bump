package version

import (
	"fmt"
	"strconv"
	"strings"
)

// Level is the magnitude of a version increment, ordered so levels combine with max.
type Level int

const (
	None Level = iota
	Patch
	Minor
	Major
)

func (l Level) String() string {
	switch l {
	case Patch:
		return "patch"
	case Minor:
		return "minor"
	case Major:
		return "major"
	default:
		return "none"
	}
}

// Bump describes an explicit --bump override: a release level, a pre-release
// increment (prepatch, preminor, premajor, prerelease), or an exact version.
type Bump struct {
	Level      Level
	Prerelease bool
	Exact      *Version
}

// IsSet reports whether b requests an explicit override.
func (b Bump) IsSet() bool {
	return b.Level != None || b.Prerelease || b.Exact != nil
}

func (b Bump) String() string {
	switch {
	case b.Exact != nil:
		return b.Exact.String()
	case b.Prerelease && b.Level != None:
		return "pre" + b.Level.String()
	case b.Prerelease:
		return "prerelease"
	case b.Level != None:
		return b.Level.String()
	default:
		return ""
	}
}

// ParseBump parses "", a bump keyword (patch, minor, major, prepatch, preminor,
// premajor, prerelease), or an explicit SemVer 2.0.0 version (with optional "v").
func ParseBump(s string) (Bump, error) {
	switch s {
	case "":
		return Bump{}, nil
	case "patch":
		return Bump{Level: Patch}, nil
	case "minor":
		return Bump{Level: Minor}, nil
	case "major":
		return Bump{Level: Major}, nil
	case "prepatch":
		return Bump{Level: Patch, Prerelease: true}, nil
	case "preminor":
		return Bump{Level: Minor, Prerelease: true}, nil
	case "premajor":
		return Bump{Level: Major, Prerelease: true}, nil
	case "prerelease":
		return Bump{Prerelease: true}, nil
	}
	v, err := Parse(strings.TrimPrefix(s, "v"))
	if err == nil && v.Build == "" {
		return Bump{Exact: &v}, nil
	}
	return Bump{}, fmt.Errorf("unknown bump %q: want patch, minor, major, prepatch, preminor, premajor, prerelease, or a semantic version", s)
}

// LevelFor returns the increment warranted by a user-facing commit.
func LevelFor(commitType string, breaking bool) Level {
	switch {
	case breaking:
		return Major
	case commitType == "feat" || commitType == "feature":
		return Minor
	default:
		return Patch
	}
}

// Initial is the default version for a package's first release.
var Initial = Version{Minor: 1}

// Rules controls pre-1.0.0 bump semantics. The zero value bumps minor for
// breaking changes and minor for features.
type Rules struct {
	PreMajorBreaking Level
	PreMajorFeature  Level
}

// Next applies level to current, dropping pre-release and build metadata.
func (r Rules) Next(current Version, level Level) Version {
	next := current.Core()
	if next.Major == 0 {
		switch level {
		case Major:
			if r.PreMajorBreaking != None {
				level = r.PreMajorBreaking
			} else {
				level = Minor
			}
		case Minor:
			if r.PreMajorFeature != None {
				level = r.PreMajorFeature
			}
		}
	}
	switch level {
	case Major:
		next.Major, next.Minor, next.Patch = next.Major+1, 0, 0
	case Minor:
		next.Minor, next.Patch = next.Minor+1, 0
	case Patch:
		next.Patch++
	}
	return next
}

// NextPrerelease returns target-<id>.0 (or target-0 when id is empty), or one
// past the highest matching pre-release among existing versions.
func NextPrerelease(target Version, id string, existing []Version) Version {
	next := target.Core()
	var num uint64
	for _, v := range existing {
		if v.Core() != next {
			continue
		}
		if id == "" {
			if n, ok := parseUint(v.Pre); ok && n >= num {
				num = n + 1
			}
			continue
		}
		label, rest, ok := strings.Cut(v.Pre, ".")
		if !ok || label != id {
			continue
		}
		if n, err := strconv.ParseUint(rest, 10, 64); err == nil && n >= num {
			num = n + 1
		}
	}
	if id == "" {
		next.Pre = strconv.FormatUint(num, 10)
	} else {
		next.Pre = id + "." + strconv.FormatUint(num, 10)
	}
	return next
}

// PrereleaseID returns the leading non-numeric identifier of a pre-release
// version (e.g. "rc" from "1.0.0-rc.2"), or "" for stable or numeric pre-releases.
func (v Version) PrereleaseID() string {
	if !v.IsPrerelease() {
		return ""
	}
	first, _, _ := strings.Cut(v.Pre, ".")
	if first == "" || isAllDigits(first) {
		return ""
	}
	return first
}
