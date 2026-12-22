package release

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/commit"
	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/github"
	"github.com/brc-dd/gh-bump/internal/version"
)

// ErrNoChanges indicates no user-facing commits warrant a release.
var ErrNoChanges = errors.New("no user-facing changes")

// GitSource is the read-only git interface needed for planning.
type GitSource interface {
	Log(ctx context.Context, opts git.LogOptions) ([]git.Commit, error)
	Tags(ctx context.Context, mergedInto string) ([]git.Tag, error)
	Resolve(ctx context.Context, rev string) (string, error)
	HasCommits(ctx context.Context, rev string, exclude []string) (bool, error)
	ChangedOnPaths(ctx context.Context, hashes, paths, excludePaths []string) (map[string]bool, error)
	IsShallow(ctx context.Context) (bool, error)
}

// Enricher supplies GitHub commit metadata (PRs, closed issues, authors).
type Enricher interface {
	Commits(ctx context.Context, hashes []string) (map[string]github.Commit, error)
}

// PlanOptions configures planning for a single package.
type PlanOptions struct {
	Tag          string
	From         string
	All          bool
	Target       string
	TagPrefix    *string
	Paths        []string
	ExcludePaths []string
	Rules        version.Rules
	Initial      version.Version
	Prerelease   string
	Bump         version.Bump
	IfDue        bool
	Changelog    changelog.Options
	Now          time.Time
}

// PlannedRelease is one rendered release inside a Plan.
type PlannedRelease struct {
	changelog.Release
	Tagged   bool   `json:"tagged"`
	Markdown string `json:"markdown"`
}

// Plan holds the planned releases (oldest first) and inferred bump level.
type Plan struct {
	Releases []PlannedRelease
	Bump     version.Level
}

// Latest returns the final (newest) release in the plan.
func (p *Plan) Latest() *PlannedRelease { return &p.Releases[len(p.Releases)-1] }

// Sections returns the changelog sections for every release in the plan.
func (p *Plan) Sections() []changelog.Section {
	out := make([]changelog.Section, len(p.Releases))
	for i, r := range p.Releases {
		out[i] = changelog.Section{Version: r.Version, Markdown: r.Markdown}
	}
	return out
}

// Notes returns the combined markdown for all planned releases.
func (p *Plan) Notes() string { return changelog.Assemble(p.Sections()) }

// PackagePlan pairs a resolved package with its computed release plan.
type PackagePlan struct {
	Package config.Package
	Plan    *Plan
}

// Tag returns the planned release tag.
func (pp PackagePlan) Tag() string { return pp.Plan.Latest().Tag }

// Version returns the planned release version.
func (pp PackagePlan) Version() string { return pp.Plan.Latest().Version }

// WorkspaceOptions configures planning across multiple packages.
type WorkspaceOptions struct {
	Target     string
	Branch     string
	Prerelease *string
	Bump       version.Bump
	Named      bool
	Now        time.Time
}

// Planner computes release plans from git history and optional GitHub enrichment.
type Planner struct {
	Git    GitSource
	GitHub Enricher
	Repo   github.Repo
}

type releaseSpan struct {
	from    string
	to      string
	tag     version.Tag
	tagged  bool
	date    time.Time
	entries []changelog.Entry
}

// TagPrefix returns pkg's explicit prefix or detects one from allTags.
func TagPrefix(pkg config.Package, allTags []string) string {
	if pkg.TagPrefix != nil {
		return *pkg.TagPrefix
	}
	return version.DetectPrefix(allTags)
}

// SelectPackages filters packages by name or path. Empty only returns all packages.
func SelectPackages(packages []config.Package, only []string) ([]config.Package, error) {
	if len(only) == 0 {
		return packages, nil
	}
	wanted := make(map[string]bool, len(only))
	for _, n := range only {
		wanted[n] = false
	}
	var out []config.Package
	for _, pkg := range packages {
		_, byName := wanted[pkg.Name]
		_, byPath := wanted[pkg.Path]
		if (byName && pkg.Name != "") || byPath {
			out = append(out, pkg)
			if byName {
				wanted[pkg.Name] = true
			}
			if byPath {
				wanted[pkg.Path] = true
			}
		}
	}
	for _, n := range only {
		if !wanted[n] {
			names := make([]string, len(packages))
			for i, p := range packages {
				if p.Name != "" {
					names[i] = p.Name
				} else {
					names[i] = p.Path
				}
			}
			return nil, fmt.Errorf("unknown package %q (available: %s)", n, strings.Join(names, ", "))
		}
	}
	return out, nil
}

