package release_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/github"
	"github.com/brc-dd/gh-bump/internal/release"
	"github.com/brc-dd/gh-bump/internal/version"
)

// fakeAPI is a minimal, self-contained in-memory GitHub fake for lifecycle tests.
type fakeAPI struct {
	refs         map[string]string
	tagObjs      map[string]string // tag object SHA -> commit SHA
	trees        map[string][]github.TreeEntry
	blobs        map[string][]byte
	pulls        []*github.PullRequest
	releases     []*github.Release
	workflowRuns func(workflow, sha string) ([]github.WorkflowRun, error)
	ops          []string
	nextPR       int
	nextRelID    int64
	nextObjSeq   int
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{
		refs:      map[string]string{},
		tagObjs:   map[string]string{},
		trees:     map[string][]github.TreeEntry{},
		blobs:     map[string][]byte{},
		nextPR:    1,
		nextRelID: 1,
	}
}

func (f *fakeAPI) nextOID(prefix string) string {
	f.nextObjSeq++
	return prefix + strings.Repeat("0", 39-len(prefix)) + string(rune('0'+f.nextObjSeq%10))
}

func (f *fakeAPI) Ref(_ context.Context, ref string) (string, bool, error) {
	sha, ok := f.refs[ref]
	if ok {
		if target, peeled := f.tagObjs[sha]; peeled {
			return target, true, nil
		}
	}
	return sha, ok, nil
}
func (f *fakeAPI) CreateTag(_ context.Context, _, _, object string) (string, error) {
	f.ops = append(f.ops, "CreateTag")
	tagSHA := f.nextOID("tag")
	f.tagObjs[tagSHA] = object
	return tagSHA, nil
}
func (f *fakeAPI) CreateRef(_ context.Context, ref, sha string) error {
	f.ops = append(f.ops, "CreateRef:"+ref)
	if _, exists := f.refs[ref]; exists {
		return github.ErrAlreadyExists
	}
	f.refs[ref] = sha
	return nil
}
func (f *fakeAPI) UpdateRef(_ context.Context, ref, sha string, _ bool) error {
	f.ops = append(f.ops, "UpdateRef:"+ref)
	f.refs[ref] = sha
	return nil
}
func (f *fakeAPI) CreateBlob(_ context.Context, content []byte) (string, error) {
	sum := sha256.Sum256(content)
	oid := hex.EncodeToString(sum[:20])
	f.blobs[oid] = append([]byte(nil), content...)
	return oid, nil
}
func (f *fakeAPI) CreateTree(_ context.Context, baseTree string, entries []github.TreeEntry) (string, error) {
	h := sha256.New()
	fmt.Fprintln(h, baseTree)
	for _, e := range entries {
		fmt.Fprintf(h, "%s %s %s\n", e.Mode, e.Path, e.SHA)
	}
	oid := hex.EncodeToString(h.Sum(nil)[:20])
	f.trees[oid] = entries
	return oid, nil
}
func (f *fakeAPI) CreateCommit(_ context.Context, _, _ string, _ []string) (string, error) {
	return f.nextOID("cmit"), nil
}
func (f *fakeAPI) Contains(_ context.Context, _, _ string) (bool, error) { return true, nil }
func (f *fakeAPI) WorkflowRuns(_ context.Context, workflow, sha string) ([]github.WorkflowRun, error) {
	if f.workflowRuns != nil {
		return f.workflowRuns(workflow, sha)
	}
	return nil, nil
}
func (f *fakeAPI) FindPull(_ context.Context, head, base string) (*github.PullRequest, error) {
	for _, p := range f.pulls {
		if p.State == "open" && p.HeadRef == head && p.BaseRef == base {
			cp := *p
			return &cp, nil
		}
	}
	return nil, nil
}
func (f *fakeAPI) CreatePull(_ context.Context, pull github.NewPull) (*github.PullRequest, error) {
	f.ops = append(f.ops, "CreatePull")
	pr := &github.PullRequest{
		Number:  f.nextPR,
		URL:     "https://github.com/acme/app/pull/1",
		Title:   pull.Title,
		Body:    pull.Body,
		State:   "open",
		Draft:   pull.Draft,
		HeadRef: pull.Head,
		HeadSHA: f.refs["heads/"+pull.Head],
		BaseRef: pull.Base,
	}
	f.nextPR++
	f.pulls = append(f.pulls, pr)
	cp := *pr
	return &cp, nil
}
func (f *fakeAPI) UpdatePull(_ context.Context, number int, update github.PullUpdate) (*github.PullRequest, error) {
	f.ops = append(f.ops, "UpdatePull")
	for _, p := range f.pulls {
		if p.Number != number {
			continue
		}
		if update.Title != nil {
			p.Title = *update.Title
		}
		if update.Body != nil {
			p.Body = *update.Body
		}
		if update.State != nil {
			p.State = *update.State
		}
		cp := *p
		return &cp, nil
	}
	return nil, nil
}
func (f *fakeAPI) AddLabels(_ context.Context, number int, labels []string) error {
	for _, p := range f.pulls {
		if p.Number == number {
			p.Labels = append(p.Labels, labels...)
		}
	}
	return nil
}
func (f *fakeAPI) Comment(_ context.Context, _ int, _ string) error { return nil }
func (f *fakeAPI) ReleaseByTag(_ context.Context, tag string) (*github.Release, error) {
	for _, r := range f.releases {
		if r.TagName == tag {
			cp := *r
			return &cp, nil
		}
	}
	return nil, nil
}
func (f *fakeAPI) CreateRelease(_ context.Context, rel github.NewRelease) (*github.Release, error) {
	f.ops = append(f.ops, "CreateRelease")
	r := &github.Release{
		ID:         f.nextRelID,
		TagName:    rel.TagName,
		Name:       rel.Name,
		Body:       rel.Body,
		URL:        "https://github.com/acme/app/releases/tag/" + rel.TagName,
		Draft:      rel.Draft,
		Prerelease: rel.Prerelease,
		Target:     rel.Target,
	}
	f.nextRelID++
	f.releases = append(f.releases, r)
	cp := *r
	return &cp, nil
}
func (f *fakeAPI) UpdateRelease(_ context.Context, id int64, update github.ReleaseUpdate) (*github.Release, error) {
	f.ops = append(f.ops, "UpdateRelease")
	for _, r := range f.releases {
		if r.ID != id {
			continue
		}
		if update.Body != nil {
			r.Body = *update.Body
		}
		if update.Draft != nil {
			r.Draft = *update.Draft
		}
		cp := *r
		return &cp, nil
	}
	return nil, nil
}

