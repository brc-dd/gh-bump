package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/brc-dd/gh-bump/internal/config"
)

func TestParseMonorepoAndGroups(t *testing.T) {
	raw := `
versioning:
  initial: 0.1.0
  pre_major:
    breaking: minor
    feature: patch
branches:
  next:
    prerelease: beta
  "release/*":
    prerelease: ""
extra_files:
  - path: README.md
    annotation: true
packages:
  packages/core: {}
  packages/cli:
    tag_prefix: cli-v
groups:
  - name: sdk
    mode: fixed
    packages: ["packages/*"]
`
	cfg, err := config.Parse([]byte(raw), ".github/bump.yml")
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}

	if got := cfg.Prerelease("next"); got != "beta" {
		t.Errorf("Prerelease(next) = %q, want beta", got)
	}
	if got := cfg.Prerelease("release/1.x"); got != "" {
		t.Errorf("Prerelease(release/1.x) = %q, want empty", got)
	}

	pkgs := cfg.ResolvePackages()
	if len(pkgs) != 2 {
		t.Fatalf("len(pkgs) = %d, want 2", len(pkgs))
	}
	if pkgs[0].Name != "cli" || *pkgs[0].TagPrefix != "cli-v" {
		t.Errorf("pkgs[0] = %+v", pkgs[0])
	}
	if pkgs[1].Name != "core" || *pkgs[1].TagPrefix != "core@" {
		t.Errorf("pkgs[1] = %+v", pkgs[1])
	}
	if len(pkgs[0].ExtraFiles) != 1 || !pkgs[0].ExtraFiles[0].Annotation {
		t.Errorf("extra_files not inherited: %+v", pkgs[0].ExtraFiles)
	}

	groups := cfg.ResolveGroups()
	if len(groups) != 1 || groups[0].Name != "sdk" || groups[0].Mode != config.GroupFixed {
		t.Fatalf("groups = %+v", groups)
	}
	if !slices.Equal(groups[0].Paths, []string{"packages/cli", "packages/core"}) {
		t.Errorf("group paths = %v", groups[0].Paths)
	}
}

func TestParseValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{"unknown key", "pakages: {}\n", `bump.yml:1: unknown key "pakages"`},
		{"bad initial version", "versioning:\n  initial: 1.0.0-rc.1\n", "versioning.initial"},
		{"bad group mode", "packages:\n  a: {}\n  b: {}\ngroups:\n  - name: g\n    mode: weird\n    packages: [a, b]\n", "must be fixed or linked"},
		{"duplicate group member", "packages:\n  a: {}\n  b: {}\ngroups:\n  - name: g1\n    packages: [a, b]\n  - name: g2\n    packages: [a, b]\n", "already belongs"},
		{"pattern without version group", "extra_files:\n  - path: foo.txt\n    pattern: 'v(\\d+)'\n", "named group"},
		{"blank paths entry", "packages:\n  a:\n    paths: ['  ']\n", "must not be empty"},
		{"blank exclude_paths entry", "packages:\n  a:\n    exclude_paths: ['']\n", "must not be empty"},
		{"bad glob in files", "files:\n  - 'packages/[/package.json'\n", "invalid glob"},
		{"unknown depends_on", "packages:\n  a:\n    depends_on: [missing]\n", "unknown package"},
		{"self depends_on", "packages:\n  a:\n    depends_on: [a]\n", "cannot depend on itself"},
		{"cycle depends_on", "packages:\n  a:\n    depends_on: [b]\n  b:\n    depends_on: [a]\n", "dependency cycle"},
		{"tag_prefix on linked group", "packages:\n  a: {}\n  b: {}\ngroups:\n  - name: g\n    mode: linked\n    tag_prefix: v\n    packages: [a, b]\n", "only allowed on fixed groups"},
		{"invalid wait workflow path", "release:\n  wait: [.github/workflows/test.yaml]\n", "must be a workflow filename"},
		{"duplicate wait workflow", "release:\n  wait: [test.yaml, test.yaml]\n", "duplicate workflow"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.Parse([]byte(tc.yaml), "bump.yml")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestSharedTagGroupDependsOnAndChannel(t *testing.T) {
	raw := `
branches:
  next:
    prerelease: alpha
    channel: next
packages:
  packages/core: {}
  packages/algolia:
    depends_on: [core]
groups:
  - name: all
    mode: fixed
    tag_prefix: v
    packages: ["packages/*"]
`
	cfg, err := config.Parse([]byte(raw), ".github/bump.yml")
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}
	pkgs := cfg.ResolvePackages()
	if len(pkgs) != 2 {
		t.Fatalf("len(pkgs) = %d, want 2", len(pkgs))
	}
	for _, p := range pkgs {
		if p.TagPrefix == nil || *p.TagPrefix != "v" {
			t.Errorf("%s TagPrefix = %v, want v", p.Name, p.TagPrefix)
		}
	}
	if !slices.Equal(pkgs[0].DependsOn, []string{"packages/core"}) {
		t.Errorf("algolia DependsOn = %v, want [packages/core]", pkgs[0].DependsOn)
	}
	if got := cfg.Channel("next", pkgs[0]); got != "next" {
		t.Errorf("Channel(next) = %q, want next", got)
	}
}
