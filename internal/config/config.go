// Package config loads and validates the optional .github/bump.yml configuration.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/version"
	"github.com/brc-dd/gh-bump/internal/versionfile"
)

// Locations are checked in order relative to the repository root.
var Locations = []string{".github/bump.yml", ".github/bump.yaml"}

// Defaults for configuration fields.
const (
	DefaultChangelogFile     = "CHANGELOG.md"
	DefaultPullRequestBranch = "gh-bump/release"
	DefaultPullRequestTitle  = "chore: release"
)

// GroupMode controls how versions stay synchronized within a package group.
type GroupMode string

const (
	// GroupFixed bumps all members of the group together to the highest computed version.
	GroupFixed GroupMode = "fixed"
	// GroupLinked aligns the version of changed members without forcing unchanged ones to release.
	GroupLinked GroupMode = "linked"
)

// Config represents .github/bump.yml. All keys are optional.
type Config struct {
	TagPrefix   *string                  `yaml:"tag_prefix"`
	Versioning  Versioning               `yaml:"versioning"`
	Changelog   Changelog                `yaml:"changelog"`
	Files       *[]File                  `yaml:"files"`
	ExtraFiles  []File                   `yaml:"extra_files"`
	Hooks       Hooks                    `yaml:"hooks"`
	PullRequest PullRequest              `yaml:"pull_request"`
	Release     Release                  `yaml:"release"`
	Branches    Branches                 `yaml:"branches"`
	Packages    map[string]PackageConfig `yaml:"packages"`
	Groups      []GroupConfig            `yaml:"groups"`
}

// Versioning controls version calculation.
type Versioning struct {
	Initial    string   `yaml:"initial"`
	Prerelease string   `yaml:"prerelease"`
	PreMajor   PreMajor `yaml:"pre_major"`
}

// PreMajor configures bump rules while major version is 0.
type PreMajor struct {
	Breaking string `yaml:"breaking"` // "minor" (default) or "major"
	Feature  string `yaml:"feature"`  // "minor" (default) or "patch"
}

// Changelog configures changelog generation.
type Changelog struct {
	File          string    `yaml:"file"`
	BreakingTitle string    `yaml:"breaking_title"`
	Sections      []Section `yaml:"sections"`
}

// Section maps commit types to a changelog heading.
type Section struct {
	Title string   `yaml:"title"`
	Types []string `yaml:"types"`
}

// File specifies a version file. In YAML it accepts either a plain path string
// or a mapping with path plus optional key, pattern, or annotation.
type File struct {
	Path       string `yaml:"path"`
	Key        string `yaml:"key"`
	Pattern    string `yaml:"pattern"`
	Annotation bool   `yaml:"annotation"`
}

// UnmarshalYAML accepts a scalar path string or a structured mapping.
func (f *File) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		return node.Load(&f.Path)
	}
	type raw File
	return node.Load((*raw)(f), yaml.WithKnownFields())
}

// Hooks are shell commands run during the release lifecycle.
type Hooks struct {
	PostBump []string `yaml:"post_bump"`
	PostTag  []string `yaml:"post_tag"`
}

// PullRequest configures the release pull request.
type PullRequest struct {
	Branch string   `yaml:"branch"`
	Title  string   `yaml:"title"`
	Labels []string `yaml:"labels"`
	Draft  bool     `yaml:"draft"`
}

// Release configures tagging and GitHub release publication.
type Release struct {
	Draft              bool     `yaml:"draft"`
	Latest             *bool    `yaml:"latest"`
	Channel            string   `yaml:"channel"`
	Wait               []string `yaml:"wait"`
	DiscussionCategory string   `yaml:"discussion_category"`
	SkipGitHubRelease  bool     `yaml:"skip_github_release"`
}

// Branches is an ordered list of branch glob overrides.
type Branches []Branch

// Branch configures settings for branches matching Pattern.
type Branch struct {
	Pattern    string  `yaml:"-"`
	Prerelease *string `yaml:"prerelease"`
	Channel    *string `yaml:"channel"`
}