func setupRepo(t *testing.T) (*git.Repo, string) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	runGit(t, dir, "config", "tag.gpgsign", "false")
	repo, err := git.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return repo, dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPRAndReleaseFullLifecycle(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "package.json"), "{\n  \"name\": \"app\",\n  \"version\": \"0.1.0\"\n}\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: initial feature")

	head, _ := repo.Resolve(ctx, "HEAD")
	api := newFakeAPI()
	api.refs["heads/main"] = head

	cfg := &config.Config{
		Hooks: config.Hooks{
			PostTag: []string{`echo "published $GH_BUMP_TAG on $GH_BUMP_CHANNEL"`},
		},
	}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}

	var prLog bytes.Buffer
	prRunner := &release.PRRunner{Git: repo, API: api, Planner: planner, Config: cfg, Log: &prLog}
	prRes, err := prRunner.Run(ctx, release.PROptions{
		Base: "main",
		Now:  time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("PRRunner.Run: %v", err)
	}
	if prRes.Action != release.ActionCreated || prRes.Title != "chore: release v0.1.0" {
		t.Fatalf("unexpected PR result: action=%s title=%q", prRes.Action, prRes.Title)
	}

	// Simulate merging the release PR commit onto main.
	for _, tree := range api.trees {
		for _, e := range tree {
			writeFile(t, filepath.Join(dir, filepath.FromSlash(e.Path)), string(api.blobs[e.SHA]))
		}
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", prRes.Title)
	mergeSHA, _ := repo.Resolve(ctx, "HEAD")
	api.refs["heads/main"] = mergeSHA
	api.pulls[0].State = "closed"
	api.pulls[0].Merged = true
	api.pulls[0].MergeCommit = mergeSHA

	var relLog bytes.Buffer
	releaser := &release.Releaser{
		Git: repo, API: api, Planner: planner, Config: cfg,
		Repo: github.Repo{Owner: "acme", Name: "app"}, Log: &relLog,
	}
	published, err := releaser.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err != nil {
		t.Fatalf("Releaser.Run: %v", err)
	}
	if len(published) != 1 || published[0].Tag != "v0.1.0" || published[0].Channel != "latest" || !published[0].Latest {
		t.Fatalf("unexpected published release: %+v", published)
	}
	if !strings.Contains(relLog.String(), "published v0.1.0 on latest") {
		t.Errorf("post_tag hook output missing:\n%s", relLog.String())
	}
	if gotTag, ok, _ := api.Ref(ctx, "tags/v0.1.0"); !ok || gotTag != mergeSHA {
		t.Errorf("remote tag = %q (%v), want %q", gotTag, ok, mergeSHA)
	}
	if _, isAnnotated := api.tagObjs[api.refs["tags/v0.1.0"]]; !isAnnotated {
		t.Errorf("expected annotated tag object for v0.1.0, got ref %q", api.refs["tags/v0.1.0"])
	}
	if len(api.releases) != 1 || api.releases[0].Draft {
		t.Errorf("expected published GitHub release, got %+v", api.releases)
	}
	if !strings.Contains(prRes.Body, "blob/gh-bump/release/main/CHANGELOG.md") {
		t.Errorf("expected minimal PR body linking to CHANGELOG.md:\n%s", prRes.Body)
	}
}

func TestPRUpdateOrderAndForcedBumpPersistence(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "app.txt"), "v1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: init")
	runGit(t, dir, "tag", "v1.0.0")

	writeFile(t, filepath.Join(dir, "app.txt"), "v2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "chore: internal cleanup")
	head, _ := repo.Resolve(ctx, "HEAD")

	api := newFakeAPI()
	api.refs["heads/main"] = head
	cfg := &config.Config{}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}
	prRunner := &release.PRRunner{Git: repo, API: api, Planner: planner, Config: cfg}

	// Force minor bump (1.1.0) on chore-only commits.
	res, err := prRunner.Run(ctx, release.PROptions{
		Base: "main",
		Bump: version.Bump{Level: version.Minor},
		Now:  time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || res.Action != release.ActionCreated || res.Releases[0].Tag() != "v1.1.0" {
		t.Fatalf("forced create = %+v, %v", res, err)
	}

	// Subsequent push with a fix without --bump must preserve 1.1.0 and edit PR before pushing.
	writeFile(t, filepath.Join(dir, "app.txt"), "v3\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix: small bug")
	head2, _ := repo.Resolve(ctx, "HEAD")
	api.refs["heads/main"] = head2
	api.ops = nil

	res, err = prRunner.Run(ctx, release.PROptions{
		Base: "main",
		Now:  time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || res.Action != release.ActionUpdated || res.Releases[0].Tag() != "v1.1.0" {
		t.Fatalf("preserved bump = %+v, %v; want v1.1.0", res, err)
	}
	updateIdx, pushIdx := -1, -1
	for i, op := range api.ops {
		if op == "UpdatePull" && updateIdx < 0 {
			updateIdx = i
		}
		if strings.HasPrefix(op, "UpdateRef:") && pushIdx < 0 {
			pushIdx = i
		}
	}
	if updateIdx < 0 || pushIdx < 0 || updateIdx > pushIdx {
		t.Errorf("expected UpdatePull before UpdateRef, ops = %v", api.ops)
	}
}

func TestDependsOnAndSharedTagFixedGroupAndGlobs(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "packages/core/package.json"), `{"name":"core","version":"0.1.0"}`+"\n")
	writeFile(t, filepath.Join(dir, "packages/algolia/package.json"), `{"name":"algolia","version":"0.1.0"}`+"\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: init")
	runGit(t, dir, "tag", "core@0.1.0")
	runGit(t, dir, "tag", "algolia@0.1.0")

	writeFile(t, filepath.Join(dir, "packages/core/index.js"), "export const x = 1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix: fix core")

	cfg, err := config.Parse([]byte(`
packages:
  packages/core: {}
  packages/algolia:
    depends_on: [core]
`), "bump.yml")
	if err != nil {
		t.Fatal(err)
	}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "vp"}}
	plans, err := planner.PlanWorkspace(ctx, cfg, cfg.ResolvePackages(), release.WorkspaceOptions{
		Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("PlanWorkspace: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected core and algolia planned, got %d", len(plans))
	}
	if plans[0].Package.Name != "algolia" || plans[0].Version() != "0.1.1" ||
		!strings.Contains(plans[0].Plan.Latest().Markdown, "Updated dependency **core** to 0.1.1") {
		t.Errorf("algolia plan = %+v\n%s", plans[0].Version(), plans[0].Plan.Latest().Markdown)
	}

	// Test globs in files + shared-tag fixed group release.
	cfgGlob, err := config.Parse([]byte(`
files:
  - "packages/*/package.json"
`), "bump.yml")
	if err != nil {
		t.Fatal(err)
	}
	written, total, err := release.WriteVersionFiles(dir, cfgGlob.ResolvePackages()[0], "0.2.0")
	if err != nil || total != 2 || len(written) != 2 {
		t.Fatalf("WriteVersionFiles glob = written:%v total:%d err:%v", written, total, err)
	}

	// Shared-tag fixed group: single annotated tag + single combined GitHub Release.
	repo2, dir2 := setupRepo(t)
	writeFile(t, filepath.Join(dir2, "packages/a/package.json"), `{"name":"a","version":"1.0.0"}`+"\n")
	writeFile(t, filepath.Join(dir2, "packages/b/package.json"), `{"name":"b","version":"1.0.0"}`+"\n")
	runGit(t, dir2, "add", ".")
	runGit(t, dir2, "commit", "-m", "feat: init")
	runGit(t, dir2, "tag", "v1.0.0")
	writeFile(t, filepath.Join(dir2, "packages/a/index.js"), "export const a = 2\n")
	runGit(t, dir2, "add", ".")
	runGit(t, dir2, "commit", "-m", "feat: update a")

	cfgShared, err := config.Parse([]byte(`
packages:
  packages/a: {}
  packages/b: {}
groups:
  - name: all
    mode: fixed
    tag_prefix: v
    packages: ["packages/*"]
`), "bump.yml")
	if err != nil {
		t.Fatal(err)
	}
	head2, _ := repo2.Resolve(ctx, "HEAD")
	api2 := newFakeAPI()
	api2.refs["heads/main"] = head2
	planner2 := &release.Planner{Git: repo2, Repo: github.Repo{Owner: "acme", Name: "mdit"}}
	pr2 := &release.PRRunner{Git: repo2, API: api2, Planner: planner2, Config: cfgShared}
	res2, err := pr2.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res2.Title != "chore: release v1.1.0" {
		t.Fatalf("shared-tag PR = %+v, %v", res2, err)
	}
	for _, tree := range api2.trees {
		for _, e := range tree {
			writeFile(t, filepath.Join(dir2, filepath.FromSlash(e.Path)), string(api2.blobs[e.SHA]))
		}
	}
	runGit(t, dir2, "add", ".")
	runGit(t, dir2, "commit", "-m", res2.Title)
	merge2, _ := repo2.Resolve(ctx, "HEAD")
	api2.refs["heads/main"] = merge2

	rel2 := &release.Releaser{Git: repo2, API: api2, Planner: planner2, Config: cfgShared, Repo: github.Repo{Owner: "acme", Name: "mdit"}}
	pubs, err := rel2.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err != nil || len(pubs) != 1 || pubs[0].Tag != "v1.1.0" {
		t.Fatalf("shared-tag release = %+v, %v", pubs, err)
	}
	if len(api2.releases) != 1 || !strings.Contains(api2.releases[0].Body, "**Full Changelog**: https://github.com/acme/mdit/compare/v1.0.0...v1.1.0") {
		t.Errorf("unexpected shared-tag GitHub release: %+v", api2.releases)
	}
}

