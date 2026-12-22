package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/github"
	"github.com/brc-dd/gh-bump/internal/version"
)

// ReleaseAPI is the GitHub API subset needed to tag and publish releases.
type ReleaseAPI interface {
	Ref(ctx context.Context, ref string) (sha string, found bool, err error)
	CreateRef(ctx context.Context, ref, sha string) error
	Contains(ctx context.Context, branch, sha string) (bool, error)
	FindPull(ctx context.Context, head, base string) (*github.PullRequest, error)
	MergedPull(ctx context.Context, sha string) (*github.PullRequest, error)
	ClosedPulls(ctx context.Context, head, base string) ([]github.PullRequest, error)
	ReleaseByTag(ctx context.Context, tag string) (*github.Release, error)
	CreateRelease(ctx context.Context, rel github.NewRelease) (*github.Release, error)
	UpdateRelease(ctx context.Context, id int64, update github.ReleaseUpdate) (*github.Release, error)
}

const readyMarker = "<!-- gh-bump:ready -->"

// Releaser tags and publishes releases whose changelog sections have no tag yet.
type Releaser struct {
	Git     *git.Repo
	API     ReleaseAPI
	Planner *Planner
	Config  *config.Config
	Repo    github.Repo
	Log     io.Writer
}

// ReleaseOptions configures Releaser.Run.
type ReleaseOptions struct {
	Base      string
	Target    string
	Packages  []string
	SkipHooks bool
	DryRun    bool
}

// PublishedRelease describes one release created or completed by Releaser.Run.
type PublishedRelease struct {
	Package     string `json:"package"`
	Path        string `json:"path"`
	Tag         string `json:"tag"`
	Version     string `json:"version"`
	PreviousTag string `json:"previous_tag,omitempty"`
	SHA         string `json:"sha"`
	URL         string `json:"url,omitempty"`
	Prerelease  bool   `json:"prerelease"`
	Latest      bool   `json:"latest"`
	Channel     string `json:"channel"`
	Draft       bool   `json:"draft"`
	Notes       string `json:"notes"`
}

type staleReleaseError struct{ msg string }

func (e *staleReleaseError) Error() string { return e.msg }

// Run releases every package ready at opts.Target, returning those completed
// even if a later package fails.
func (r *Releaser) Run(ctx context.Context, opts ReleaseOptions) ([]PublishedRelease, error) {
	if opts.Base == "" {
		return nil, errors.New("base branch is required")
	}
	if strings.HasPrefix(opts.Base, r.Config.PullRequestBranch("")) {
		return nil, fmt.Errorf("%s is a release pull request branch; run on its base branch instead", opts.Base)
	}
	target := opts.Target
	if target == "" {
		target = "HEAD"
	}
	head, err := r.Git.Resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	packages, err := SelectPackages(r.Config.ResolvePackages(), opts.Packages)
	if err != nil {
		return nil, err
	}
	tags, err := r.Git.Tags(ctx, "")
	if err != nil {
		return nil, err
	}

	s := &releaseRun{
		Releaser:  r,
		opts:      opts,
		head:      head,
		checkouts: map[string]string{},
		onBranch:  map[string]bool{},
	}
	for _, t := range tags {
		s.tags = append(s.tags, t.Name)
	}
	defer s.cleanup(context.WithoutCancel(ctx))

	var (
		released []PublishedRelease
		refused  []error
	)
	for _, pkg := range packages {
		rel, err := s.releasePackage(ctx, pkg)
		if err != nil && pkg.Name != "" {
			err = fmt.Errorf("%s: %w", pkg.Name, err)
		}
		var stale *staleReleaseError
		switch {
		case errors.As(err, &stale):
			refused = append(refused, err)
		case err != nil:
			return released, err
		case rel != nil:
			released = append(released, *rel)
		}
	}
	return released, errors.Join(refused...)
}

type releaseRun struct {
	*Releaser
	opts       ReleaseOptions
	head       string
	tags       []string
	scratch    string
	checkouts  map[string]string
	onBranch   map[string]bool
	remoteTip  string
	openPull   *github.PullRequest
	lookedPull bool
}

