package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/github"
	"github.com/brc-dd/gh-bump/internal/version"
	"github.com/brc-dd/gh-bump/internal/versionfile"
)

// PRAPI is the GitHub API subset needed to maintain release pull requests.
type PRAPI interface {
	Ref(ctx context.Context, ref string) (sha string, found bool, err error)
	CreateRef(ctx context.Context, ref, sha string) error
	UpdateRef(ctx context.Context, ref, sha string, force bool) error
	CreateBlob(ctx context.Context, content []byte) (string, error)
	CreateTree(ctx context.Context, baseTree string, entries []github.TreeEntry) (string, error)
	CreateCommit(ctx context.Context, message, tree string, parents []string) (string, error)
	FindPull(ctx context.Context, head, base string) (*github.PullRequest, error)
	CreatePull(ctx context.Context, pull github.NewPull) (*github.PullRequest, error)
	UpdatePull(ctx context.Context, number int, update github.PullUpdate) (*github.PullRequest, error)
	AddLabels(ctx context.Context, number int, labels []string) error
	Comment(ctx context.Context, number int, body string) error
}

// Release PR actions.
const (
	ActionCreated   = "created"
	ActionUpdated   = "updated"
	ActionUnchanged = "unchanged"
	ActionClosed    = "closed"
	ActionNone      = "none"
	ActionPending   = "pending"
	ActionStale     = "stale"
)

var bumpLabels = map[string]version.Bump{
	"bump:major":      {Level: version.Major},
	"bump:minor":      {Level: version.Minor},
	"bump:patch":      {Level: version.Patch},
	"bump:premajor":   {Level: version.Major, Prerelease: true},
	"bump:preminor":   {Level: version.Minor, Prerelease: true},
	"bump:prepatch":   {Level: version.Patch, Prerelease: true},
	"bump:prerelease": {Prerelease: true},
}

// PRRunner opens, updates, and closes the release pull request for a branch.
type PRRunner struct {
	Git     *git.Repo
	API     PRAPI
	Planner *Planner
	Config  *config.Config
	Log     io.Writer
}

// PROptions configures PRRunner.Run.
type PROptions struct {
	Base       string
	Target     string
	Packages   []string
	Prerelease *string
	Bump       version.Bump
	DryRun     bool
	Now        time.Time
}

// PRResult reports what PRRunner.Run did (or would do with DryRun).
type PRResult struct {
	Action   string              `json:"action"`
	Pull     *github.PullRequest `json:"pull,omitempty"`
	Releases []PackagePlan       `json:"-"`
	Waiting  []string            `json:"waiting,omitempty"`
	Title    string              `json:"title,omitempty"`
	Body     string              `json:"body,omitempty"`
}

type prState struct {
	Base       string           `json:"base"`
	Commit     string           `json:"commit,omitempty"`
	Tree       string           `json:"tree,omitempty"`
	Bump       string           `json:"bump,omitempty"`
	Prerelease *string          `json:"prerelease,omitempty"`
	Packages   []prPackageState `json:"packages"`
}

type prPackageState struct {
	Path string `json:"path"`
	Tag  string `json:"tag"`
}