func TestReleaseWaitWorkflows(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, ".github/workflows/test.yaml"), "name: Test\n")
	writeFile(t, filepath.Join(dir, "CHANGELOG.md"), "# Changelog\n\n## 1.0.0 (2026-07-01)\n\n### Features\n\n- init\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "chore: release v1.0.0")
	head, _ := repo.Resolve(ctx, "HEAD")

	t.Setenv("GITHUB_RUN_ID", "999")

	// Sequence: 1st poll has only a PR run + self run (ignored) -> 2nd poll in_progress -> 3rd poll completed/success.
	calls := 0
	api := newFakeAPI()
	api.refs["heads/main"] = head
	api.workflowRuns = func(wf, sha string) ([]github.WorkflowRun, error) {
		calls++
		switch calls {
		case 1:
			return []github.WorkflowRun{
				{ID: 999, Status: "in_progress", Event: "push"},
				{ID: 50, Status: "completed", Conclusion: "success", Event: "pull_request"},
			}, nil
		case 2:
			return []github.WorkflowRun{
				{ID: 100, Status: "in_progress", Event: "push", URL: "https://github.com/acme/app/actions/runs/100"},
			}, nil
		default:
			return []github.WorkflowRun{
				{ID: 100, Status: "completed", Conclusion: "success", Event: "push", URL: "https://github.com/acme/app/actions/runs/100"},
			}, nil
		}
	}

	cfg := &config.Config{Release: config.Release{Wait: []string{"test.yaml"}}}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}
	releaser := &release.Releaser{
		Git: repo, API: api, Planner: planner, Config: cfg,
		Repo:          github.Repo{Owner: "acme", Name: "app"},
		PollInterval:  time.Millisecond,
		AppearTimeout: time.Second,
	}

	pubs, err := releaser.Run(ctx, release.ReleaseOptions{Base: "main", DryRun: true})
	if err != nil || len(pubs) != 1 || calls < 3 {
		t.Fatalf("dry-run wait = %+v, calls=%d, err=%v", pubs, calls, err)
	}

	// Failing workflow aborts release before tagging.
	api.workflowRuns = func(wf, sha string) ([]github.WorkflowRun, error) {
		return []github.WorkflowRun{
			{ID: 200, Status: "completed", Conclusion: "failure", Event: "push", URL: "https://github.com/acme/app/actions/runs/200"},
		}, nil
	}
	if _, err := releaser.Run(ctx, release.ReleaseOptions{Base: "main"}); err == nil || !strings.Contains(err.Error(), "workflow test.yaml failed") {
		t.Fatalf("expected workflow failure error, got %v", err)
	}
	if _, tagged := api.refs["tags/v1.0.0"]; tagged {
		t.Fatal("tag must not be created when waited workflow fails")
	}

	// Missing workflow file fails fast.
	if _, err := releaser.Run(ctx, release.ReleaseOptions{Base: "main", Wait: []string{"missing.yaml"}}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing workflow error, got %v", err)
	}

	// SkipWait bypasses failing workflow.
	if pubs, err := releaser.Run(ctx, release.ReleaseOptions{Base: "main", SkipWait: true, DryRun: true}); err != nil || len(pubs) != 1 {
		t.Fatalf("SkipWait = %+v, err=%v", pubs, err)
	}
}