func (s *releaseRun) releasePackage(ctx context.Context, pkg config.Package) (*PublishedRelease, error) {
	ver, tagName, err := changelogVersion(ctx, s.Git, pkg, s.head, s.tags)
	if err != nil || ver == "" {
		return nil, err
	}
	parsed, err := version.Parse(ver)
	if err != nil {
		return nil, nil
	}

	commit, tagged, err := s.API.Ref(ctx, "tags/"+tagName)
	if err != nil {
		return nil, err
	}

	var draft *github.Release
	if tagged {
		if pkg.Release.SkipGitHubRelease {
			return nil, nil
		}
		existing, err := s.API.ReleaseByTag(ctx, tagName)
		if err != nil {
			return nil, err
		}
		switch {
		case existing != nil && !existing.Draft:
			return nil, nil
		case existing != nil && strings.Contains(existing.Body, readyMarker):
			return nil, nil
		case existing != nil:
			draft = existing
		}
	}

	switch {
	case draft != nil:
		// Resuming an unfinished draft release on the existing tag commit.
	case tagged:
		content, found, err := s.Git.ReadFile(ctx, commit, pkg.ChangelogFile)
		if err != nil || !found {
			return nil, err
		}
		if newest, ok := changelog.Newest(string(content)); !ok || newest != ver {
			return nil, nil
		}
	default:
		pending, err := locatePending(ctx, s.Git, s.API, s.Planner, s.Config, s.opts.Base, pkg, s.head, ver, tagName)
		if err != nil {
			return nil, err
		}
		if pending.Stale {
			return nil, s.handleStale(ctx, pkg, pending)
		}
		commit = pending.Commit
		if err := s.verifyOnBranch(ctx, tagName, commit); err != nil {
			return nil, err
		}
	}

	content, _, err := s.Git.ReadFile(ctx, s.head, pkg.ChangelogFile)
	if err != nil {
		return nil, err
	}
	notes, _ := changelog.Notes(string(content), ver)
	_, body := changelog.SplitHeading(notes)

	rel := &PublishedRelease{
		Package:    pkg.Name,
		Path:       pkg.Path,
		Tag:        tagName,
		Version:    ver,
		SHA:        commit,
		Prerelease: parsed.IsPrerelease(),
		Draft:      pkg.Release.Draft,
		Notes:      body,
	}

	prefix := strings.TrimSuffix(tagName, ver)
	reachable, err := s.Git.Tags(ctx, commit)
	if err != nil {
		return nil, err
	}
	earlier := make([]string, len(reachable))
	for i, t := range reachable {
		earlier[i] = t.Name
	}
	if prev, ok := version.LatestTag(earlier, prefix, !parsed.IsPrerelease(), &parsed); ok {
		rel.PreviousTag = prev
	}

	var allReleased []version.Version
	for _, t := range s.tags {
		if pt, ok := version.ParseTag(t); ok && pt.Prefix == prefix {
			allReleased = append(allReleased, pt.Version)
		}
	}
	rel.Latest = version.IsLatest(parsed, allReleased)
	rel.Channel = version.Channel(parsed, allReleased)

	if s.opts.DryRun {
		return rel, nil
	}

	s.logf("Releasing %s at %s", tagName, shortHash(commit))

	if !tagged {
		if err := s.API.CreateRef(ctx, "tags/"+tagName, commit); err != nil && !errors.Is(err, github.ErrAlreadyExists) {
			return nil, err
		}
	}
	if err := s.Git.CreateTag(ctx, tagName, commit); err != nil {
		s.logf("Warning: could not create local tag %s: %v", tagName, err)
	}

	if pkg.Release.SkipGitHubRelease {
		if !s.opts.SkipHooks {
			if err := s.runPostTagHooks(ctx, pkg, rel); err != nil {
				return nil, err
			}
		}
		return rel, nil
	}

	if draft == nil {
		draft, err = s.API.CreateRelease(ctx, github.NewRelease{
			TagName:            tagName,
			Target:             commit,
			Name:               tagName,
			Body:               body,
			Draft:              true,
			Prerelease:         rel.Prerelease,
			DiscussionCategory: pkg.Release.DiscussionCategory,
		})
		if err != nil {
			return nil, err
		}
	}
	rel.URL = s.Repo.TagURL(tagName)

	if !s.opts.SkipHooks {
		if err := s.runPostTagHooks(ctx, pkg, rel); err != nil {
			return nil, err
		}
	}

	update := github.ReleaseUpdate{}
	if pkg.Release.Draft {
		readyBody := strings.TrimSpace(draft.Body + "\n\n" + readyMarker)
		update.Body = &readyBody
	} else {
		published := false
		update.Draft = &published
		latest := rel.Latest
		if pkg.Release.Latest != nil {
			latest = *pkg.Release.Latest && !rel.Prerelease
		}
		update.MakeLatest = strconv.FormatBool(latest)
	}
	final, err := s.API.UpdateRelease(ctx, draft.ID, update)
	if err != nil {
		return nil, err
	}
	rel.URL = final.URL
	return rel, nil
}

