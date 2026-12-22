package git_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/brc-dd/gh-bump/internal/git"
)

func initTestRepo(t *testing.T) (*git.Repo, string) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	runGit(t, dir, "config", "tag.gpgsign", "false")

	writeFile(t, filepath.Join(dir, "README.md"), "# demo\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: initial commit")

	repo, err := git.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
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

func TestRepoLogTagsAndWorktree(t *testing.T) {
	ctx := context.Background()
	repo, dir := initTestRepo(t)

	branch, err := repo.CurrentBranch(ctx)
	if err != nil || branch != "main" {
		t.Fatalf("CurrentBranch = %q, %v; want main", branch, err)
	}
	head, err := repo.Resolve(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateTag(ctx, "v0.1.0", head); err != nil {
		t.Fatal(err)
	}
	// Idempotent tag on same commit.
	if err := repo.CreateTag(ctx, "v0.1.0", head); err != nil {
		t.Fatalf("idempotent CreateTag failed: %v", err)
	}

	writeFile(t, filepath.Join(dir, "app.go"), "package main\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix: add app")

	commits, err := repo.Log(ctx, git.LogOptions{To: "HEAD", Exclude: []string{"v0.1.0"}})
	if err != nil || len(commits) != 1 || commits[0].Message != "fix: add app" {
		t.Fatalf("Log = %+v, %v", commits, err)
	}

	tags, err := repo.Tags(ctx, "HEAD")
	if err != nil || len(tags) != 1 || tags[0].Name != "v0.1.0" {
		t.Fatalf("Tags = %+v, %v", tags, err)
	}

	// Scratch worktree diff.
	wtDir := filepath.Join(t.TempDir(), "wt")
	wt, err := repo.AddWorktree(ctx, wtDir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	defer repo.RemoveWorktree(ctx, wt.Root())

	writeFile(t, filepath.Join(wt.Root(), "CHANGELOG.md"), "# Changelog\n")
	changes, err := wt.Changes(ctx, "HEAD")
	if err != nil || len(changes) != 1 || changes[0].Path != "CHANGELOG.md" {
		t.Fatalf("Changes = %+v, %v", changes, err)
	}
	blob, err := wt.ReadBlob(ctx, changes[0].Blob)
	if err != nil || string(blob) != "# Changelog\n" {
		t.Fatalf("ReadBlob = %q, %v", blob, err)
	}
}