// UnmarshalYAML preserves YAML key order for branch glob matching.
func (b *Branches) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("branches: expected a mapping from branch pattern to settings")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		var entry Branch
		if err := node.Content[i].Load(&entry.Pattern); err != nil {
			return err
		}
		if err := node.Content[i+1].Load(&entry, yaml.WithKnownFields()); err != nil {
			return err
		}
		*b = append(*b, entry)
	}
	return nil
}

// PackageConfig overrides top-level defaults for one monorepo package.
type PackageConfig struct {
	Name         string           `yaml:"name"`
	TagPrefix    *string          `yaml:"tag_prefix"`
	Changelog    PackageChangelog `yaml:"changelog"`
	Files        *[]File          `yaml:"files"`
	ExtraFiles   []File           `yaml:"extra_files"`
	Hooks        *Hooks           `yaml:"hooks"`
	Release      *Release         `yaml:"release"`
	Paths        []string         `yaml:"paths"`
	ExcludePaths []string         `yaml:"exclude_paths"`
	DependsOn    []string         `yaml:"depends_on"`
}

// PackageChangelog overrides changelog location for a package.
type PackageChangelog struct {
	File string `yaml:"file"`
}

// GroupConfig synchronizes versions across a set of monorepo packages.
type GroupConfig struct {
	Name      string    `yaml:"name"`
	Mode      GroupMode `yaml:"mode"` // "fixed" (default) or "linked"
	TagPrefix *string   `yaml:"tag_prefix"`
	Packages  []string  `yaml:"packages"`
}

// Package is a fully resolved releasable unit.
type Package struct {
	Name          string
	Path          string
	TagPrefix     *string
	Paths         []string
	ExcludePaths  []string
	DependsOn     []string // canonical paths of packages this package depends on
	ChangelogFile string
	Files         []versionfile.Spec
	ExtraFiles    []versionfile.Spec
	DetectFiles   bool
	Hooks         Hooks
	Release       Release
}

// Group is a resolved package version group.
type Group struct {
	Name      string
	Mode      GroupMode
	TagPrefix *string
	Paths     []string // package paths belonging to this group
}

// Load reads config from filePath (if non-empty) or searches Locations under root.
// Missing default files return a zero-value Config with defaults.
func Load(root, filePath string) (*Config, error) {
	if filePath != "" {
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", filePath, err)
		}
		return Parse(data, filePath)
	}
	for _, loc := range Locations {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(loc)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", loc, err)
		}
		return Parse(data, loc)
	}
	return &Config{}, nil
}