func TestReleaseSkipsTaggedWithoutReleaseAndResumesDrafts(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "CHANGELOG.md"), "# Changelog\n\n## 1.2.1 (2024-05-01)\n\n### Bug Fixes\n\n- legacy fix\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "chore: release v1.2.1")
	legacySHA, _ := repo.Resolve(ctx, "HEAD")
	runGit(t, dir, "tag", "v1.2.1")

	// Pre-existing tag with no GitHub Release must be skipped — never waited on,
	// released, or hooked even if CHANGELOG.md matches.
	api := newFakeAPI()
	api.refs["heads/main"] = legacySHA
	api.refs["tags/v1.2.1"] = legacySHA
	cfg := &config.Config{
		Release: config.Release{Wait: []string{"test.yaml"}},
		Hooks:   config.Hooks{PostTag: []string{"exit 1"}},
	}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}
	releaser := &release.Releaser{Git: repo, API: api, Planner: planner, Config: cfg, Repo: github.Repo{Owner: "acme", Name: "app"}}

	pubs, err := releaser.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err != nil {
		t.Fatalf("unexpected error for legacy tag without GitHub Release: %v", err)
	}
	if len(pubs) != 0 || len(api.releases) != 0 {
		t.Fatalf("expected legacy tag to be skipped, got pubs=%+v releases=%+v", pubs, api.releases)
	}

	// Fresh release creates draft release before creating the git tag.
	writeFile(t, filepath.Join(dir, "CHANGELOG.md"), "# Changelog\n\n## 1.2.2 (2026-07-01)\n\n### Bug Fixes\n\n- new fix\n\n## 1.2.1 (2024-05-01)\n\n### Bug Fixes\n\n- legacy fix\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "chore: release v1.2.2")
	head, _ := repo.Resolve(ctx, "HEAD")

	api2 := newFakeAPI()
	api2.refs["heads/main"] = head
	cfg2 := &config.Config{}
	releaser2 := &release.Releaser{Git: repo, API: api2, Planner: planner, Config: cfg2, Repo: github.Repo{Owner: "acme", Name: "app"}}
	pubs, err = releaser2.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err != nil || len(pubs) != 1 || pubs[0].Tag != "v1.2.2" {
		t.Fatalf("fresh release = %+v, err=%v", pubs, err)
	}
	createRelIdx, createTagIdx, createRefIdx, updateRelIdx := -1, -1, -1, -1
	for i, op := range api2.ops {
		switch op {
		case "CreateRelease":
			createRelIdx = i
		case "CreateTag":
			createTagIdx = i
		case "CreateRef:tags/v1.2.2":
			createRefIdx = i
		case "UpdateRelease":
			updateRelIdx = i
		}
	}
	if createRelIdx < 0 || createTagIdx < 0 || createRefIdx < 0 || updateRelIdx < 0 ||
		!(createRelIdx < createTagIdx && createTagIdx < createRefIdx && createRefIdx < updateRelIdx) {
		t.Errorf("expected CreateRelease < CreateTag < CreateRef < UpdateRelease, ops=%v", api2.ops)
	}

	// Recovery 1: crash after CreateRelease and before CreateRef reuses the draft.
	api3 := newFakeAPI()
	api3.refs["heads/main"] = head
	api3.releases = append(api3.releases, &github.Release{ID: 7, TagName: "v1.2.2", Draft: true, Body: "notes"})
	releaser3 := &release.Releaser{Git: repo, API: api3, Planner: planner, Config: cfg2, Repo: github.Repo{Owner: "acme", Name: "app"}}
	pubs, err = releaser3.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err != nil || len(pubs) != 1 || pubs[0].ID != 7 || len(api3.releases) != 1 || api3.releases[0].Draft {
		t.Fatalf("draft-before-tag recovery = pubs:%+v releases:%+v err:%v", pubs, api3.releases, err)
	}

	// Recovery 2: crash after CreateRef (e.g. failed post_tag hook) resumes draft.
	api4 := newFakeAPI()
	api4.refs["heads/main"] = head
	api4.refs["tags/v1.2.2"] = head
	api4.releases = append(api4.releases, &github.Release{ID: 9, TagName: "v1.2.2", Draft: true, Body: "notes"})
	releaser4 := &release.Releaser{Git: repo, API: api4, Planner: planner, Config: cfg2, Repo: github.Repo{Owner: "acme", Name: "app"}}
	pubs, err = releaser4.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err != nil || len(pubs) != 1 || pubs[0].ID != 9 || api4.releases[0].Draft {
		t.Fatalf("tagged-draft recovery = pubs:%+v releases:%+v err:%v", pubs, api4.releases, err)
	}
}