func (s *releaseRun) handleStale(ctx context.Context, pkg config.Package, p *pendingRelease) error {
	if !s.lookedPull {
		pull, err := s.API.FindPull(ctx, s.Config.PullRequestBranch(s.opts.Base), s.opts.Base)
		if err != nil {
			return err
		}
		s.openPull, s.lookedPull = pull, true
	}
	if s.openPull != nil {
		if st := parsePRState(s.openPull.Body); st != nil {
			if _, ok := st.find(pkg.Path); ok {
				s.logf("%s was merged behind newer changes; pull request #%d is already re-preparing it.", p.Tag, s.openPull.Number)
				return nil
			}
		}
	}
	var details strings.Builder
	for _, e := range p.Late {
		fmt.Fprintf(&details, "\n  - %s %s", shortHash(e.SHA), e.Header)
	}
	if p.Reason != "" {
		fmt.Fprintf(&details, "\n  - %s", p.Reason)
	}
	return &staleReleaseError{
		msg: fmt.Sprintf("%s was merged behind newer changes:%s\nRun `gh bump pr` to re-prepare it, or tag manually: git tag %s %s && git push origin %s",
			p.Tag, details.String(), p.Tag, shortHash(p.Commit), p.Tag),
	}
}

func (s *releaseRun) verifyOnBranch(ctx context.Context, tagName, commit string) error {
	known, ok := s.onBranch[commit]
	if !ok {
		if s.remoteTip == "" {
			tip, found, err := s.API.Ref(ctx, "heads/"+s.opts.Base)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("branch %s does not exist on GitHub", s.opts.Base)
			}
			s.remoteTip = tip
		}
		if inside, err := s.Git.IsAncestor(ctx, commit, s.remoteTip); err == nil {
			known = inside
		} else if ctx.Err() != nil {
			return ctx.Err()
		} else {
			if known, err = s.API.Contains(ctx, s.opts.Base, commit); err != nil {
				return err
			}
		}
		s.onBranch[commit] = known
	}
	if !known {
		return fmt.Errorf("%s commit %s is not on branch %s on GitHub; push or merge first", tagName, shortHash(commit), s.opts.Base)
	}
	return nil
}

func (s *releaseRun) checkout(ctx context.Context, commit string) (string, error) {
	if root, ok := s.checkouts[commit]; ok {
		return root, nil
	}
	if s.scratch == "" {
		dir, err := os.MkdirTemp("", "gh-bump-")
		if err != nil {
			return "", err
		}
		s.scratch = dir
	}
	wt, err := s.Git.AddWorktree(ctx, filepath.Join(s.scratch, shortHash(commit)), commit)
	if err != nil {
		return "", err
	}
	s.checkouts[commit] = wt.Root()
	return wt.Root(), nil
}

func (s *releaseRun) cleanup(ctx context.Context) {
	for _, root := range s.checkouts {
		_ = s.Git.RemoveWorktree(ctx, root)
	}
	if s.scratch != "" {
		_ = os.RemoveAll(s.scratch)
	}
}

func (s *releaseRun) runPostTagHooks(ctx context.Context, pkg config.Package, rel *PublishedRelease) error {
	if len(pkg.Hooks.PostTag) == 0 {
		return nil
	}
	root, err := s.checkout(ctx, rel.SHA)
	if err != nil {
		return fmt.Errorf("checkout %s for post_tag hooks: %w", shortHash(rel.SHA), err)
	}
	notesFile, err := os.CreateTemp("", "gh-bump-notes-*.md")
	if err != nil {
		return err
	}
	defer os.Remove(notesFile.Name())
	if _, err := notesFile.WriteString(rel.Notes + "\n"); err != nil {
		notesFile.Close()
		return err
	}
	if err := notesFile.Close(); err != nil {
		return err
	}

	env := []string{
		"GH_BUMP_VERSION=" + rel.Version,
		"GH_BUMP_TAG=" + rel.Tag,
		"GH_BUMP_PREVIOUS_TAG=" + rel.PreviousTag,
		"GH_BUMP_PACKAGE=" + rel.Package,
		"GH_BUMP_PACKAGE_PATH=" + rel.Path,
		"GH_BUMP_SHA=" + rel.SHA,
		"GH_BUMP_NOTES_FILE=" + notesFile.Name(),
		"GH_BUMP_RELEASE_URL=" + rel.URL,
		"GH_BUMP_CHANNEL=" + rel.Channel,
		"GH_BUMP_LATEST=" + strconv.FormatBool(rel.Latest),
	}
	if v, err := version.Parse(rel.Version); err == nil {
		env = append(env, VersionEnv(v)...)
	}
	dir := filepath.Join(root, filepath.FromSlash(pkg.Path))
	for _, cmd := range pkg.Hooks.PostTag {
		s.logf("Running post_tag hook at %s: %s", shortHash(rel.SHA), cmd)
		if err := RunHook(ctx, cmd, HookOptions{Dir: dir, Env: env, Stdout: s.Log, Stderr: s.Log}); err != nil {
			return fmt.Errorf("post_tag hook: %w", err)
		}
	}
	return nil
}