// Parse decodes and validates YAML configuration bytes.
func Parse(data []byte, name string) (*Config, error) {
	var cfg Config
	if err := yaml.Load(data, &cfg, yaml.WithKnownFields()); err != nil {
		if strings.Contains(err.Error(), "no documents in stream") {
			return &Config{}, nil
		}
		return nil, formatYAMLError(name, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &cfg, nil
}

var (
	yamlUnknownFieldRe = regexp.MustCompile(`^line (\d+): field (\S+) not found in type .+$`)
	yamlLineErrRe      = regexp.MustCompile(`^(?:yaml: )?line (\d+): (.+)$`)
)

func formatYAMLError(name string, err error) error {
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) && len(typeErr.Errors) > 0 {
		out := make([]error, 0, len(typeErr.Errors))
		for _, msg := range typeErr.Errors {
			out = append(out, fmt.Errorf("%s", rewriteYAMLLine(name, msg)))
		}
		return errors.Join(out...)
	}
	return fmt.Errorf("%s", rewriteYAMLLine(name, err.Error()))
}

func rewriteYAMLLine(name, msg string) string {
	trimmed := strings.TrimSpace(msg)
	if m := yamlUnknownFieldRe.FindStringSubmatch(trimmed); m != nil {
		return fmt.Sprintf("%s:%s: unknown key %q", name, m[1], m[2])
	}
	if m := yamlLineErrRe.FindStringSubmatch(trimmed); m != nil {
		return fmt.Sprintf("%s:%s: %s", name, m[1], m[2])
	}
	return fmt.Sprintf("%s: %s", name, trimmed)
}

// ChangelogFile returns the configured default changelog filename.
func (c *Config) ChangelogFile() string {
	if c.Changelog.File == "" {
		return DefaultChangelogFile
	}
	return c.Changelog.File
}

// Prerelease returns the pre-release identifier for branch, checking ordered
// branch overrides before falling back to versioning.prerelease.
func (c *Config) Prerelease(branch string) string {
	for _, b := range c.Branches {
		if b.Prerelease == nil {
			continue
		}
		if ok, err := path.Match(b.Pattern, branch); err == nil && ok {
			return *b.Prerelease
		}
	}
	return c.Versioning.Prerelease
}

// Channel returns an explicit release channel override for branch (and pkg),
// or "" to use the automatic channel calculation.
func (c *Config) Channel(branch string, pkg Package) string {
	for _, b := range c.Branches {
		if b.Channel == nil {
			continue
		}
		if ok, err := path.Match(b.Pattern, branch); err == nil && ok {
			return *b.Channel
		}
	}
	if pkg.Release.Channel != "" {
		return pkg.Release.Channel
	}
	return c.Release.Channel
}

// BumpRules returns the pre-1.0.0 bump rules.
func (c *Config) BumpRules() version.Rules {
	var rules version.Rules
	if c.Versioning.PreMajor.Breaking == "major" {
		rules.PreMajorBreaking = version.Major
	}
	if c.Versioning.PreMajor.Feature == "patch" {
		rules.PreMajorFeature = version.Patch
	}
	return rules
}

// InitialVersion returns the configured first-release version, or 0.1.0.
func (c *Config) InitialVersion() version.Version {
	if v, err := version.Parse(c.Versioning.Initial); err == nil {
		return v
	}
	return version.Initial
}

// PullRequestBranch returns the release PR head branch name for base.
func (c *Config) PullRequestBranch(base string) string {
	prefix := c.PullRequest.Branch
	if prefix == "" {
		prefix = DefaultPullRequestBranch
	}
	return prefix + "/" + base
}

// PullRequestTitle returns the prefix for the release PR title.
func (c *Config) PullRequestTitle() string {
	if c.PullRequest.Title == "" {
		return DefaultPullRequestTitle
	}
	return c.PullRequest.Title
}

// ChangelogOptions builds changelog rendering options from configuration.
func (c *Config) ChangelogOptions() changelog.Options {
	opts := changelog.DefaultOptions()
	if c.Changelog.BreakingTitle != "" {
		opts.BreakingTitle = c.Changelog.BreakingTitle
	}
	if c.Changelog.Sections != nil {
		opts.Groups = make([]changelog.Group, len(c.Changelog.Sections))
		for i, s := range c.Changelog.Sections {
			opts.Groups[i] = changelog.Group{Title: s.Title, Types: s.Types}
		}
	}
	return opts
}

// ResolvePackages returns all releasable packages ordered by cleaned path.
func (c *Config) ResolvePackages() []Package {
	if len(c.Packages) == 0 {
		files, detect := toSpecs(c.Files)
		return []Package{{
			Path:          ".",
			TagPrefix:     c.TagPrefix,
			ChangelogFile: c.ChangelogFile(),
			Files:         files,
			ExtraFiles:    filesToSpecs(c.ExtraFiles),
			DetectFiles:   detect,
			Hooks:         c.Hooks,
			Release:       c.Release,
		}}
	}

	keys := make([]string, 0, len(c.Packages))
	for k := range c.Packages {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(path.Clean(a), path.Clean(b)) })

	pkgs := make([]Package, 0, len(keys))
	for _, k := range keys {
		entry := c.Packages[k]
		dir := path.Clean(k)
		pkg := Package{
			Name:    pkgName(dir, entry),
			Path:    dir,
			Hooks:   c.Hooks,
			Release: c.Release,
		}
		switch {
		case entry.TagPrefix != nil:
			pkg.TagPrefix = entry.TagPrefix
		case dir == ".":
			pkg.TagPrefix = c.TagPrefix
		default:
			prefix := pkg.Name + "@"
			pkg.TagPrefix = &prefix
		}

		if dir != "." {
			pkg.Paths = append(pkg.Paths, dir)
		}
		pkg.Paths = append(pkg.Paths, entry.Paths...)
		pkg.ExcludePaths = append(pkg.ExcludePaths, entry.ExcludePaths...)
		for _, other := range keys {
			if nested := path.Clean(other); nested != dir && isWithin(nested, dir) {
				pkg.ExcludePaths = append(pkg.ExcludePaths, nested)
			}
		}

		cl := entry.Changelog.File
		if cl == "" {
			cl = c.ChangelogFile()
		}
		pkg.ChangelogFile = path.Join(dir, cl)

		files := entry.Files
		if files == nil {
			files = c.Files
		}
		pkg.Files, pkg.DetectFiles = toSpecs(files)
		if len(entry.ExtraFiles) > 0 {
			pkg.ExtraFiles = filesToSpecs(entry.ExtraFiles)
		} else {
			pkg.ExtraFiles = filesToSpecs(c.ExtraFiles)
		}
		if entry.Hooks != nil {
			pkg.Hooks = *entry.Hooks
		}
		if entry.Release != nil {
			pkg.Release = *entry.Release
		}
		pkgs = append(pkgs, pkg)
	}

	// Apply shared tag_prefix from fixed groups and resolve depends_on references.
	for _, g := range c.Groups {
		mode := g.Mode
		if mode == "" {
			mode = GroupFixed
		}
		if mode != GroupFixed || g.TagPrefix == nil {
			continue
		}
		for i := range pkgs {
			if matchesAny(pkgs[i], g.Packages) && c.Packages[keys[i]].TagPrefix == nil {
				pkgs[i].TagPrefix = g.TagPrefix
			}
		}
	}
	byName := make(map[string]string, len(pkgs))
	byPath := make(map[string]bool, len(pkgs))
	for _, p := range pkgs {
		if p.Name != "" {
			byName[p.Name] = p.Path
		}
		byPath[p.Path] = true
	}
	for i, k := range keys {
		seen := map[string]bool{}
		for _, dep := range c.Packages[k].DependsOn {
			if target, ok := resolvePackageRef(dep, byName, byPath); ok && !seen[target] {
				seen[target] = true
				pkgs[i].DependsOn = append(pkgs[i].DependsOn, target)
			}
		}
	}
	return pkgs
}

