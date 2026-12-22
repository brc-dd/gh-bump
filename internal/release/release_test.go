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
)

// fakeAPI is a minimal, self-contained in-memory GitHub fake for lifecycle tests.
type fakeAPI struct {
	refs       map[string]string
	trees      map[string][]github.TreeEntry
	blobs      map[string][]byte
	pulls      []*github.PullRequest
	releases   []*github.Release
	nextPR     int
	nextRelID  int64
	nextObjSeq int
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{
		refs:      map[string]string{},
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
	return sha, ok, nil
}
func (f *fakeAPI) CreateRef(_ context.Context, ref, sha string) error {
	if _, exists := f.refs[ref]; exists {
		return github.ErrAlreadyExists
	}
	f.refs[ref] = sha
	return nil
}
func (f *fakeAPI) UpdateRef(_ context.Context, ref, sha string, _ bool) error {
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
func (f *fakeAPI) FindPull(_ context.Context, head, base string) (*github.PullRequest, error) {
	for _, p := range f.pulls {
		if p.State == "open" && p.HeadRef == head && p.BaseRef == base {
			cp := *p
			return &cp, nil
		}
	}
	return nil, nil
}
func (f *fakeAPI) MergedPull(_ context.Context, sha string) (*github.PullRequest, error) {
	for _, p := range f.pulls {
		if p.Merged && p.MergeCommit == sha {
			cp := *p
			return &cp, nil
		}
	}
	return nil, nil
}
func (f *fakeAPI) ClosedPulls(_ context.Context, head, base string) ([]github.PullRequest, error) {
	var out []github.PullRequest
	for _, p := range f.pulls {
		if p.State == "closed" && p.HeadRef == head && p.BaseRef == base {
			out = append(out, *p)
		}
	}
	return out, nil
}
func (f *fakeAPI) CreatePull(_ context.Context, pull github.NewPull) (*github.PullRequest, error) {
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

	// 1. Open release PR.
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

	// 2. Run release.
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
	if api.refs["tags/v0.1.0"] != mergeSHA {
		t.Errorf("remote tag = %q, want %q", api.refs["tags/v0.1.0"], mergeSHA)
	}
	if len(api.releases) != 1 || api.releases[0].Draft {
		t.Errorf("expected published GitHub release, got %+v", api.releases)
	}
}

func TestStaleMergeRefused(t *testing.T) {
	ctx := context.Background()
	repo, dir := setupRepo(t)
	writeFile(t, filepath.Join(dir, "app.txt"), "v1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: first feature")
	baseSHA, _ := repo.Resolve(ctx, "HEAD")

	api := newFakeAPI()
	api.refs["heads/main"] = baseSHA
	cfg := &config.Config{}
	planner := &release.Planner{Git: repo, Repo: github.Repo{Owner: "acme", Name: "app"}}

	prRunner := &release.PRRunner{Git: repo, API: api, Planner: planner, Config: cfg}
	prRes, err := prRunner.Run(ctx, release.PROptions{Base: "main"})
	if err != nil {
		t.Fatal(err)
	}

	// Another feature lands on main before the release PR is merged.
	writeFile(t, filepath.Join(dir, "extra.txt"), "extra\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: late unannounced feature")

	// Merge the stale release PR on top.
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

	releaser := &release.Releaser{Git: repo, API: api, Planner: planner, Config: cfg, Repo: github.Repo{Owner: "acme", Name: "app"}}
	_, err = releaser.Run(ctx, release.ReleaseOptions{Base: "main"})
	if err == nil || !strings.Contains(err.Error(), "merged behind newer changes") {
		t.Fatalf("expected stale merge error, got %v", err)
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

	// Only core changes, with a breaking change + Release-As: 2.0.0.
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

	// 1. Create PR.
	res, err := prRunner.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res.Action != release.ActionCreated || res.Releases[0].Tag() != "v0.1.1" {
		t.Fatalf("step 1 = %+v, %v", res, err)
	}
	// 2. Re-run with no changes -> ActionUnchanged.
	res, err = prRunner.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res.Action != release.ActionUnchanged {
		t.Fatalf("step 2 = %s, %v; want unchanged", res.Action, err)
	}
	// 3. Add bump:major label -> updates PR to v1.0.0.
	api.pulls[0].Labels = append(api.pulls[0].Labels, "bump:major")
	res, err = prRunner.Run(ctx, release.PROptions{Base: "main", Now: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil || res.Action != release.ActionUpdated || res.Releases[0].Tag() != "v1.0.0" {
		t.Fatalf("step 3 = %s %v, %v; want updated v1.0.0", res.Action, res.Releases, err)
	}
	// 4. Revert the fix commit -> closes the PR.
	api.pulls[0].Labels = []string{"release"}
	runGit(t, dir, "revert", "--no-edit", fixSHA)
	revSHA, _ := repo.Resolve(ctx, "HEAD")
	api.refs["heads/main"] = revSHA
	res, err = prRunner.Run(ctx, release.PROptions{Base: "main"})
	if err != nil || res.Action != release.ActionClosed || api.pulls[0].State != "closed" {
		t.Fatalf("step 4 = %s state=%s, %v; want closed", res.Action, api.pulls[0].State, err)
	}
}