func TestMonorepoFixedGroupAndReleaseAs(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "packages/core/index.js"), "export const a = 1\n")
	writeFile(t, filepath.Join(dir, "packages/cli/index.js"), "export const b = 1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: initial")
	runGit(t, dir, "tag", "core@1.0.0")
	runGit(t, dir, "tag", "cli@1.0.0")

	writeFile(t, filepath.Join(dir, "packages/core/index.js"), "export const a = 2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: new api\n\nRelease-As: 2.0.0")

	cfg, err := config.Parse([]byte(`
packages:
  packages/core: {}
  packages/cli: {}
groups:
  - name: sdk
    mode: fixed
    packages: ["packages/*"]
`), "bump.yml")
	if err != nil {
		t.Fatal(err)
	}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "mono"}}
	plans, err := planner.PlanWorkspace(ctx, cfg, cfg.ResolvePackages(), release.WorkspaceOptions{})
	if err != nil {
		t.Fatalf("PlanWorkspace: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected both fixed-group packages planned, got %d", len(plans))
	}
	for _, pp := range plans {
		if pp.Version() != "2.0.0" {
			t.Errorf("%s version = %s, want 2.0.0", pp.Package.Name, pp.Version())
		}
	}
}

func TestMonorepoLinkedGroup(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "packages/a/index.js"), "1\n")
	writeFile(t, filepath.Join(dir, "packages/b/index.js"), "1\n")
	writeFile(t, filepath.Join(dir, "packages/c/index.js"), "1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: init")
	runGit(t, dir, "tag", "a@1.0.0")
	runGit(t, dir, "tag", "b@1.0.0")
	runGit(t, dir, "tag", "c@1.0.0")

	// a gets minor, b gets patch, c has no changes.
	writeFile(t, filepath.Join(dir, "packages/a/index.js"), "2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: add a feature")
	writeFile(t, filepath.Join(dir, "packages/b/index.js"), "2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix: patch b")

	cfg, err := config.Parse([]byte(`
packages:
  packages/a: {}
  packages/b: {}
  packages/c: {}
groups:
  - name: suite
    mode: linked
    packages: ["packages/*"]
`), "bump.yml")
	if err != nil {
		t.Fatal(err)
	}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "mono"}}
	plans, err := planner.PlanWorkspace(ctx, cfg, cfg.ResolvePackages(), release.WorkspaceOptions{})
	if err != nil {
		t.Fatalf("PlanWorkspace: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 changed packages in linked group, got %d", len(plans))
	}
	for _, pp := range plans {
		if pp.Version() != "1.1.0" {
			t.Errorf("%s version = %s, want 1.1.0", pp.Package.Name, pp.Version())
		}
	}
}