func resolvePackageRef(ref string, byName map[string]string, byPath map[string]bool) (string, bool) {
	if target, ok := byName[ref]; ok {
		return target, true
	}
	cleaned := path.Clean(ref)
	if byPath[cleaned] {
		return cleaned, true
	}
	return "", false
}

// ResolveGroups resolves configured package groups against ResolvePackages.
func (c *Config) ResolveGroups() []Group {
	if len(c.Groups) == 0 {
		return nil
	}
	pkgs := c.ResolvePackages()
	groups := make([]Group, 0, len(c.Groups))
	for _, g := range c.Groups {
		mode := g.Mode
		if mode == "" {
			mode = GroupFixed
		}
		var paths []string
		for _, pkg := range pkgs {
			if matchesAny(pkg, g.Packages) {
				paths = append(paths, pkg.Path)
			}
		}
		groups = append(groups, Group{Name: g.Name, Mode: mode, TagPrefix: g.TagPrefix, Paths: paths})
	}
	return groups
}

func matchesAny(pkg Package, patterns []string) bool {
	for _, pat := range patterns {
		if pat == pkg.Name || path.Clean(pat) == pkg.Path {
			return true
		}
		if ok, err := path.Match(pat, pkg.Name); err == nil && ok {
			return true
		}
		if ok, err := path.Match(pat, pkg.Path); err == nil && ok {
			return true
		}
	}
	return false
}