// PlanOptionsFor builds default PlanOptions for pkg from cfg.
func PlanOptionsFor(cfg *config.Config, pkg config.Package) PlanOptions {
	return PlanOptions{
		TagPrefix:    pkg.TagPrefix,
		Paths:        pkg.Paths,
		ExcludePaths: pkg.ExcludePaths,
		Rules:        cfg.BumpRules(),
		Initial:      cfg.InitialVersion(),
		Prerelease:   cfg.Versioning.Prerelease,
		Changelog:    cfg.ChangelogOptions(),
	}
}

// PlanWorkspace plans releases for packages and synchronizes any configured groups.
func (p *Planner) PlanWorkspace(ctx context.Context, cfg *config.Config, packages []config.Package, opts WorkspaceOptions) ([]PackagePlan, error) {
	byPath := make(map[string]PackagePlan, len(packages))
	pkgByPath := make(map[string]config.Package, len(packages))
	for _, pkg := range packages {
		pkgByPath[pkg.Path] = pkg
		planOpts := p.workspacePlanOpts(cfg, pkg, opts)
		res, err := p.Plan(ctx, planOpts)
		if errors.Is(err, ErrNoChanges) {
			continue
		}
		if err != nil {
			if pkg.Name != "" {
				return nil, fmt.Errorf("%s: %w", pkg.Name, err)
			}
			return nil, err
		}
		byPath[pkg.Path] = PackagePlan{Package: pkg, Plan: res}
	}

	for range len(packages) + 1 {
		gChanged, err := p.applyGroups(ctx, cfg, pkgByPath, byPath, opts)
		if err != nil {
			return nil, err
		}
		dChanged, err := p.applyDependencies(ctx, cfg, packages, pkgByPath, byPath, opts)
		if err != nil {
			return nil, err
		}
		if !gChanged && !dChanged {
			break
		}
	}

	var out []PackagePlan
	for _, pkg := range packages {
		if pp, ok := byPath[pkg.Path]; ok {
			out = append(out, pp)
		}
	}
	return out, nil
}

