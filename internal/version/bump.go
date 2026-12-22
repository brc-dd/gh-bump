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

// ParseLevel parses "", "patch", "minor", or "major".
func ParseLevel(s string) (Level, error) {
	switch s {
	case "":
		return None, nil
	case "patch":
		return Patch, nil
	case "minor":
		return Minor, nil
	case "major":
		return Major, nil
	default:
		return None, fmt.Errorf("unknown bump %q: want patch, minor, or major", s)
	}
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

// NextPrerelease returns target-<id>.0, or one past the highest target-<id>.N
// among existing versions.
func NextPrerelease(target Version, id string, existing []Version) Version {
	next := target.Core()
	var num uint64
	for _, v := range existing {
		if v.Core() != next {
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
	next.Pre = id + "." + strconv.FormatUint(num, 10)
	return next
}
