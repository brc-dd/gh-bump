// Package versionfile locates and replaces version strings in package manifests
// and custom files by splicing only the version byte ranges, preserving
// formatting, comments, key order, and line endings.
package versionfile

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

// Spec identifies a file and where its version lives.
type Spec struct {
	// Path is the file path relative to the package directory, using forward slashes.
	Path string
	// Key is a dot-separated key path in a JSON/JSONC, TOML, or YAML file
	// (e.g. "version", "package.version", or `packages."".version`).
	Key string
	// Pattern is a regular expression containing a named (?P<version>...) group.
	Pattern string
	// Annotation updates SemVer values on lines containing an x-gh-bump-version
	// or x-release-please-version marker.
	Annotation bool
}

// Span is the byte range content[Start:End] of a version string (excluding quotes).
type Span struct {
	Start int
	End   int
}

type noVersionError struct{ msg string }

func (e *noVersionError) Error() string { return e.msg }

func noVersion(format string, args ...any) error {
	return &noVersionError{msg: fmt.Sprintf(format, args...)}
}

// Locate finds all version byte spans in content for spec, ordered by offset.
func Locate(spec Spec, content []byte) ([]Span, error) {
	if !utf8.Valid(content) {
		return nil, fmt.Errorf("%s: not valid UTF-8", spec.Path)
	}
	var set int
	if spec.Key != "" {
		set++
	}
	if spec.Pattern != "" {
		set++
	}
	if spec.Annotation {
		set++
	}
	if set > 1 {
		return nil, fmt.Errorf("%s: set at most one of key, pattern, or annotation", spec.Path)
	}

	switch {
	case spec.Pattern != "":
		return locatePattern(spec.Path, spec.Pattern, content)
	case spec.Annotation:
		return locateAnnotation(spec.Path, content)
	case spec.Key != "":
		segs, err := parseKeyPath(spec.Key)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid key %q: %w", spec.Path, spec.Key, err)
		}
		return locateKey(spec.Path, content, segs)
	default:
		return locateKnown(spec.Path, content)
	}
}

// Read returns the version string recorded in content, failing if multiple
// locations disagree.
func Read(spec Spec, content []byte) (string, error) {
	spans, err := Locate(spec, content)
	if err != nil {
		return "", err
	}
	return uniformValue(spec.Path, content, spans)
}

// Replace splices ver into every located span of content and verifies the
// result parses back to the exact same spans.
func Replace(spec Spec, content []byte, ver string) ([]byte, error) {
	spans, err := Locate(spec, content)
	if err != nil {
		return nil, err
	}
	if _, err := uniformValue(spec.Path, content, spans); err != nil {
		return nil, err
	}
	if err := checkVersionValue(ver); err != nil {
		return nil, fmt.Errorf("%s: cannot write version %q: %w", spec.Path, ver, err)
	}

	out := make([]byte, 0, len(content)+len(spans)*len(ver))
	want := make([]Span, len(spans))
	pos := 0
	for i, sp := range spans {
		out = append(out, content[pos:sp.Start]...)
		want[i].Start = len(out)
		out = append(out, ver...)
		want[i].End = len(out)
		pos = sp.End
	}
	out = append(out, content[pos:]...)

	// Round-trip check ensures the replacement didn't alter file structure or stop matching.
	got, err := Locate(spec, out)
	if err != nil {
		return nil, fmt.Errorf("%s: writing version %q would break file: %w", spec.Path, ver, err)
	}
	if !slices.Equal(got, want) {
		return nil, fmt.Errorf("%s: version %q did not round-trip at expected locations", spec.Path, ver)
	}
	return out, nil
}

// Detect finds known version files in the root of dir that carry a version of
// their own, sorted by path.
func Detect(dir fs.FS) ([]Spec, error) {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	var specs []Spec
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !isKnown(name) {
			continue
		}
		content, err := fs.ReadFile(dir, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if _, err := Locate(Spec{Path: name}, content); err != nil {
			if _, ok := errors.AsType[*noVersionError](err); ok {
				continue
			}
			return nil, err
		}
		found[name] = true
		specs = append(specs, Spec{Path: name})
	}
	specs = slices.DeleteFunc(specs, func(s Spec) bool {
		manifest, isLock := lockManifest(s.Path)
		return isLock && !found[manifest]
	})
	slices.SortFunc(specs, func(a, b Spec) int { return strings.Compare(a.Path, b.Path) })
	return specs, nil
}

func uniformValue(file string, content []byte, spans []Span) (string, error) {
	first := string(content[spans[0].Start:spans[0].End])
	for _, sp := range spans[1:] {
		val := string(content[sp.Start:sp.End])
		if val != first {
			return "", fmt.Errorf("%s: inconsistent versions %q (line %d) and %q (line %d)",
				file, first, lineOf(content, spans[0].Start), val, lineOf(content, sp.Start))
		}
	}
	return first, nil
}

func checkVersionValue(v string) error {
	if v == "" {
		return errors.New("version is empty")
	}
	if !utf8.ValidString(v) {
		return errors.New("version is not valid UTF-8")
	}
	if strings.TrimSpace(v) != v {
		return errors.New("version has leading or trailing whitespace")
	}
	for _, r := range v {
		switch {
		case r == '"' || r == '\'' || r == '`' || r == '\\':
			return fmt.Errorf("version contains forbidden character %q", r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0xfeff:
			return errors.New("version contains control character")
		}
	}
	return nil
}

func locateKey(file string, content []byte, segs []string) ([]Span, error) {
	base := path.Base(file)
	switch {
	case base == "Cargo.lock" || base == "uv.lock" || base == "poetry.lock":
		return locateTOMLKey(file, content, segs)
	}
	switch strings.ToLower(path.Ext(base)) {
	case ".json", ".jsonc":
		return locateJSONKey(file, content, segs)
	case ".toml":
		return locateTOMLKey(file, content, segs)
	case ".yaml", ".yml":
		return locateYAMLKey(file, content, segs)
	default:
		return nil, fmt.Errorf("%s: key lookup only supports JSON, TOML, and YAML files; use pattern or annotation", file)
	}
}

func parseKeyPath(key string) ([]string, error) {
	var segs []string
	for i := 0; ; {
		var seg string
		if i < len(key) && key[i] == '"' {
			end := strings.IndexByte(key[i+1:], '"')
			if end < 0 {
				return nil, errors.New("unterminated quoted segment")
			}
			seg = key[i+1 : i+1+end]
			i += end + 2
		} else {
			end := strings.IndexAny(key[i:], `."`)
			if end < 0 {
				end = len(key) - i
			}
			seg = key[i : i+end]
			if seg == "" {
				return nil, errors.New(`empty segment; quote as "" for an empty key`)
			}
			i += end
		}
		segs = append(segs, seg)
		if i == len(key) {
			return segs, nil
		}
		if key[i] != '.' {
			return nil, errors.New("expected '.' after quoted segment")
		}
		i++
		if i == len(key) {
			return nil, errors.New("trailing dot")
		}
	}
}

func lineOf(content []byte, offset int) int {
	return 1 + bytes.Count(content[:min(offset, len(content))], []byte("\n"))
}

func skipBOM(content []byte) int {
	if bytes.HasPrefix(content, []byte("\xef\xbb\xbf")) {
		return 3
	}
	return 0
}