func TestMaintenanceBranchChannelAndPrerelease(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "app.txt"), "1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: v1")
	runGit(t, dir, "tag", "v1.0.0")

	// Branch release/1.x off v1.0.0, while main advances to v2.0.0.
	runGit(t, dir, "branch", "release/1.x")
	writeFile(t, filepath.Join(dir, "app.txt"), "2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat!: v2")
	runGit(t, dir, "tag", "v2.0.0")

	// Switch to maintenance branch and add a backported security fix.
	runGit(t, dir, "checkout", "release/1.x")
	writeFile(t, filepath.Join(dir, "app.txt"), "1-fix\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix: security patch")

	head, _ := repo.Resolve(ctx, "HEAD")
	api := newFakeAPI()
	api.refs["heads/release/1.x"] = head
	api.refs["tags/v1.0.0"] = head
	api.refs["tags/v2.0.0"] = head

	cfg := &config.Config{}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}
	prRunner := &release.PRRunner{Git: repo, API: api, Planner: planner, Config: cfg}
	prRes, err := prRunner.Run(ctx, release.PROptions{Base: "release/1.x"})
	if err != nil {
		t.Fatalf("PRRunner on maintenance branch: %v", err)
	}
	if prRes.Releases[0].Tag() != "v1.0.1" {
		t.Fatalf("maintenance tag = %s, want v1.0.1", prRes.Releases[0].Tag())
	}

	// Merge and release on maintenance branch: latest=false, channel=latest-1.
	for _, tree := range api.trees {
		for _, e := range tree {
			writeFile(t, filepath.Join(dir, filepath.FromSlash(e.Path)), string(api.blobs[e.SHA]))
		}
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", prRes.Title)
	mergeSHA, _ := repo.Resolve(ctx, "HEAD")
	api.refs["heads/release/1.x"] = mergeSHA
	api.pulls[0].State = "closed"
	api.pulls[0].Merged = true
	api.pulls[0].MergeCommit = mergeSHA

	releaser := &release.Releaser{Git: repo, API: api, Planner: planner, Config: cfg, Repo: github.Repo{Owner: "acme", Name: "app"}}
	pubs, err := releaser.Run(ctx, release.ReleaseOptions{Base: "release/1.x"})
	if err != nil {
		t.Fatalf("Releaser on maintenance branch: %v", err)
	}
	if len(pubs) != 1 || pubs[0].Tag != "v1.0.1" || pubs[0].Latest || pubs[0].Channel != "latest-1" {
		t.Fatalf("maintenance release = %+v, want v1.0.1 latest=false channel=latest-1", pubs)
	}
}