func (p *Planner) applyDependencies(ctx context.Context, cfg *config.Config, packages []config.Package, pkgByPath map[string]config.Package, byPath map[string]PackagePlan, opts WorkspaceOptions) (bool, error) {
	hasDeps := false
	for _, pkg := range packages {
		if len(pkg.DependsOn) > 0 {
			hasDeps = true
			break
		}
	}
	if !hasDeps {
		return false, nil
	}

	anyAdded := false
	for range len(packages) {
		progressed := false
		for _, pkg := range packages {
			if len(pkg.DependsOn) == 0 {
				continue
			}
			var notes []string
			for _, depPath := range pkg.DependsOn {
				depPlan, ok := byPath[depPath]
				if !ok {
					continue
				}
				depName := depPlan.Package.Name
				if depName == "" {
					depName = depPath
				}
				notes = append(notes, fmt.Sprintf("Updated dependency **%s** to %s", depName, depPlan.Version()))
			}
			if len(notes) == 0 {
				continue
			}
			pp, ok := byPath[pkg.Path]
			if !ok {
				po := p.workspacePlanOpts(cfg, pkg, opts)
				po.Bump = version.Bump{Level: version.Patch}
				po.IfDue = false
				res, err := p.Plan(ctx, po)
				if err != nil {
					if pkg.Name != "" {
						return anyAdded, fmt.Errorf("%s: %w", pkg.Name, err)
					}
					return anyAdded, err
				}
				pp = PackagePlan{Package: pkg, Plan: res}
				anyAdded = true
				progressed = true
			}
			latest := pp.Plan.Latest()
			if !slices.Equal(latest.Dependencies, notes) {
				latest.Dependencies = notes
				latest.Markdown = changelog.Render(latest.Release, cfg.ChangelogOptions())
				byPath[pkg.Path] = pp
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	return anyAdded, nil
}

func (p *Planner) workspacePlanOpts(cfg *config.Config, pkg config.Package, opts WorkspaceOptions) PlanOptions {
	po := PlanOptionsFor(cfg, pkg)
	po.Target = opts.Target
	po.Now = opts.Now
	po.Bump = opts.Bump
	po.IfDue = !opts.Named && len(cfg.Packages) > 0
	po.Prerelease = cfg.Prerelease(opts.Branch)
	if opts.Prerelease != nil {
		po.Prerelease = *opts.Prerelease
	}
	return po
}

func (p *Planner) applyGroups(ctx context.Context, cfg *config.Config, pkgByPath map[string]config.Package, byPath map[string]PackagePlan, opts WorkspaceOptions) (bool, error) {
	groups := cfg.ResolveGroups()
	if len(groups) == 0 {
		return false, nil
	}
	allTags, err := p.Git.Tags(ctx, "")
	if err != nil {
		return false, err
	}
	tagNames := make([]string, len(allTags))
	for i, t := range allTags {
		tagNames[i] = t.Name
	}

	changed := false
	for _, g := range groups {
		var (
			maxVer version.Version
			anyDue bool
		)
		for _, memberPath := range g.Paths {
			pp, ok := byPath[memberPath]
			if !ok {
				continue
			}
			v, err := version.Parse(pp.Version())
			if err != nil {
				continue
			}
			if !anyDue || v.Compare(maxVer) > 0 {
				maxVer, anyDue = v, true
			}
		}
		if !anyDue {
			continue
		}

		for _, memberPath := range g.Paths {
			pkg, selected := pkgByPath[memberPath]
			if !selected {
				continue
			}
			existing, due := byPath[memberPath]
			if !due && g.Mode == config.GroupLinked {
				continue
			}
			if due && existing.Version() == maxVer.String() {
				continue
			}
			po := p.workspacePlanOpts(cfg, pkg, opts)
			po.Tag = TagPrefix(pkg, tagNames) + maxVer.String()
			po.Bump = version.Bump{}
			po.Prerelease = ""
			synced, err := p.Plan(ctx, po)
			if err != nil {
				return changed, fmt.Errorf("group %s (%s): %w", g.Name, pkg.Name, err)
			}
			if due && len(existing.Plan.Latest().Dependencies) > 0 {
				latest := synced.Latest()
				latest.Dependencies = existing.Plan.Latest().Dependencies
				latest.Markdown = changelog.Render(latest.Release, cfg.ChangelogOptions())
			}
			byPath[memberPath] = PackagePlan{Package: pkg, Plan: synced}
			changed = true
		}
	}
	return changed, nil
}

// Plan computes the release plan for a single package.
func (p *Planner) Plan(ctx context.Context, opts PlanOptions) (*Plan, error) {
	if shallow, err := p.Git.IsShallow(ctx); err != nil {
		return nil, err
	} else if shallow {
		return nil, errors.New("shallow clone detected; fetch full history first (git fetch --unshallow or actions/checkout fetch-depth: 0)")
	}

	everyTag, err := p.Git.Tags(ctx, "")
	if err != nil {
		return nil, err
	}
	tagged := opts.Tag != "" && slices.ContainsFunc(everyTag, func(t git.Tag) bool { return t.Name == opts.Tag })

	target := opts.Target
	switch {
	case tagged && target != "":
		return nil, fmt.Errorf("tag %s already exists; cannot also specify --to %s", opts.Tag, target)
	case tagged:
		target = opts.Tag
	case target == "":
		target = "HEAD"
	}
	if _, err := p.Git.Resolve(ctx, target); errors.Is(err, git.ErrNotFound) {
		if target == "HEAD" {
			return nil, errors.New("repository has no commits yet")
		}
		return nil, fmt.Errorf("revision %s not found", target)
	} else if err != nil {
		return nil, err
	}

	merged, err := p.Git.Tags(ctx, target)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(merged))
	dates := make(map[string]time.Time, len(merged))
	commitOf := make(map[string]string, len(merged))
	for i, t := range merged {
		names[i] = t.Name
		dates[t.Name] = t.Date
		commitOf[t.Name] = t.Commit
	}

	var (
		nextTag  version.Tag
		haveNext bool
		prefix   string
	)
	switch {
	case opts.Tag != "":
		t, ok := version.ParseTag(opts.Tag)
		if !ok {
			return nil, fmt.Errorf("tag %q does not end in a semantic version", opts.Tag)
		}
		if opts.TagPrefix != nil && *opts.TagPrefix != t.Prefix {
			return nil, fmt.Errorf("tag %q does not match prefix %q", opts.Tag, *opts.TagPrefix)
		}
		nextTag, haveNext, prefix = t, true, t.Prefix
	case opts.TagPrefix != nil:
		prefix = *opts.TagPrefix
	default:
		prefix = version.DetectPrefix(names)
	}

	if haveNext && !tagged {
		if latest, ok := version.LatestTag(names, prefix, false, nil); ok {
			if lt, _ := version.ParseTag(latest); lt.Version.Compare(nextTag.Version) >= 0 {
				return nil, fmt.Errorf("tag %s is not newer than existing tag %s", opts.Tag, latest)
			}
		}
	}

	var (
		from  string
		lower *version.Version
	)
	switch {
	case opts.All:
	case opts.From != "":
		from = opts.From
		if t, ok := version.ParseTag(from); ok {
			lower = &t.Version
		}
		if _, err := p.Git.Resolve(ctx, from); errors.Is(err, git.ErrNotFound) {
			return nil, fmt.Errorf("revision %s not found", from)
		} else if err != nil {
			return nil, err
		}
	default:
		stableOnly := !haveNext || !nextTag.Version.IsPrerelease()
		var below *version.Version
		if haveNext {
			below = &nextTag.Version
		}
		if prev, ok := version.LatestTag(names, prefix, stableOnly, below); ok {
			pt, _ := version.ParseTag(prev)
			from, lower = prev, &pt.Version
		}
	}

	var upper *version.Version
	if haveNext {
		upper = &nextTag.Version
	}

	var covered []string
	boundary := ""
	if from != "" {
		covered = append(covered, from)
		if lower != nil {
			if boundary, err = p.Git.Resolve(ctx, from); err != nil {
				return nil, err
			}
			covered = append(covered, version.TagsInRange(names, prefix, nil, lower)...)
		}
	}

	var spans []*releaseSpan
	for _, t := range version.TagsInRange(names, prefix, lower, upper) {
		pt, _ := version.ParseTag(t)
		sp := &releaseSpan{from: from, to: t, tag: pt, tagged: true, date: dates[t]}
		empty, err := p.collect(ctx, sp, covered, opts)
		if err != nil {
			return nil, err
		}
		if empty && commitOf[t] != boundary {
			continue
		}
		spans = append(spans, sp)
		covered = append(covered, t)
		from, boundary = t, commitOf[t]
	}

	final := &releaseSpan{from: from, to: target, tag: nextTag, tagged: tagged}
	if _, err := p.collect(ctx, final, covered, opts); err != nil {
		return nil, err
	}
	spans = append(spans, final)
	if err := p.dropOffPath(ctx, spans, opts); err != nil {
		return nil, err
	}

	level := version.None
	if !haveNext {
		var releaseAs *version.Version
		for _, sp := range spans {
			for _, e := range sp.entries {
				if e.ReleaseAs != "" {
					if v, err := version.Parse(e.ReleaseAs); err == nil && (releaseAs == nil || v.Compare(*releaseAs) > 0) {
						releaseAs = &v
					}
				}
				if userFacing(e, opts.Changelog) {
					level = max(level, version.LevelFor(e.Type, e.IsBreaking()))
				}
			}
			if sp != final && !sp.tag.Version.IsPrerelease() {
				level = version.None
				releaseAs = nil
			}
		}

		due := level != version.None || releaseAs != nil
		if opts.Prerelease != "" {
			due = releaseAs != nil || slices.ContainsFunc(final.entries, func(e changelog.Entry) bool {
				return userFacing(e, opts.Changelog)
			})
		}
		forced := opts.Bump.IsSet() && (due || !opts.IfDue)
		if forced {
			if opts.Bump.Level != version.None {
				level = opts.Bump.Level
			}
			due = true
		}

		switch {
		case due:
			var nextVer version.Version
			switch {
			case forced && opts.Bump.Exact != nil:
				nextVer = *opts.Bump.Exact
				if latest, ok := version.LatestTag(names, prefix, false, nil); ok {
					if lt, _ := version.ParseTag(latest); lt.Version.Compare(nextVer) >= 0 {
						return nil, fmt.Errorf("version %s is not newer than existing tag %s", nextVer, latest)
					}
				}
			case releaseAs != nil && !forced:
				nextVer = *releaseAs
			default:
				nextVer = inferVersion(names, prefix, level, forced, opts)
			}
			final.tag = version.Tag{Prefix: prefix, Version: nextVer}
			if slices.ContainsFunc(everyTag, func(t git.Tag) bool { return t.Name == final.tag.String() }) {
				return nil, fmt.Errorf("inferred release %s already exists on another branch; specify --bump or --tag", final.tag)
			}
			if nextVer.IsPrerelease() && !opts.All && opts.From == "" {
				spans = []*releaseSpan{final}
			}
		case len(spans) > 1 && (opts.All || opts.From != ""):
			spans, final = spans[:len(spans)-1], nil
		case from == "":
			return nil, ErrNoChanges
		default:
			return nil, fmt.Errorf("%w since %s", ErrNoChanges, from)
		}
	}

	if final != nil {
		if tagged {
			final.date = dates[opts.Tag]
		} else if !opts.Now.IsZero() {
			final.date = opts.Now
		} else {
			final.date = time.Now()
		}
	}

	if err := p.enrich(ctx, spans, opts.Changelog); err != nil {
		return nil, err
	}

	plan := &Plan{Bump: level}
	for _, sp := range spans {
		rel := PlannedRelease{
			Release: changelog.Release{
				Repo:        p.Repo,
				Version:     sp.tag.Version.String(),
				Tag:         sp.tag.String(),
				PreviousTag: sp.from,
				Date:        sp.date,
				Entries:     sp.entries,
			},
			Tagged: sp.tagged,
		}
		rel.Markdown = changelog.Render(rel.Release, opts.Changelog)
		plan.Releases = append(plan.Releases, rel)
	}
	return plan, nil
}

// Changes returns user-facing entries reachable from to that are not in from.
func (p *Planner) Changes(ctx context.Context, from, to string, opts PlanOptions) ([]changelog.Entry, error) {
	sp := &releaseSpan{to: to}
	if _, err := p.collect(ctx, sp, []string{from}, opts); err != nil {
		return nil, err
	}
	if err := p.dropOffPath(ctx, []*releaseSpan{sp}, opts); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sp.entries, func(e changelog.Entry) bool { return !userFacing(e, opts.Changelog) }), nil
}

func inferVersion(tags []string, prefix string, level version.Level, forced bool, opts PlanOptions) version.Version {
	var existing []version.Version
	for _, t := range version.TagsInRange(tags, prefix, nil, nil) {
		pt, _ := version.ParseTag(t)
		existing = append(existing, pt.Version)
	}

	if forced && opts.Bump.Prerelease && opts.Bump.Level == version.None {
		if latest, ok := version.LatestTag(tags, prefix, false, nil); ok {
			if lt, _ := version.ParseTag(latest); lt.Version.IsPrerelease() {
				id := opts.Prerelease
				if id == "" {
					id = lt.Version.PrereleaseID()
				}
				return version.NextPrerelease(lt.Version.Core(), id, existing)
			}
		}
		if level == version.None {
			level = version.Patch
		}
	}

	ver := opts.Initial
	if ver == (version.Version{}) {
		ver = version.Initial
	}
	rules := opts.Rules
	if forced && opts.Bump.Level != version.None {
		rules = version.Rules{PreMajorBreaking: version.Major, PreMajorFeature: version.Minor}
	}
	if stable, ok := version.LatestTag(tags, prefix, true, nil); ok {
		st, _ := version.ParseTag(stable)
		ver = rules.Next(st.Version, level)
	} else if forced && level == version.Major && ver.Major == 0 {
		ver = version.Version{Major: 1}
	}
	if latest, ok := version.LatestTag(tags, prefix, false, nil); ok {
		if lt, _ := version.ParseTag(latest); lt.Version.IsPrerelease() && lt.Version.Core().Compare(ver) > 0 {
			ver = lt.Version.Core()
		}
	}
	if opts.Prerelease == "" && !(forced && opts.Bump.Prerelease) {
		return ver
	}
	return version.NextPrerelease(ver, opts.Prerelease, existing)
}

func userFacing(e changelog.Entry, opts changelog.Options) bool {
	return e.IsBreaking() || opts.Lists(e.Type)
}

func (p *Planner) collect(ctx context.Context, sp *releaseSpan, covered []string, opts PlanOptions) (bool, error) {
	commits, err := p.Git.Log(ctx, git.LogOptions{
		To:           sp.to,
		Exclude:      covered,
		Paths:        opts.Paths,
		ExcludePaths: opts.ExcludePaths,
	})
	if err != nil {
		return false, err
	}

	items := make([]changelog.Revertible, len(commits))
	parsed := make([]*commit.Commit, len(commits))
	for i, c := range commits {
		items[i] = changelog.Revertible{SHA: c.Hash, Parents: c.Parents}
		if pc, ok := commit.Parse(c.Message); ok {
			parsed[i] = &pc
			items[i].Header, items[i].Reverts = pc.Header, pc.Reverts
		} else {
			items[i].Header = commit.Header(c.Message)
		}
	}

	sp.entries = nil
	for i, vis := range changelog.ResolveReverts(items) {
		if vis && parsed[i] != nil {
			sp.entries = append(sp.entries, changelog.Entry{Commit: *parsed[i], SHA: commits[i].Hash})
		}
	}

	if len(commits) > 0 {
		return false, nil
	}
	if len(opts.Paths)+len(opts.ExcludePaths) == 0 {
		return true, nil
	}
	has, err := p.Git.HasCommits(ctx, sp.to, covered)
	return !has, err
}

func (p *Planner) dropOffPath(ctx context.Context, spans []*releaseSpan, opts PlanOptions) error {
	if len(opts.Paths)+len(opts.ExcludePaths) == 0 {
		return nil
	}
	var hashes []string
	for _, sp := range spans {
		for _, e := range sp.entries {
			hashes = append(hashes, e.SHA)
		}
	}
	changed, err := p.Git.ChangedOnPaths(ctx, hashes, opts.Paths, opts.ExcludePaths)
	if err != nil {
		return err
	}
	for _, sp := range spans {
		sp.entries = slices.DeleteFunc(sp.entries, func(e changelog.Entry) bool { return !changed[e.SHA] })
	}
	return nil
}

func (p *Planner) enrich(ctx context.Context, spans []*releaseSpan, opts changelog.Options) error {
	if p.GitHub == nil {
		return nil
	}
	var hashes []string
	for _, sp := range spans {
		for _, e := range sp.entries {
			if userFacing(e, opts) {
				hashes = append(hashes, e.SHA)
			}
		}
	}
	if len(hashes) == 0 {
		return nil
	}
	known, err := p.GitHub.Commits(ctx, hashes)
	if err != nil {
		return err
	}
	for _, sp := range spans {
		for i := range sp.entries {
			if meta, ok := known[sp.entries[i].SHA]; ok && userFacing(sp.entries[i], opts) {
				p.applyMeta(&sp.entries[i], meta)
			}
		}
	}
	return nil
}

func (p *Planner) applyMeta(e *changelog.Entry, meta github.Commit) {
	if e.PR == 0 {
		if pr, ok := introducedBy(meta.PullRequests, e.SHA); ok {
			e.PR = pr.Number
		}
	}
	var (
		prAuthor string
		closes   []commit.Reference
	)
	for _, pr := range meta.PullRequests {
		if pr.Number != e.PR {
			continue
		}
		prAuthor = pr.Author
		for _, issue := range pr.Closes {
			ref := commit.Reference{Number: issue.Number}
			if !strings.EqualFold(issue.Repo, p.Repo.NameWithOwner()) {
				ref.Repo = issue.Repo
			}
			closes = append(closes, ref)
		}
		break
	}
	e.References = commit.UniqueReferences(append(slices.Clone(e.References), closes...))

	seen := map[string]bool{}
	addAuthor := func(login string) {
		if key := strings.ToLower(login); login != "" && !seen[key] {
			seen[key] = true
			e.Authors = append(e.Authors, login)
		}
	}
	addAuthor(prAuthor)
	for _, a := range meta.Authors {
		addAuthor(a.Login)
	}
}

func introducedBy(prs []github.PullRequest, sha string) (github.PullRequest, bool) {
	var (
		best  github.PullRequest
		found bool
	)
	for _, pr := range prs {
		if !pr.Merged {
			continue
		}
		if pr.MergeCommit == sha {
			return pr, true
		}
		if !found || pr.MergedAt.Before(best.MergedAt) || (pr.MergedAt.Equal(best.MergedAt) && pr.Number < best.Number) {
			best, found = pr, true
		}
	}
	return best, found
}
