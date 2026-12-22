package version

import (
	"strconv"
	"strings"
)

// IsLatest reports whether v is the newest stable release among released.
func IsLatest(v Version, released []Version) bool {
	if v.IsPrerelease() {
		return false
	}
	higher, _ := higherStable(v, released)
	return !higher
}

// Channel returns the distribution channel (e.g. npm dist-tag) for v given all
// released versions of the package across branches:
//   - "latest" (or "<pre-id>" for a pre-release) when no higher stable exists,
//   - "<base>-<major>" when a higher major exists,
//   - "<base>-<major>.<minor>" when a higher version in the same major exists.
func Channel(v Version, released []Version) string {
	base := channelBase(v)
	higher, higherInMajor := higherStable(v, released)
	switch {
	case !higher:
		return base
	case !higherInMajor:
		return base + "-" + strconv.FormatUint(v.Major, 10)
	default:
		return base + "-" + strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10)
	}
}

func channelBase(v Version) string {
	if !v.IsPrerelease() {
		return "latest"
	}
	first, _, _ := strings.Cut(v.Pre, ".")
	if first == "" || isAllDigits(first) {
		return "prerelease"
	}
	return first
}

func isAllDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func higherStable(v Version, released []Version) (higher, sameMajor bool) {
	for _, r := range released {
		if r.IsPrerelease() || r.Compare(v) <= 0 {
			continue
		}
		higher = true
		if r.Major == v.Major {
			return true, true
		}
	}
	return higher, false
}