func pkgName(dir string, entry PackageConfig) string {
	if entry.Name != "" {
		return entry.Name
	}
	return path.Base(dir)
}

func isWithin(dir, parent string) bool {
	return parent == "." || strings.HasPrefix(dir, parent+"/")
}

func toSpecs(files *[]File) ([]versionfile.Spec, bool) {
	if files == nil {
		return nil, true
	}
	return filesToSpecs(*files), false
}

func filesToSpecs(files []File) []versionfile.Spec {
	if len(files) == 0 {
		return nil
	}
	out := make([]versionfile.Spec, len(files))
	for i, f := range files {
		out[i] = versionfile.Spec{
			Path:       path.Clean(f.Path),
			Key:        f.Key,
			Pattern:    f.Pattern,
			Annotation: f.Annotation,
		}
	}
	return out
}

var (
	commitTypeRe   = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	prereleaseIDRe = regexp.MustCompile(`^[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*$`)
)

func (c *Config) validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.TagPrefix != nil {
		if err := validateTagPrefix(*c.TagPrefix); err != nil {
			add("tag_prefix: %w", err)
		}
	}
	if c.Changelog.File != "" && !filepath.IsLocal(filepath.FromSlash(c.Changelog.File)) {
		add("changelog.file: %q must be inside repository", c.Changelog.File)
	}
	if strings.ContainsAny(c.Changelog.BreakingTitle, "\r\n") {
		add("changelog.breaking_title: must be a single line")
	}

	c.validateSections(add)
	c.validateVersioning(add)
	if c.Files != nil {
		validateFiles(add, "files", *c.Files)
	}
	validateFiles(add, "extra_files", c.ExtraFiles)
	validateHooks(add, "hooks", c.Hooks)
	c.validatePullRequest(add)
	validateRelease(add, "release", c.Release)
	c.validatePackagesAndGroups(add)
	return errors.Join(errs...)
}

func (c *Config) validateSections(add func(string, ...any)) {
	titles := map[string]bool{}
	owner := map[string]string{}
	for i := range c.Changelog.Sections {
		sec := &c.Changelog.Sections[i]
		key := fmt.Sprintf("changelog.sections[%d]", i)
		title := strings.TrimSpace(sec.Title)
		switch {
		case title == "":
			add("%s.title: must not be empty", key)
		case strings.ContainsAny(title, "\r\n"):
			add("%s.title: must be a single line", key)
		case titles[title]:
			add("%s.title: duplicate section %q", key, title)
		default:
			titles[title] = true
		}
		if len(sec.Types) == 0 {
			add("%s.types: must list at least one commit type", key)
		}
		for j, typ := range sec.Types {
			if !commitTypeRe.MatchString(typ) {
				add("%s.types[%d]: invalid commit type %q", key, j, typ)
				continue
			}
			typ = strings.ToLower(typ)
			sec.Types[j] = typ
			if prev, exists := owner[typ]; exists {
				add("%s.types[%d]: %q already belongs to %q", key, j, typ, prev)
				continue
			}
			owner[typ] = sec.Title
		}
	}
}

func (c *Config) validateVersioning(add func(string, ...any)) {
	v := c.Versioning
	if v.Initial != "" {
		if parsed, err := version.Parse(v.Initial); err != nil || parsed.IsPrerelease() || parsed.Build != "" {
			add("versioning.initial: %q must be a plain semantic version such as 0.1.0", v.Initial)
		}
	}
	if v.Prerelease != "" && !prereleaseIDRe.MatchString(v.Prerelease) {
		add("versioning.prerelease: %q is not a valid pre-release identifier", v.Prerelease)
	}
	if b := v.PreMajor.Breaking; b != "" && b != "minor" && b != "major" {
		add("versioning.pre_major.breaking: %q must be minor or major", b)
	}
	if f := v.PreMajor.Feature; f != "" && f != "minor" && f != "patch" {
		add("versioning.pre_major.feature: %q must be minor or patch", f)
	}

	seen := map[string]bool{}
	for _, b := range c.Branches {
		if b.Pattern == "" {
			add("branches: pattern must not be empty")
			continue
		}
		if _, err := path.Match(b.Pattern, ""); err != nil {
			add("branches.%s: invalid glob pattern", b.Pattern)
		}
		if seen[b.Pattern] {
			add("branches.%s: duplicate branch pattern", b.Pattern)
		}
		seen[b.Pattern] = true
		if b.Prerelease != nil && *b.Prerelease != "" && !prereleaseIDRe.MatchString(*b.Prerelease) {
			add("branches.%s.prerelease: %q is not a valid pre-release identifier", b.Pattern, *b.Prerelease)
		}
		if b.Channel != nil && strings.ContainsAny(*b.Channel, " \t\r\n") {
			add("branches.%s.channel: %q must not contain whitespace", b.Pattern, *b.Channel)
		}
	}
}

