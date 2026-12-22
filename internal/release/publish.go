package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/github"
	"github.com/brc-dd/gh-bump/internal/version"
)

// ReleaseAPI is the GitHub API subset needed to tag and publish releases.
type ReleaseAPI interface {
	Ref(ctx context.Context, ref string) (sha string, found bool, err error)
	CreateTag(ctx context.Context, tag, message, object string) (string, error)
	CreateRef(ctx context.Context, ref, sha string) error
	Contains(ctx context.Context, branch, sha string) (bool, error)
	WorkflowRuns(ctx context.Context, workflow, headSHA string) ([]github.WorkflowRun, error)
	ReleaseByTag(ctx context.Context, tag string) (*github.Release, error)
	CreateRelease(ctx context.Context, rel github.NewRelease) (*github.Release, error)
	UpdateRelease(ctx context.Context, id int64, update github.ReleaseUpdate) (*github.Release, error)
}

const (
	readyMarker          = "<!-- gh-bump:ready -->"
	maxReleaseBody       = 120000
	defaultAppearPoll    = 5 * time.Second
	defaultWaitPoll      = 15 * time.Second
	defaultAppearTimeout = 2 * time.Minute
)

// Releaser tags and publishes releases whose changelog sections have no tag yet.
type Releaser struct {
	Git           *git.Repo
	API           ReleaseAPI
	Planner       *Planner
	Config        *config.Config
	Repo          github.Repo
	Log           io.Writer
	PollInterval  time.Duration // optional override for testing
	AppearTimeout time.Duration // optional override for testing
}

// ReleaseOptions configures Releaser.Run.
type ReleaseOptions struct {
	Base      string
	Target    string
	Packages  []string
	Wait      []string
	SkipWait  bool
	SkipHooks bool
	DryRun    bool
}

// PublishedRelease describes one release created or completed by Releaser.Run.
type PublishedRelease struct {
	ID          int64  `json:"id,omitempty"`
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
		waited:    map[string]bool{},
	}
	for _, t := range tags {
		s.tags = append(s.tags, t.Name)
	}
	defer s.cleanup(context.WithoutCancel(ctx))

	// Group ready packages by tag so fixed groups sharing a tag_prefix create
	// one git tag and one GitHub Release while running every package's hooks.
	type tagBatch struct {
		tag     string
		version string
		parsed  version.Version
		pkgs    []config.Package
	}
	var batches []*tagBatch
	byTag := map[string]*tagBatch{}
	for _, pkg := range packages {
		ver, tagName, err := changelogVersion(ctx, s.Git, pkg, s.head, s.tags)
		if err != nil {
			if pkg.Name != "" {
				return nil, fmt.Errorf("%s: %w", pkg.Name, err)
			}
			return nil, err
		}
		if ver == "" {
			continue
		}
		parsed, err := version.Parse(ver)
		if err != nil {
			continue
		}
		b, ok := byTag[tagName]
		if !ok {
			b = &tagBatch{tag: tagName, version: ver, parsed: parsed}
			byTag[tagName] = b
			batches = append(batches, b)
		}
		b.pkgs = append(b.pkgs, pkg)
	}

	var released []PublishedRelease
	for _, b := range batches {
		rel, err := s.releaseBatch(ctx, b.tag, b.version, b.parsed, b.pkgs)
		if err != nil {
			if len(b.pkgs) == 1 && b.pkgs[0].Name != "" {
				err = fmt.Errorf("%s: %w", b.pkgs[0].Name, err)
			}
			return released, err
		}
		if rel != nil {
			released = append(released, *rel)
		}
	}
	return released, nil
}

type releaseRun struct {
	*Releaser
	opts      ReleaseOptions
	head      string
	tags      []string
	scratch   string
	checkouts map[string]string
	onBranch  map[string]bool
	waited    map[string]bool
	remoteTip string
}

