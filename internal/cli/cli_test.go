package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brc-dd/gh-bump/internal/cli"
	"github.com/brc-dd/gh-bump/internal/github"
)

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	runGit(t, dir, "config", "tag.gpgsign", "false")
	return dir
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

func runCLI(t *testing.T, dir string, env cli.Env, args ...string) (string, string, error) {
	t.Helper()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	cmd := cli.NewRootCmd(env)
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err = cmd.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func testEnv() cli.Env {
	return cli.Env{
		Repository: func(string) (github.Repo, error) {
			return github.Repo{Owner: "acme", Name: "app"}, nil
		},
		Now: func() time.Time {
			return time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		},
	}
}

func TestVersionAndChangelogCommands(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, filepath.Join(dir, "package.json"), "{\n  \"name\": \"app\",\n  \"version\": \"0.1.0\"\n}\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: first release")
	runGit(t, dir, "tag", "v0.1.0")

	writeFile(t, filepath.Join(dir, "index.js"), "export const x = 1\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat: add x (#5)")

	out, _, err := runCLI(t, dir, testEnv(), "version")
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if strings.TrimSpace(out) != "0.2.0" {
		t.Errorf("version = %q, want 0.2.0", out)
	}

	out, _, err = runCLI(t, dir, testEnv(), "version", "--bump", "1.6.0")
	if err != nil || strings.TrimSpace(out) != "1.6.0" {
		t.Errorf("version --bump 1.6.0 = %q (%v)", out, err)
	}

	out, _, err = runCLI(t, dir, testEnv(), "version", "--bump", "prepatch")
	if err != nil || strings.TrimSpace(out) != "0.1.1-0" {
		t.Errorf("version --bump prepatch = %q (%v)", out, err)
	}

	out, _, err = runCLI(t, dir, testEnv(), "version", "--write", "--format", "json")
	if err != nil {
		t.Fatalf("version --write: %v", err)
	}
	var vers []map[string]any
	if err := json.Unmarshal([]byte(out), &vers); err != nil || len(vers) != 1 || vers[0]["next"] != "0.2.0" {
		t.Fatalf("version json = %s (%v)", out, err)
	}
	pkgJSON, _ := os.ReadFile(filepath.Join(dir, "package.json"))
	if !strings.Contains(string(pkgJSON), `"0.2.0"`) {
		t.Errorf("package.json not updated:\n%s", pkgJSON)
	}

	_, _, err = runCLI(t, dir, testEnv(), "changelog", "--offline", "--write")
	if err != nil {
		t.Fatalf("changelog --write: %v", err)
	}
	cl, err := os.ReadFile(filepath.Join(dir, "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cl), "## [0.2.0](https://github.com/acme/app/compare/v0.1.0...v0.2.0) (2026-08-01)") ||
		!strings.Contains(string(cl), "add x ([#5](https://github.com/acme/app/issues/5))") {
		t.Errorf("unexpected CHANGELOG.md:\n%s", cl)
	}

	out, _, err = runCLI(t, dir, testEnv(), "changelog", "--offline", "--format", "json")
	if err != nil {
		t.Fatalf("changelog json: %v", err)
	}
	var cls []map[string]any
	if err := json.Unmarshal([]byte(out), &cls); err != nil || len(cls) != 1 || cls[0]["bump"] != "minor" {
		t.Fatalf("changelog json = %s (%v)", out, err)
	}
}

func TestInitCommand(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, filepath.Join(dir, "packages/core/package.json"), `{"name":"core","version":"0.1.0"}`)
	writeFile(t, filepath.Join(dir, "packages/cli/package.json"), `{"name":"cli","version":"0.1.0"}`)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "chore: init")

	_, _, err := runCLI(t, dir, testEnv(), "init")
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, ".github/bump.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg), "packages/core: {}") || !strings.Contains(string(cfg), "packages/cli: {}") {
		t.Errorf("expected discovered packages in bump.yml:\n%s", cfg)
	}
	wf, err := os.ReadFile(filepath.Join(dir, ".github/workflows/bump.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wf), "brc-dd/gh-bump@") ||
		!strings.Contains(string(wf), "branches: [main]") ||
		!strings.Contains(string(wf), "types: [labeled, unlabeled]") {
		t.Errorf("unexpected workflow:\n%s", wf)
	}
}
