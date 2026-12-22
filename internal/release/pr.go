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
	MergedPull(ctx context.Context, sha string) (*github.PullRequest, error)
	ClosedPulls(ctx context.Context, head, base string) ([]github.PullRequest, error)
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

var bumpLabels = map[string]version.Level{
	"bump:major": version.Major,
	"bump:minor": version.Minor,
	"bump:patch": version.Patch,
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
	Bump       version.Level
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
	Base     string           `json:"base"`
	Commit   string           `json:"commit,omitempty"`
	Tree     string           `json:"tree,omitempty"`
	Packages []prPackageState `json:"packages"`
}

type prPackageState struct {
	Path string `json:"path"`
	Tag  string `json:"tag"`
}

func (s *prState) find(pkgPath string) (prPackageState, bool) {
	if s == nil {
		return prPackageState{}, false
	}
	for _, p := range s.Packages {
		if p.Path == pkgPath {
			return p, true
		}
	}
	return prPackageState{}, false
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
	if opts.Bump == version.None && existing != nil {
		for _, l := range existing.Labels {
			key := strings.ToLower(strings.ReplaceAll(l, " ", ""))
			opts.Bump = max(opts.Bump, bumpLabels[key])
		}
	}

	packages, err := SelectPackages(r.Config.ResolvePackages(), opts.Packages)
	if err != nil {
		return nil, err
	}
	readyPkgs, waiting, superseded, err := r.filterPending(ctx, packages, base, opts.Base)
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
	if err := r.preserveSupersededFloor(ctx, releases, superseded, wsOpts); err != nil {
		return nil, err
	}

	result := &PRResult{Pull: existing, Releases: releases, Waiting: waiting}
	if len(releases) == 0 {
		return r.closeOrFinish(ctx, result, opts.DryRun)
	}

	result.Title = r.prTitle(releases)
	entries, err := r.prepareTree(ctx, base, releases, superseded, opts.DryRun)
	if err != nil {
		return nil, err
	}

	nextState := prState{Base: base}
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

	var oldState *prState
	if existing != nil {
		oldState = parsePRState(existing.Body)
	}

	pushed := false
	if existing != nil && oldState != nil && oldState.Base == base && oldState.Tree == nextState.Tree && oldState.Commit == existing.HeadSHA {
		nextState.Commit = oldState.Commit
	} else {
		nextState.Commit, err = r.API.CreateCommit(ctx, result.Title, nextState.Tree, []string{base})
		if err != nil {
			return nil, err
		}
		if err := r.pushBranch(ctx, head, nextState.Commit); err != nil {
			return nil, err
		}
		pushed = true
	}

	result.Body = r.renderBody(releases, head, nextState)

	switch {
	case existing == nil:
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
	case existing.Title != result.Title || !sameBody(existing.Body, result.Body):
		result.Pull, err = r.API.UpdatePull(ctx, existing.Number, github.PullUpdate{
			Title: &result.Title,
			Body:  &result.Body,
		})
		if err != nil {
			return nil, err
		}
		result.Action = ActionUpdated
	case pushed:
		result.Action = ActionUpdated
	default:
		result.Action = ActionUnchanged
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

func (r *PRRunner) filterPending(ctx context.Context, packages []config.Package, rev, branch string) ([]config.Package, []string, map[string]*pendingRelease, error) {
	tags, err := r.Git.Tags(ctx, "")
	if err != nil {
		return nil, nil, nil, err
	}
	names := make([]string, len(tags))
	for i, t := range tags {
		names[i] = t.Name
	}
	superseded := map[string]*pendingRelease{}
	var (
		ready   []config.Package
		waiting []string
	)
	for _, pkg := range packages {
		ver, tagName, err := changelogVersion(ctx, r.Git, pkg, rev, names)
		if err != nil {
			return nil, nil, nil, err
		}
		if ver == "" || slices.Contains(names, tagName) {
			ready = append(ready, pkg)
			continue
		}
		pending, err := locatePending(ctx, r.Git, r.API, r.Planner, r.Config, branch, pkg, rev, ver, tagName)
		if err != nil {
			return nil, nil, nil, err
		}
		if pending.Stale {
			// Double-check remote in case it was already tagged externally.
			_, tagged, err := r.API.Ref(ctx, "tags/"+tagName)
			if err != nil {
				return nil, nil, nil, err
			}
			if !tagged {
				superseded[pkg.Path] = pending
				ready = append(ready, pkg)
				continue
			}
		}
		waiting = append(waiting, tagName)
	}
	return ready, waiting, superseded, nil
}

// preserveSupersededFloor ensures re-preparing a stale merged release never
// drops below the bump size that was previously merged unless --bump overrides it.
func (r *PRRunner) preserveSupersededFloor(ctx context.Context, releases []PackagePlan, superseded map[string]*pendingRelease, wsOpts WorkspaceOptions) error {
	for i, rel := range releases {
		old := superseded[rel.Package.Path]
		if old == nil {
			continue
		}
		mergedVer, errM := version.Parse(old.Version)
		nextVer, errN := version.Parse(rel.Version())
		beforeTag, hasBefore := version.ParseTag(rel.Plan.Releases[0].PreviousTag)
		if wsOpts.Bump == version.None && errM == nil && errN == nil && hasBefore && nextVer.Core().Compare(mergedVer.Core()) < 0 {
			lvl := version.Patch
			if mergedVer.Major > beforeTag.Version.Major {
				lvl = version.Major
			} else if mergedVer.Minor > beforeTag.Version.Minor {
				lvl = version.Minor
			}
			opts := wsOpts
			opts.Bump, opts.Named = lvl, true
			resized, err := r.Planner.PlanWorkspace(ctx, r.Config, []config.Package{rel.Package}, opts)
			if err != nil {
				return err
			}
			if len(resized) == 1 {
				releases[i] = resized[0]
			}
		}
		r.logf("%s was merged behind newer changes; re-preparing as %s.", old.Tag, releases[i].Tag())
	}
	return nil
}

func (r *PRRunner) prTitle(releases []PackagePlan) string {
	prefix := r.Config.PullRequestTitle()
	if len(releases) > 3 {
		return fmt.Sprintf("%s %d packages", prefix, len(releases))
	}
	tags := make([]string, len(releases))
	for i, rel := range releases {
		tags[i] = rel.Tag()
	}
	return prefix + " " + strings.Join(tags, ", ")
}

const maxPRBody = 60000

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
	type item struct {
		label, tag, notes, included, changelogURL string
	}
	items := make([]item, len(releases))
	for i, rel := range releases {
		latest := rel.Plan.Latest()
		var inc string
		if secs := rel.Plan.Sections(); len(secs) > 1 {
			inc = changelog.Assemble(secs[:len(secs)-1])
		}
		items[i] = item{
			label:        rel.Package.Name,
			tag:          latest.Tag,
			notes:        strings.TrimSpace(latest.Markdown),
			included:     strings.TrimSpace(inc),
			changelogURL: r.Planner.Repo.URL() + "/blob/" + headBranch + "/" + rel.Package.ChangelogFile,
		}
	}

	type cut struct{ included, notes bool }
	cuts := make([]cut, len(items))
	encoded, _ := json.Marshal(st)

	for {
		var b strings.Builder
		if len(items) == 1 && items[0].label == "" {
			fmt.Fprintf(&b, "Merging this pull request releases **%s**.\n", items[0].tag)
		} else {
			b.WriteString("Merging this pull request releases:\n\n")
			for _, it := range items {
				fmt.Fprintf(&b, "- **%s** `%s`\n", it.label, it.tag)
			}
		}

		for i, it := range items {
			b.WriteString("\n")
			if cuts[i].notes {
				fmt.Fprintf(&b, "Release notes for **%s** are too long to display here. See [the changelog](%s).\n", it.tag, it.changelogURL)
				continue
			}
			b.WriteString(it.notes + "\n")
			if it.included != "" && !cuts[i].included {
				fmt.Fprintf(&b, "\n<details>\n<summary>Pre-releases included in %s</summary>\n\n%s\n\n</details>\n", it.tag, it.included)
			}
		}

		fmt.Fprintf(&b, "\n---\n\n<sub>Managed by <code>gh bump pr</code>.</sub>\n\n<!-- gh-bump:state %s -->\n", encoded)
		if b.Len() <= maxPRBody {
			return b.String()
		}

		// Trim largest expandable details first, then largest full section.
		best, size, dropNotes := -1, 0, false
		for i, it := range items {
			if !cuts[i].notes && !cuts[i].included && len(it.included) > size {
				best, size = i, len(it.included)
			}
		}
		if best < 0 {
			dropNotes = true
			for i, it := range items {
				if !cuts[i].notes && len(it.notes) > size {
					best, size = i, len(it.notes)
				}
			}
		}
		if best < 0 {
			return b.String()
		}
		if dropNotes {
			cuts[best].notes = true
		} else {
			cuts[best].included = true
		}
	}
}

func (r *PRRunner) prepareTree(ctx context.Context, base string, releases []PackagePlan, superseded map[string]*pendingRelease, dryRun bool) ([]github.TreeEntry, error) {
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
		if err := r.applyRelease(ctx, wt.Root(), rel, superseded[rel.Package.Path], dryRun); err != nil {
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

func (r *PRRunner) applyRelease(ctx context.Context, root string, rel PackagePlan, superseded *pendingRelease, dryRun bool) error {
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
	if superseded != nil && superseded.Version != rel.Version() {
		clText = changelog.Remove(clText, superseded.Version)
	}

	var sections []changelog.Section
	allSections := rel.Plan.Sections()
	for i, sec := range allSections {
		if i < len(allSections)-1 {
			if _, found := changelog.Find(clText, sec.Version); found {
				continue
			}
		}
		sections = append(sections, sec)
	}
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
// for pkg under root, returning changed paths (relative to root) and total files found.
func WriteVersionFiles(root string, pkg config.Package, ver string) (written []string, total int, err error) {
	dir := filepath.Join(root, filepath.FromSlash(pkg.Path))
	specs := pkg.Files
	if pkg.DetectFiles {
		if specs, err = versionfile.Detect(os.DirFS(dir)); err != nil {
			return nil, 0, err
		}
	}
	if len(pkg.ExtraFiles) > 0 {
		seen := make(map[string]bool, len(specs))
		merged := make([]versionfile.Spec, 0, len(specs)+len(pkg.ExtraFiles))
		for _, s := range specs {
			seen[s.Path] = true
			merged = append(merged, s)
		}
		for _, s := range pkg.ExtraFiles {
			if !seen[s.Path] {
				merged = append(merged, s)
			}
		}
		specs = merged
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