func (s *releaseRun) releaseBatch(ctx context.Context, tagName, ver string, parsed version.Version, pkgs []config.Package) (*PublishedRelease, error) {
	primary := pkgs[0]

	commit, tagged, err := s.API.Ref(ctx, "tags/"+tagName)
	if err != nil {
		return nil, err
	}

	var draft *github.Release
	if tagged {
		if primary.Release.SkipGitHubRelease {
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
		content, found, err := s.Git.ReadFile(ctx, commit, primary.ChangelogFile)
		if err != nil || !found {
			return nil, err
		}
		if newest, ok := changelog.Newest(string(content)); !ok || newest != ver {
			return nil, nil
		}
	default:
		commit, err = locateReleaseCommit(ctx, s.Git, primary, s.head, ver)
		if err != nil {
			return nil, err
		}
		if err := s.verifyOnBranch(ctx, tagName, commit); err != nil {
			return nil, err
		}
	}

	if !s.opts.SkipWait {
		workflows := primary.Release.Wait
		if len(s.opts.Wait) > 0 {
			workflows = s.opts.Wait
		}
		if err := s.waitForWorkflows(ctx, workflows, commit); err != nil {
			return nil, err
		}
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
	var prevTag string
	if prev, ok := version.LatestTag(earlier, prefix, !parsed.IsPrerelease(), &parsed); ok {
		prevTag = prev
	}

	pkgNotes, body, err := s.buildReleaseNotes(ctx, pkgs, tagName, ver, prevTag)
	if err != nil {
		return nil, err
	}

	var allReleased []version.Version
	for _, t := range s.tags {
		if pt, ok := version.ParseTag(t); ok && pt.Prefix == prefix {
			allReleased = append(allReleased, pt.Version)
		}
	}
	latest := version.IsLatest(parsed, allReleased)
	if primary.Release.Latest != nil {
		latest = *primary.Release.Latest
	}
	channel := version.Channel(parsed, allReleased)
	if override := s.Config.Channel(s.opts.Base, primary); override != "" {
		channel = override
	}

	rel := &PublishedRelease{
		Package:     primary.Name,
		Path:        primary.Path,
		Tag:         tagName,
		Version:     ver,
		PreviousTag: prevTag,
		SHA:         commit,
		Prerelease:  parsed.IsPrerelease(),
		Latest:      latest,
		Channel:     channel,
		Draft:       primary.Release.Draft,
		Notes:       body,
	}
	if len(pkgs) > 1 {
		rel.Package, rel.Path = "", "."
	}

	if s.opts.DryRun {
		return rel, nil
	}

	s.logf("Releasing %s at %s", tagName, shortHash(commit))

	if !tagged {
		tagObj, err := s.API.CreateTag(ctx, tagName, tagName, commit)
		if err != nil {
			return nil, err
		}
		if err := s.API.CreateRef(ctx, "tags/"+tagName, tagObj); err != nil && !errors.Is(err, github.ErrAlreadyExists) {
			return nil, err
		}
	}
	if err := s.Git.CreateTag(ctx, tagName, commit); err != nil {
		s.logf("Warning: could not create local tag %s: %v", tagName, err)
	}

	if primary.Release.SkipGitHubRelease {
		if !s.opts.SkipHooks {
			for i, pkg := range pkgs {
				if err := s.runPostTagHooks(ctx, pkg, rel, pkgNotes[i]); err != nil {
					return nil, err
				}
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
			DiscussionCategory: primary.Release.DiscussionCategory,
		})
		if err != nil {
			return nil, err
		}
	}
	rel.URL = s.Repo.TagURL(tagName)

	if !s.opts.SkipHooks {
		for i, pkg := range pkgs {
			if err := s.runPostTagHooks(ctx, pkg, rel, pkgNotes[i]); err != nil {
				return nil, err
			}
		}
	}

	update := github.ReleaseUpdate{}
	if primary.Release.Draft {
		readyBody := strings.TrimSpace(draft.Body + "\n\n" + readyMarker)
		update.Body = &readyBody
	} else {
		published := false
		update.TagName = tagName
		update.Draft = &published
		update.MakeLatest = strconv.FormatBool(rel.Latest)
	}
	final, err := s.API.UpdateRelease(ctx, draft.ID, update)
	if err != nil {
		return nil, err
	}
	rel.ID = final.ID
	rel.URL = final.URL
	return rel, nil
}

func (s *releaseRun) buildReleaseNotes(ctx context.Context, pkgs []config.Package, tagName, ver, prevTag string) (perPkg []string, body string, err error) {
	perPkg = make([]string, len(pkgs))
	var mainBodies []string
	var fullParts []string

	for i, pkg := range pkgs {
		content, _, err := s.Git.ReadFile(ctx, s.head, pkg.ChangelogFile)
		if err != nil {
			return nil, "", err
		}
		notes, _ := changelog.Notes(string(content), ver)
		_, fullBody := changelog.SplitHeading(notes)
		perPkg[i] = fullBody

		mainOnly, _ := changelog.Find(string(content), ver)
		_, mainBody := changelog.SplitHeading(mainOnly)

		if len(pkgs) == 1 {
			fullParts = append(fullParts, fullBody)
			mainBodies = append(mainBodies, mainBody)
			continue
		}
		if fullBody != "" {
			label := pkg.Name
			if label == "" {
				label = pkg.Path
			}
			fullParts = append(fullParts, "## "+label+"\n\n"+fullBody)
		}
		if mainBody != "" {
			label := pkg.Name
			if label == "" {
				label = pkg.Path
			}
			mainBodies = append(mainBodies, "## "+label+"\n\n"+mainBody)
		}
	}

	var compareLine string
	if prevTag != "" {
		compareLine = "**Full Changelog**: " + s.Repo.CompareURL(prevTag, tagName)
	}

	joinBody := func(parts []string, extra ...string) string {
		var out []string
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		for _, e := range extra {
			if e = strings.TrimSpace(e); e != "" {
				out = append(out, e)
			}
		}
		return strings.Join(out, "\n\n")
	}

	body = joinBody(fullParts, compareLine)
	if len(body) <= maxReleaseBody {
		return perPkg, body, nil
	}

	var seeFull string
	if len(pkgs) == 1 {
		clURL := s.Repo.URL() + "/blob/" + tagName + "/" + pkgs[0].ChangelogFile
		seeFull = fmt.Sprintf("Release notes were shortened to fit GitHub's size limit. See [%s](%s) for the full changelog.", pkgs[0].ChangelogFile, clURL)
	} else {
		treeURL := s.Repo.URL() + "/tree/" + tagName
		seeFull = fmt.Sprintf("Release notes were shortened to fit GitHub's size limit. See the package changelogs at [%s](%s).", tagName, treeURL)
	}

	// First try keeping only the top release section (dropping nested pre-release notes).
	short := joinBody(mainBodies, seeFull, compareLine)
	if len(short) <= maxReleaseBody {
		return perPkg, short, nil
	}

	// Still too large: truncate on a line boundary and keep the footer links.
	footer := joinBody([]string{seeFull, compareLine})
	budget := maxReleaseBody - len(footer) - 2
	if budget <= 0 {
		return perPkg, footer, nil
	}
	trimmed := short[:min(len(short), budget)]
	if nl := strings.LastIndexByte(trimmed, '\n'); nl > 0 {
		trimmed = trimmed[:nl]
	}
	return perPkg, joinBody([]string{trimmed, footer}), nil
}

func (s *releaseRun) waitForWorkflows(ctx context.Context, workflows []string, commit string) error {
	var pending []string
	for _, wf := range workflows {
		key := wf + "@" + commit
		if s.waited[key] {
			continue
		}
		if _, found, err := s.Git.ReadFile(ctx, commit, ".github/workflows/"+wf); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("workflow .github/workflows/%s not found at %s", wf, shortHash(commit))
		}
		pending = append(pending, wf)
	}
	if len(pending) == 0 {
		return nil
	}

	selfRunID, _ := strconv.ParseInt(os.Getenv("GITHUB_RUN_ID"), 10, 64)
	appearTimeout := s.AppearTimeout
	if appearTimeout <= 0 {
		appearTimeout = defaultAppearTimeout
	}
	appearPoll := s.PollInterval
	if appearPoll <= 0 {
		appearPoll = defaultAppearPoll
	}
	waitPoll := s.PollInterval
	if waitPoll <= 0 {
		waitPoll = defaultWaitPoll
	}

	started := time.Now()
	logged := map[string]bool{}
	remaining := make(map[string]bool, len(pending))
	for _, wf := range pending {
		remaining[wf] = true
	}

	for len(remaining) > 0 {
		anyMissing := false
		for _, wf := range pending {
			if !remaining[wf] {
				continue
			}
			runs, err := s.API.WorkflowRuns(ctx, wf, commit)
			if err != nil {
				return err
			}
			run, ok := latestBranchRun(runs, selfRunID)
			if !ok {
				anyMissing = true
				if time.Since(started) >= appearTimeout {
					return fmt.Errorf("workflow %s has no run for %s after %s", wf, shortHash(commit), appearTimeout.Round(time.Second))
				}
				if !logged[wf] {
					s.logf("Waiting for workflow %s on %s...", wf, shortHash(commit))
					logged[wf] = true
				}
				continue
			}
			if run.Status != "completed" {
				if !logged[wf] {
					s.logf("Waiting for workflow %s on %s (%s): %s", wf, shortHash(commit), run.Status, run.URL)
					logged[wf] = true
				}
				continue
			}
			switch run.Conclusion {
			case "success", "neutral", "skipped":
				s.logf("Workflow %s passed (%s): %s", wf, run.Conclusion, run.URL)
				s.waited[wf+"@"+commit] = true
				delete(remaining, wf)
			default:
				return fmt.Errorf("workflow %s failed (%s): %s", wf, run.Conclusion, run.URL)
			}
		}
		if len(remaining) == 0 {
			return nil
		}
		delay := waitPoll
		if anyMissing {
			delay = appearPoll
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// latestBranchRun picks the newest non-PR workflow run for a commit, ignoring
// the caller's own run ID to prevent self-deadlock.
func latestBranchRun(runs []github.WorkflowRun, selfRunID int64) (github.WorkflowRun, bool) {
	var (
		best  github.WorkflowRun
		found bool
	)
	for _, r := range runs {
		if (selfRunID != 0 && r.ID == selfRunID) || r.Event == "pull_request" || r.Event == "pull_request_target" {
			continue
		}
		if !found || r.CreatedAt.After(best.CreatedAt) || (r.CreatedAt.Equal(best.CreatedAt) && r.ID > best.ID) {
			best, found = r, true
		}
	}
	return best, found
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

func (s *releaseRun) runPostTagHooks(ctx context.Context, pkg config.Package, rel *PublishedRelease, notes string) error {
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
	if _, err := notesFile.WriteString(notes + "\n"); err != nil {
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
		"GH_BUMP_PACKAGE=" + pkg.Name,
		"GH_BUMP_PACKAGE_PATH=" + pkg.Path,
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

// locateReleaseCommit finds the earliest commit in the contiguous top run of
// pkg's changelog history that carries ver.
func locateReleaseCommit(ctx context.Context, repo *git.Repo, pkg config.Package, rev, ver string) (string, error) {
	head, err := repo.Resolve(ctx, rev)
	if err != nil {
		return "", err
	}
	history, err := repo.History(ctx, head, pkg.ChangelogFile, 50)
	if err != nil {
		return "", err
	}
	commit := head
	for _, sha := range history {
		content, found, err := repo.ReadFile(ctx, sha, pkg.ChangelogFile)
		if err != nil {
			return "", err
		}
		if !found {
			break
		}
		if newest, ok := changelog.Newest(string(content)); !ok || newest != ver {
			break
		}
		commit = sha
	}
	return commit, nil
}