func TestPRLabelIdempotencyAndCloseOnRevert(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "app.txt"), "0\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: base")
	runGit(t, dir, "tag", "v0.1.0")

	writeFile(t, filepath.Join(dir, "app.txt"), "1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix: bug")
	fixSHA, _ := repo.Resolve(ctx, "HEAD")

	api := newFakeAPI()
	api.refs["heads/main"] = fixSHA
	cfg := &config.Config{PullRequest: config.PullRequest{Labels: []string{"release"}}}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}
	prRunner := &release.PRRunner{Git: repo, API: api, Planner: planner, Config: cfg}

	res, err := prRunner.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res.Action != release.ActionCreated || res.Releases[0].Tag() != "v0.1.1" {
		t.Fatalf("create PR = %+v, %v", res, err)
	}
	res, err = prRunner.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res.Action != release.ActionUnchanged {
		t.Fatalf("idempotent PR = %s, %v; want unchanged", res.Action, err)
	}
	api.pulls[0].Labels = append(api.pulls[0].Labels, "bump:major")
	res, err = prRunner.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res.Action != release.ActionUpdated || res.Releases[0].Tag() != "v1.0.0" {
		t.Fatalf("labeled PR = %s %v, %v; want updated v1.0.0", res.Action, res.Releases, err)
	}
	api.pulls[0].Labels = []string{"release"}
	runGit(t, dir, "revert", "--no-edit", fixSHA)
	revSHA, _ := repo.Resolve(ctx, "HEAD")
	api.refs["heads/main"] = revSHA
	res, err = prRunner.Run(ctx, release.PROptions{Base: "main"})
	if err != nil || res.Action != release.ActionClosed || api.pulls[0].State != "closed" {
		t.Fatalf("reverted PR = %s state=%s, %v; want closed", res.Action, api.pulls[0].State, err)
	}
}