func validateFiles(add func(string, ...any), key string, files []File) {
	seen := map[string]bool{}
	for i, f := range files {
		at := fmt.Sprintf("%s[%d]", key, i)
		if f.Path == "" {
			add("%s: path is required", at)
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(f.Path)) {
			add("%s: %q must be inside the package", at, f.Path)
		}
		if strings.ContainsAny(f.Path, "*?[") {
			if _, err := path.Match(f.Path, ""); err != nil {
				add("%s: invalid glob pattern %q", at, f.Path)
			}
		}
		cleaned := path.Clean(f.Path)
		if seen[cleaned] {
			add("%s: duplicate file %q", at, f.Path)
		}
		seen[cleaned] = true

		modes := 0
		if f.Key != "" {
			modes++
		}
		if f.Pattern != "" {
			modes++
		}
		if f.Annotation {
			modes++
		}
		if modes > 1 {
			add("%s: set at most one of key, pattern, or annotation", at)
		}
		if f.Pattern != "" {
			re, err := regexp.Compile(f.Pattern)
			if err != nil {
				add("%s.pattern: %v", at, err)
			} else if re.SubexpIndex("version") < 0 {
				add("%s.pattern: must contain named group (?P<version>...)", at)
			}
		}
	}
}

func validateHooks(add func(string, ...any), key string, hooks Hooks) {
	for _, pair := range []struct {
		name string
		cmds []string
	}{{"post_bump", hooks.PostBump}, {"post_tag", hooks.PostTag}} {
		for i, cmd := range pair.cmds {
			if strings.TrimSpace(cmd) == "" {
				add("%s.%s[%d]: must not be empty", key, pair.name, i)
			}
		}
	}
}

func validateRelease(add func(string, ...any), key string, rel Release) {
	if strings.ContainsAny(rel.DiscussionCategory, "\r\n") {
		add("%s.discussion_category: must be a single line", key)
	}
	if strings.ContainsAny(rel.Channel, " \t\r\n") {
		add("%s.channel: %q must not contain whitespace", key, rel.Channel)
	}
	seen := map[string]bool{}
	for i, wf := range rel.Wait {
		if wf == "" || strings.ContainsAny(wf, "/\\ \t\r\n") || wf == "." || wf == ".." {
			add("%s.wait[%d]: %q must be a workflow filename (e.g. test.yaml)", key, i, wf)
			continue
		}
		if seen[wf] {
			add("%s.wait[%d]: duplicate workflow %q", key, i, wf)
		}
		seen[wf] = true
	}
}

func (c *Config) validatePullRequest(add func(string, ...any)) {
	pr := c.PullRequest
	if pr.Branch != "" {
		if err := validateRefName(pr.Branch); err != nil {
			add("pull_request.branch: %w", err)
		}
	}
	if strings.ContainsAny(pr.Title, "\r\n") {
		add("pull_request.title: must be a single line")
	}
	for i, l := range pr.Labels {
		if strings.TrimSpace(l) == "" || strings.ContainsAny(l, "\r\n") {
			add("pull_request.labels[%d]: invalid label %q", i, l)
		}
	}
}