// Run updates the release pull request for opts.Base.
func (r *PRRunner) Run(ctx context.Context, opts PROptions) (*PRResult, error) {
	target := opts.Target
	if target == "" {
		target = "HEAD"
	}
	base, err := r.Git.Resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	head := r.Config.PullRequestBranch(opts.Base)

	remoteTip, found, err := r.API.Ref(ctx, "heads/"+opts.Base)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("branch %s does not exist on GitHub", opts.Base)
	}
	if remoteTip != base {
		r.logf("Branch %s is at %s on GitHub, not %s; skipping stale run.", opts.Base, shortHash(remoteTip), shortHash(base))
		return &PRResult{Action: ActionStale}, nil
	}

	existing, err := r.API.FindPull(ctx, head, opts.Base)
	if err != nil {
		return nil, err
	}

	var oldState *prState
	if existing != nil {
		oldState = parsePRState(existing.Body)
	}

	// Resolve effective bump/prerelease overrides:
	// CLI flags > bump:* PR labels > persisted CLI override in PR state.
	var (
		storedBump string
		storedPre  *string
	)
	if opts.Bump.IsSet() {
		storedBump = opts.Bump.String()
	} else {
		var (
			labelBump version.Bump
			hasLabel  bool
		)
		if existing != nil {
			for _, l := range existing.Labels {
				key := strings.ToLower(strings.ReplaceAll(l, " ", ""))
				if b, ok := bumpLabels[key]; ok {
					if !hasLabel || b.Level > labelBump.Level || (b.Level == labelBump.Level && !b.Prerelease && labelBump.Prerelease) {
						labelBump, hasLabel = b, true
					}
				}
			}
		}
		switch {
		case hasLabel:
			opts.Bump = labelBump
		case oldState != nil && oldState.Bump != "":
			if parsed, pErr := version.ParseBump(oldState.Bump); pErr == nil {
				opts.Bump = parsed
				storedBump = oldState.Bump
			}
		}
	}
	if opts.Prerelease != nil {
		storedPre = opts.Prerelease
	} else if oldState != nil && oldState.Prerelease != nil {
		opts.Prerelease = oldState.Prerelease
		storedPre = oldState.Prerelease
	}

	packages, err := SelectPackages(r.Config.ResolvePackages(), opts.Packages)
	if err != nil {
		return nil, err
	}
	readyPkgs, waiting, err := r.filterPending(ctx, packages, base)
	if err != nil {
		return nil, err
	}

	wsOpts := WorkspaceOptions{
		Target:     base,
		Branch:     opts.Base,
		Prerelease: opts.Prerelease,
		Bump:       opts.Bump,
		Named:      len(opts.Packages) > 0,
		Now:        opts.Now,
	}
	releases, err := r.Planner.PlanWorkspace(ctx, r.Config, readyPkgs, wsOpts)
	if err != nil {
		return nil, err
	}

	result := &PRResult{Pull: existing, Releases: releases, Waiting: waiting}
	if len(releases) == 0 {
		return r.closeOrFinish(ctx, result, opts.DryRun)
	}

	result.Title = r.prTitle(releases)
	entries, err := r.prepareTree(ctx, base, releases, opts.DryRun)
	if err != nil {
		return nil, err
	}

	nextState := prState{
		Base:       base,
		Bump:       storedBump,
		Prerelease: storedPre,
	}
	for _, rel := range releases {
		nextState.Packages = append(nextState.Packages, prPackageState{Path: rel.Package.Path, Tag: rel.Tag()})
	}

	if opts.DryRun {
		result.Body = r.renderBody(releases, head, nextState)
		if existing != nil {
			result.Action = ActionUpdated
		} else {
			result.Action = ActionCreated
		}
		return result, nil
	}

	baseTree, err := r.Git.TreeOf(ctx, base)
	if err != nil {
		return nil, err
	}
	nextState.Tree, err = r.API.CreateTree(ctx, baseTree, entries)
	if err != nil {
		return nil, err
	}

	needPush := true
	if existing != nil && oldState != nil && oldState.Base == base && oldState.Tree == nextState.Tree && oldState.Commit == existing.HeadSHA {
		nextState.Commit = oldState.Commit
		needPush = false
	} else {
		nextState.Commit, err = r.API.CreateCommit(ctx, result.Title, nextState.Tree, []string{base})
		if err != nil {
			return nil, err
		}
	}

	result.Body = r.renderBody(releases, head, nextState)

	if existing == nil {
		if err := r.pushBranch(ctx, head, nextState.Commit); err != nil {
			return nil, err
		}
		result.Pull, err = r.API.CreatePull(ctx, github.NewPull{
			Title: result.Title,
			Body:  result.Body,
			Head:  head,
			Base:  opts.Base,
			Draft: r.Config.PullRequest.Draft,
		})
		if err != nil {
			return nil, err
		}
		result.Action = ActionCreated
	} else {
		// Edit the PR before updating the branch so synchronize is the final event.
		bodyOrTitleChanged := existing.Title != result.Title || !sameBody(existing.Body, result.Body)
		if bodyOrTitleChanged {
			result.Pull, err = r.API.UpdatePull(ctx, existing.Number, github.PullUpdate{
				Title: &result.Title,
				Body:  &result.Body,
			})
			if err != nil {
				return nil, err
			}
		}
		if needPush {
			if err := r.pushBranch(ctx, head, nextState.Commit); err != nil {
				return nil, err
			}
		}
		if bodyOrTitleChanged || needPush {
			result.Action = ActionUpdated
		} else {
			result.Action = ActionUnchanged
		}
	}

	var missingLabels []string
	for _, want := range r.Config.PullRequest.Labels {
		if !slices.ContainsFunc(result.Pull.Labels, func(have string) bool { return strings.EqualFold(have, want) }) {
			missingLabels = append(missingLabels, want)
		}
	}
	if len(missingLabels) > 0 {
		if err := r.API.AddLabels(ctx, result.Pull.Number, missingLabels); err != nil {
			return nil, err
		}
		if result.Action == ActionUnchanged {
			result.Action = ActionUpdated
		}
	}
	return result, nil
}