func (r *Releaser) logf(format string, args ...any) {
	if r.Log != nil {
		fmt.Fprintf(r.Log, format+"\n", args...)
	}
}

// --- Shared pending-release discovery & simple stale check ---

type pendingRelease struct {
	Tag     string
	Version string
	Commit  string
	Stale   bool
	Late    []changelog.Entry
	Reason  string
}

type pullLookupAPI interface {
	MergedPull(ctx context.Context, sha string) (*github.PullRequest, error)
	ClosedPulls(ctx context.Context, head, base string) ([]github.PullRequest, error)
}

func changelogVersion(ctx context.Context, repo *git.Repo, pkg config.Package, rev string, tags []string) (ver, tagName string, err error) {
	content, found, err := repo.ReadFile(ctx, rev, pkg.ChangelogFile)
	if err != nil || !found {
		return "", "", err
	}
	ver, found = changelog.Newest(string(content))
	if !found {
		return "", "", nil
	}
	return ver, TagPrefix(pkg, tags) + ver, nil
}

// locatePending finds the commit that introduced version into pkg's changelog.
// If it came from a merged release PR whose base fell behind with new user-facing
// commits, pending.Stale is set so gh bump release refuses and gh bump pr re-prepares.
func locatePending(ctx context.Context, repo *git.Repo, api pullLookupAPI, planner *Planner, cfg *config.Config, baseBranch string, pkg config.Package, rev, ver, tagName string) (*pendingRelease, error) {
	head, err := repo.Resolve(ctx, rev)
	if err != nil {
		return nil, err
	}
	p := &pendingRelease{Tag: tagName, Version: ver, Commit: head}

	// Find contiguous recent commits touching the changelog where newest == ver.
	history, err := repo.History(ctx, head, pkg.ChangelogFile, 50)
	if err != nil {
		return nil, err
	}
	var run []string
	for _, sha := range history {
		content, found, err := repo.ReadFile(ctx, sha, pkg.ChangelogFile)
		if err != nil {
			return nil, err
		}
		if !found {
			break
		}
		if newest, ok := changelog.Newest(string(content)); !ok || newest != ver {
			break
		}
		run = append(run, sha)
	}
	if len(run) == 0 {
		return p, nil
	}

	// Default to the earliest commit that introduced ver.
	p.Commit = run[len(run)-1]
	if api == nil || planner == nil {
		return p, nil
	}

	// Check recent changelog commits (most recent first) for a merged release PR.
	var (
		closed []github.PullRequest
		listed bool
		prBase string
	)
	for i, sha := range run {
		if i >= 5 {
			break
		}
		merged, err := api.MergedPull(ctx, sha)
		if err != nil {
			return nil, err
		}
		if merged == nil && baseBranch != "" {
			if !listed {
				closed, err = api.ClosedPulls(ctx, cfg.PullRequestBranch(baseBranch), baseBranch)
				if err != nil {
					return nil, err
				}
				listed = true
			}
			for k := range closed {
				if closed[k].Merged && closed[k].MergeCommit == sha {
					merged = &closed[k]
					break
				}
			}
		}
		if merged == nil {
			continue
		}
		st := parsePRState(merged.Body)
		if entry, ok := st.find(pkg.Path); ok && entry.Tag == tagName {
			p.Commit = sha
			prBase = st.Base
			break
		}
	}

	if prBase == "" {
		return p, nil
	}

	// Verify the PR base is still an ancestor and no user-facing commits landed in between.
	ok, err := repo.IsAncestor(ctx, prBase, p.Commit)
	if err != nil {
		return nil, err
	}
	if !ok {
		p.Stale = true
		p.Reason = "release PR base commit is no longer in branch history"
		return p, nil
	}

	changes, err := planner.Changes(ctx, prBase, p.Commit, PlanOptionsFor(cfg, pkg))
	if err != nil {
		return nil, err
	}
	late := slices.DeleteFunc(changes, func(e changelog.Entry) bool { return e.SHA == p.Commit })
	if len(late) > 0 {
		p.Stale = true
		p.Late = late
	}
	return p, nil
}