func (c *Config) validatePackagesAndGroups(add func(string, ...any)) {
	keys := make([]string, 0, len(c.Packages))
	for k := range c.Packages {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	dirs := map[string]string{}
	valid := true
	for _, k := range keys {
		entry := c.Packages[k]
		at := fmt.Sprintf("packages[%q]", k)
		dir := path.Clean(k)
		if k == "" || !filepath.IsLocal(filepath.FromSlash(k)) || strings.Contains(k, "\\") {
			add("%s: must be a repository-relative directory with forward slashes", at)
			valid = false
			continue
		}
		if prev, dup := dirs[dir]; dup {
			add("%s: duplicates directory %q", at, prev)
			valid = false
			continue
		}
		dirs[dir] = k

		if dir == "." && entry.Name == "" {
			add("%s.name: root package requires a name in a monorepo", at)
			valid = false
		}
		if name := pkgName(dir, entry); strings.ContainsAny(name, " \t\r\n") {
			add("%s.name: %q must not contain whitespace", at, name)
			valid = false
		}
		if entry.TagPrefix != nil {
			if err := validateTagPrefix(*entry.TagPrefix); err != nil {
				add("%s.tag_prefix: %w", at, err)
				valid = false
			}
		}
		if entry.Changelog.File != "" && !filepath.IsLocal(filepath.FromSlash(entry.Changelog.File)) {
			add("%s.changelog.file: %q must be inside the package", at, entry.Changelog.File)
		}
		if entry.Files != nil {
			validateFiles(add, at+".files", *entry.Files)
		}
		validateFiles(add, at+".extra_files", entry.ExtraFiles)
		if entry.Hooks != nil {
			validateHooks(add, at+".hooks", *entry.Hooks)
		}
		if entry.Release != nil {
			validateRelease(add, at+".release", *entry.Release)
		}
		for i, p := range entry.Paths {
			if strings.TrimSpace(p) == "" {
				add("%s.paths[%d]: must not be empty", at, i)
			}
		}
		for i, p := range entry.ExcludePaths {
			if strings.TrimSpace(p) == "" {
				add("%s.exclude_paths[%d]: must not be empty", at, i)
			}
		}
	}
	if !valid {
		return
	}

	pkgs := c.ResolvePackages()
	fixedGroupOf := map[string]string{}
	if len(c.Groups) > 0 && len(c.Packages) == 0 {
		add("groups: requires packages to be configured")
		return
	}
	groupNames := map[string]bool{}
	memberOf := map[string]string{}
	for i, g := range c.Groups {
		at := fmt.Sprintf("groups[%d]", i)
		if strings.TrimSpace(g.Name) == "" {
			add("%s.name: must not be empty", at)
		} else if groupNames[g.Name] {
			add("%s.name: duplicate group %q", at, g.Name)
		}
		groupNames[g.Name] = true

		mode := g.Mode
		if mode == "" {
			mode = GroupFixed
		}
		if mode != GroupFixed && mode != GroupLinked {
			add("%s.mode: %q must be fixed or linked", at, g.Mode)
		}
		if g.TagPrefix != nil {
			if mode != GroupFixed {
				add("%s.tag_prefix: only allowed on fixed groups", at)
			} else if err := validateTagPrefix(*g.TagPrefix); err != nil {
				add("%s.tag_prefix: %w", at, err)
			}
		}
		if len(g.Packages) == 0 {
			add("%s.packages: must list at least one package", at)
			continue
		}
		matched := 0
		for _, pkg := range pkgs {
			if matchesAny(pkg, g.Packages) {
				matched++
				if prev, dup := memberOf[pkg.Path]; dup {
					add("%s: package %q already belongs to group %q", at, pkg.Path, prev)
				}
				memberOf[pkg.Path] = g.Name
				if mode == GroupFixed {
					fixedGroupOf[pkg.Path] = g.Name
				}
			}
		}
		if matched < 2 {
			add("%s.packages: must match at least two configured packages (matched %d)", at, matched)
		}
	}

	if len(c.Packages) > 0 {
		type prefixOwner struct {
			at    string
			group string
		}
		names, prefixes, changelogs := map[string]string{}, map[string]prefixOwner{}, map[string]string{}
		byName := map[string]string{}
		byPath := map[string]bool{}
		for _, pkg := range pkgs {
			byName[pkg.Name] = pkg.Path
			byPath[pkg.Path] = true
		}

		for _, pkg := range pkgs {
			at := fmt.Sprintf("packages[%q]", dirs[pkg.Path])
			if prev, dup := names[pkg.Name]; dup {
				add("%s.name: duplicate package name %q (also in %s)", at, pkg.Name, prev)
			}
			names[pkg.Name] = at

			prefix := "\x00detect"
			if pkg.TagPrefix != nil {
				prefix = *pkg.TagPrefix
				if err := validateTagPrefix(prefix); err != nil {
					add("%s.tag_prefix: %w", at, err)
				}
			}
			fg := fixedGroupOf[pkg.Path]
			if prev, dup := prefixes[prefix]; dup && (fg == "" || prev.group != fg) {
				add("%s.tag_prefix: conflicts with %s", at, prev.at)
			} else if !dup {
				prefixes[prefix] = prefixOwner{at: at, group: fg}
			}

			if prev, dup := changelogs[pkg.ChangelogFile]; dup {
				add("%s.changelog.file: %q conflicts with %s", at, pkg.ChangelogFile, prev)
			}
			changelogs[pkg.ChangelogFile] = at

			rawDeps := c.Packages[dirs[pkg.Path]].DependsOn
			for i, dep := range rawDeps {
				if strings.TrimSpace(dep) == "" {
					add("%s.depends_on[%d]: must not be empty", at, i)
					continue
				}
				target, ok := resolvePackageRef(dep, byName, byPath)
				if !ok {
					add("%s.depends_on[%d]: unknown package %q", at, i, dep)
				} else if target == pkg.Path {
					add("%s.depends_on[%d]: package cannot depend on itself", at, i)
				}
			}
		}

		if cycle := findDependencyCycle(pkgs); len(cycle) > 0 {
			add("packages: dependency cycle: %s", strings.Join(cycle, " -> "))
		}
	}
}

func findDependencyCycle(pkgs []Package) []string {
	deps := make(map[string][]string, len(pkgs))
	for _, p := range pkgs {
		deps[p.Path] = p.DependsOn
	}
	state := make(map[string]int, len(pkgs)) // 0=unvisited, 1=visiting, 2=done
	var stack []string
	var dfs func(string) []string
	dfs = func(u string) []string {
		state[u] = 1
		stack = append(stack, u)
		for _, v := range deps[u] {
			switch state[v] {
			case 1:
				idx := slices.Index(stack, v)
				return append(slices.Clone(stack[idx:]), v)
			case 0:
				if c := dfs(v); len(c) > 0 {
					return c
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[u] = 2
		return nil
	}
	for _, p := range pkgs {
		if state[p.Path] == 0 {
			if c := dfs(p.Path); len(c) > 0 {
				return c
			}
		}
	}
	return nil
}

func validateRefName(name string) error {
	for _, r := range name {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return fmt.Errorf("%q contains characters forbidden in git refs", name)
		}
	}
	if strings.Contains(name, "..") || strings.Contains(name, "//") ||
		strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") ||
		strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, ".") {
		return fmt.Errorf("%q is not a valid git branch prefix", name)
	}
	return nil
}

func validateTagPrefix(prefix string) error {
	for _, r := range prefix {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return fmt.Errorf("%q contains characters forbidden in git tags", prefix)
		}
	}
	if strings.Contains(prefix, "..") || strings.HasPrefix(prefix, "/") || strings.HasPrefix(prefix, "-") {
		return fmt.Errorf("%q is not a valid tag prefix", prefix)
	}
	if t, ok := version.ParseTag(prefix + "1.2.3"); !ok || t.Prefix != prefix {
		return fmt.Errorf("%q must not contain a semantic version", prefix)
	}
	return nil
}
