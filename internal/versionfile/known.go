package versionfile

import (
	"fmt"
	"path"
	"slices"
)

var knownNames = []string{
	"package.json", "package-lock.json", "npm-shrinkwrap.json",
	"jsr.json", "deno.json", "deno.jsonc", "composer.json",
	"Cargo.toml", "pyproject.toml", "pubspec.yaml", "Chart.yaml",
	"VERSION", "VERSION.txt", "version.txt",
}

func isKnown(name string) bool { return slices.Contains(knownNames, name) }

func lockManifest(name string) (string, bool) {
	switch name {
	case "package-lock.json", "npm-shrinkwrap.json":
		return "package.json", true
	default:
		return "", false
	}
}

func locateKnown(file string, content []byte) ([]Span, error) {
	switch path.Base(file) {
	case "package.json", "jsr.json", "deno.json", "deno.jsonc", "composer.json":
		return locateJSONKey(file, content, []string{"version"})
	case "package-lock.json", "npm-shrinkwrap.json":
		return locateNPMLock(file, content)
	case "Cargo.toml":
		return locateCargo(file, content)
	case "pyproject.toml":
		return locatePyproject(file, content)
	case "pubspec.yaml", "Chart.yaml":
		return locateYAMLKey(file, content, []string{"version"})
	case "VERSION", "VERSION.txt", "version.txt":
		return locatePlainVersion(file, content)
	default:
		return nil, fmt.Errorf("%s: unrecognized version file; specify key, pattern, or annotation", file)
	}
}

func locateNPMLock(file string, content []byte) ([]Span, error) {
	top, err := locateJSONKey(file, content, []string{"version"})
	if err != nil {
		return nil, err
	}
	root, err := locateJSONKey(file, content, []string{"packages", "", "version"})
	if err != nil {
		if _, ok := err.(*noVersionError); ok {
			return top, nil
		}
		return nil, err
	}
	spans := append(top, root...)
	slices.SortFunc(spans, func(a, b Span) int { return a.Start - b.Start })
	return spans, nil
}

func locateCargo(file string, content []byte) ([]Span, error) {
	hit, err := lookupTOML(file, content, []string{"package", "version"})
	if err != nil {
		return nil, err
	}
	if hit.found && hit.kind == "string" {
		sp, err := tomlStringSpan(file, content, []string{"package", "version"}, hit)
		if err != nil {
			return nil, err
		}
		return []Span{sp}, nil
	}
	ws, err := lookupTOML(file, content, []string{"workspace", "package", "version"})
	if err != nil {
		return nil, err
	}
	if ws.found {
		sp, err := tomlStringSpan(file, content, []string{"workspace", "package", "version"}, ws)
		if err != nil {
			return nil, err
		}
		return []Span{sp}, nil
	}
	if hit.found && (hit.kind == "table" || hit.kind == "inline table") {
		return nil, noVersion("%s: package inherits version from workspace", file)
	}
	if hit.found {
		return nil, fmt.Errorf("%s:%d: package.version is %s, not a string", file, lineOf(content, hit.span.Start), hit.kind)
	}
	return nil, noVersion("%s: no package.version or workspace.package.version key", file)
}

func locatePyproject(file string, content []byte) ([]Span, error) {
	dyn, err := lookupTOML(file, content, []string{"project", "dynamic"})
	if err != nil {
		return nil, err
	}
	isDynamic := dyn.found && dyn.kind == "array" && slices.Contains(dyn.strs, "version")

	candidates := [][]string{{"project", "version"}, {"tool", "poetry", "version"}}
	if isDynamic {
		candidates = candidates[1:]
	}
	for _, key := range candidates {
		hit, err := lookupTOML(file, content, key)
		if err != nil {
			return nil, err
		}
		if hit.found {
			sp, err := tomlStringSpan(file, content, key, hit)
			if err != nil {
				return nil, err
			}
			return []Span{sp}, nil
		}
	}
	if isDynamic {
		return nil, noVersion("%s: version is dynamic", file)
	}
	return nil, noVersion("%s: no project.version or tool.poetry.version key", file)
}