func (r *PRRunner) closeOrFinish(ctx context.Context, res *PRResult, dryRun bool) (*PRResult, error) {
	switch {
	case res.Pull != nil:
		res.Action = ActionClosed
		if dryRun {
			return res, nil
		}
		if err := r.API.Comment(ctx, res.Pull.Number, "Nothing is left to release; closing this pull request."); err != nil {
			return nil, err
		}
		closed := "closed"
		pull, err := r.API.UpdatePull(ctx, res.Pull.Number, github.PullUpdate{State: &closed})
		if err != nil {
			return nil, err
		}
		res.Pull = pull
	case len(res.Waiting) > 0:
		res.Action = ActionPending
	default:
		res.Action = ActionNone
	}
	return res, nil
}

func (r *PRRunner) filterPending(ctx context.Context, packages []config.Package, rev string) ([]config.Package, []string, error) {
	tags, err := r.Git.Tags(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	names := make([]string, len(tags))
	for i, t := range tags {
		names[i] = t.Name
	}
	var (
		ready   []config.Package
		waiting []string
		seen    = map[string]bool{}
	)
	for _, pkg := range packages {
		ver, tagName, err := changelogVersion(ctx, r.Git, pkg, rev, names)
		if err != nil {
			return nil, nil, err
		}
		if ver == "" || slices.Contains(names, tagName) {
			ready = append(ready, pkg)
			continue
		}
		if !seen[tagName] {
			seen[tagName] = true
			waiting = append(waiting, tagName)
		}
	}
	return ready, waiting, nil
}

func (r *PRRunner) prTitle(releases []PackagePlan) string {
	prefix := r.Config.PullRequestTitle()
	var tags []string
	seen := map[string]bool{}
	for _, rel := range releases {
		if t := rel.Tag(); !seen[t] {
			seen[t] = true
			tags = append(tags, t)
		}
	}
	if len(tags) > 3 {
		return fmt.Sprintf("%s %d packages", prefix, len(releases))
	}
	return prefix + " " + strings.Join(tags, ", ")
}

var stateCommentRe = regexp.MustCompile(`<!-- gh-bump:state (\{.*\}) -->`)

func parsePRState(body string) *prState {
	all := stateCommentRe.FindAllStringSubmatch(normalizeNewlines(body), -1)
	if len(all) == 0 {
		return nil
	}
	var st prState
	if json.Unmarshal([]byte(all[len(all)-1][1]), &st) != nil {
		return nil
	}
	return &st
}

func (r *PRRunner) renderBody(releases []PackagePlan, headBranch string, st prState) string {
	encoded, _ := json.Marshal(st)
	var b strings.Builder

	if len(releases) == 1 && releases[0].Package.Name == "" {
		rel := releases[0]
		clURL := r.Planner.Repo.URL() + "/blob/" + headBranch + "/" + rel.Package.ChangelogFile
		fmt.Fprintf(&b, "Merging this pull request releases **%s**.\n\n", rel.Tag())
		fmt.Fprintf(&b, "See [%s](%s) for the release notes.\n", rel.Package.ChangelogFile, clURL)
	} else {
		b.WriteString("Merging this pull request releases:\n\n")
		for _, rel := range releases {
			clURL := r.Planner.Repo.URL() + "/blob/" + headBranch + "/" + rel.Package.ChangelogFile
			label := rel.Package.Name
			if label == "" {
				label = rel.Package.Path
			}
			fmt.Fprintf(&b, "- **%s** `%s` — [%s](%s)\n", label, rel.Tag(), rel.Package.ChangelogFile, clURL)
		}
	}

	fmt.Fprintf(&b, "\n---\n\n<sub>Managed by <code>gh bump pr</code>.</sub>\n\n<!-- gh-bump:state %s -->\n", encoded)
	return b.String()
}

func (r *PRRunner) prepareTree(ctx context.Context, base string, releases []PackagePlan, dryRun bool) ([]github.TreeEntry, error) {
	scratch, err := os.MkdirTemp("", "gh-bump-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)

	wt, err := r.Git.AddWorktree(ctx, filepath.Join(scratch, "tree"), base)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Git.RemoveWorktree(context.WithoutCancel(ctx), wt.Root()) }()

	for _, rel := range releases {
		if err := r.applyRelease(ctx, wt.Root(), rel, dryRun); err != nil {
			return nil, err
		}
	}

	changes, err := wt.Changes(ctx, base)
	if err != nil {
		return nil, err
	}
	entries := make([]github.TreeEntry, 0, len(changes))
	for _, ch := range changes {
		entry := github.TreeEntry{Path: ch.Path, Mode: github.ModeFile}
		if !ch.Deleted {
			switch ch.Mode {
			case github.ModeFile, github.ModeExecutable, github.ModeSymlink:
				entry.Mode = ch.Mode
			default:
				return nil, fmt.Errorf("%s has unsupported git mode %s", ch.Path, ch.Mode)
			}
			if !dryRun {
				blob, err := wt.ReadBlob(ctx, ch.Blob)
				if err != nil {
					return nil, err
				}
				if entry.SHA, err = r.API.CreateBlob(ctx, blob); err != nil {
					return nil, err
				}
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (r *PRRunner) applyRelease(ctx context.Context, root string, rel PackagePlan, dryRun bool) error {
	pkg := rel.Package
	if _, _, err := WriteVersionFiles(root, pkg, rel.Version()); err != nil {
		return err
	}

	clPath := filepath.Join(root, filepath.FromSlash(pkg.ChangelogFile))
	existing, err := os.ReadFile(clPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	clText := string(existing)
	sections := changelog.FilterExistingPrereleases(clText, rel.Plan.Sections())
	if err := os.MkdirAll(filepath.Dir(clPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(clPath, []byte(changelog.Splice(clText, sections)), 0o644); err != nil {
		return err
	}

	if dryRun || len(pkg.Hooks.PostBump) == 0 {
		return nil
	}

	latest := rel.Plan.Latest()
	env := []string{
		"GH_BUMP_VERSION=" + latest.Version,
		"GH_BUMP_TAG=" + latest.Tag,
		"GH_BUMP_PREVIOUS_TAG=" + rel.Plan.Releases[0].PreviousTag,
		"GH_BUMP_PACKAGE=" + pkg.Name,
		"GH_BUMP_PACKAGE_PATH=" + pkg.Path,
	}
	if v, err := version.Parse(latest.Version); err == nil {
		env = append(env, VersionEnv(v)...)
	}
	dir := filepath.Join(root, filepath.FromSlash(pkg.Path))
	for _, cmd := range pkg.Hooks.PostBump {
		r.logf("Running post_bump hook: %s", cmd)
		if err := RunHook(ctx, cmd, HookOptions{Dir: dir, Env: env, Stdout: r.Log, Stderr: r.Log}); err != nil {
			return fmt.Errorf("post_bump hook: %w", err)
		}
	}
	return nil
}

// WriteVersionFiles updates all detected/configured version files and extra_files
// for pkg under root (expanding any glob patterns), returning changed paths
// (relative to root) and total files found.
func WriteVersionFiles(root string, pkg config.Package, ver string) (written []string, total int, err error) {
	dir := filepath.Join(root, filepath.FromSlash(pkg.Path))
	dirFS := os.DirFS(dir)
	rawSpecs := pkg.Files
	if pkg.DetectFiles {
		if rawSpecs, err = versionfile.Detect(dirFS); err != nil {
			return nil, 0, err
		}
	}
	if len(pkg.ExtraFiles) > 0 {
		rawSpecs = append(slices.Clone(rawSpecs), pkg.ExtraFiles...)
	}

	specs, err := expandVersionSpecs(dirFS, pkg.Path, rawSpecs)
	if err != nil {
		return nil, 0, err
	}

	for _, spec := range specs {
		abs := filepath.Join(dir, filepath.FromSlash(spec.Path))
		rel := path.Join(pkg.Path, spec.Path)
		content, err := os.ReadFile(abs)
		if err != nil {
			return written, len(specs), fmt.Errorf("version file %s: %w", rel, err)
		}
		spec.Path = rel
		updated, err := versionfile.Replace(spec, content, ver)
		if err != nil {
			return written, len(specs), err
		}
		if string(updated) == string(content) {
			continue
		}
		mode := fs.FileMode(0o644)
		if info, statErr := os.Stat(abs); statErr == nil {
			mode = info.Mode().Perm()
		}
		if err := writeFileAtomic(abs, updated, mode); err != nil {
			return written, len(specs), err
		}
		written = append(written, rel)
	}
	return written, len(specs), nil
}

func expandVersionSpecs(dirFS fs.FS, pkgPath string, raw []versionfile.Spec) ([]versionfile.Spec, error) {
	seen := map[string]bool{}
	var out []versionfile.Spec
	for _, spec := range raw {
		if !strings.ContainsAny(spec.Path, "*?[") {
			if !seen[spec.Path] {
				seen[spec.Path] = true
				out = append(out, spec)
			}
			continue
		}
		matches, err := fs.Glob(dirFS, spec.Path)
		if err != nil {
			return nil, fmt.Errorf("version file %s: %w", path.Join(pkgPath, spec.Path), err)
		}
		if len(matches) == 0 {
			return nil, fmt.Errorf("version file %s: pattern matched no files", path.Join(pkgPath, spec.Path))
		}
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				expanded := spec
				expanded.Path = m
				out = append(out, expanded)
			}
		}
	}
	return out, nil
}

func writeFileAtomic(filePath string, data []byte, mode fs.FileMode) error {
	if target, err := filepath.EvalSymlinks(filePath); err == nil {
		filePath = target
	}
	tmp, err := os.CreateTemp(filepath.Dir(filePath), "."+filepath.Base(filePath)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filePath)
}

func (r *PRRunner) pushBranch(ctx context.Context, branch, sha string) error {
	err := r.API.CreateRef(ctx, "heads/"+branch, sha)
	if errors.Is(err, github.ErrAlreadyExists) {
		return r.API.UpdateRef(ctx, "heads/"+branch, sha, true)
	}
	return err
}

func (r *PRRunner) logf(format string, args ...any) {
	if r.Log != nil {
		fmt.Fprintf(r.Log, format+"\n", args...)
	}
}

func normalizeNewlines(s string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
}

func sameBody(a, b string) bool {
	return strings.TrimSpace(normalizeNewlines(a)) == strings.TrimSpace(normalizeNewlines(b))
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}
