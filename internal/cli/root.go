// Package cli implements the gh-bump command line interface.
package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/cli/go-gh/v2/pkg/repository"
	"github.com/spf13/cobra"

	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/github"
	"github.com/brc-dd/gh-bump/internal/release"
)

// GitHub is the full API surface used by CLI commands.
type GitHub interface {
	release.Enricher
	release.PRAPI
	release.ReleaseAPI
}

// Env injects external dependencies for testing.
type Env struct {
	Repository func(flag string) (github.Repo, error)
	GitHub     func(repo github.Repo) (GitHub, error)
	Now        func() time.Time
}

// DefaultEnv returns the production CLI environment using gh credentials.
func DefaultEnv() Env {
	return Env{
		Repository: func(flag string) (github.Repo, error) {
			var (
				r   repository.Repository
				err error
			)
			if flag != "" {
				r, err = repository.Parse(flag)
			} else {
				r, err = repository.Current()
			}
			if err != nil {
				return github.Repo{}, err
			}
			return github.Repo{Host: r.Host, Owner: r.Owner, Name: r.Name}, nil
		},
		GitHub: func(repo github.Repo) (GitHub, error) {
			return github.NewClient(repo, github.Options{})
		},
		Now: time.Now,
	}
}

// Main runs the CLI and returns the exit status code.
func Main() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := NewRootCmd(DefaultEnv()).ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "gh bump:", err)
		return 1
	}
	return 0
}

// NewRootCmd constructs the root Cobra command tree.
func NewRootCmd(env Env) *cobra.Command {
	root := &cobra.Command{
		Use:   "bump",
		Short: "Automate versioning, changelogs, release PRs, and GitHub releases",
		Long: `Automate versioning, changelogs, release pull requests, and GitHub releases.

gh bump is ecosystem-agnostic: versions live in git tags and your project's
manifests, the changelog is the release manifest, and publishing runs through
your own hook commands.`,
		Annotations: map[string]string{
			cobra.CommandDisplayNameAnnotation: "gh bump",
		},
		Version:       buildVersion(),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
	}
	root.SetVersionTemplate("gh-bump {{.Version}}\n")
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w\nRun '%s --help' for usage", err, cmd.CommandPath())
	})
	root.PersistentFlags().String("config", "", "Read configuration from `file` instead of .github/bump.yml")

	root.AddCommand(
		newVersionCmd(env),
		newChangelogCmd(env),
		newPRCmd(env),
		newReleaseCmd(env),
		newInitCmd(),
	)
	return root
}

// Version can be overridden at build time via -ldflags "-X github.com/brc-dd/gh-bump/internal/cli.Version=vX.Y.Z".
var Version string

func buildVersion() string {
	if Version != "" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

type accessMode int

const (
	accessLocal accessMode = iota
	accessLinked
	accessOnline
)

type session struct {
	repo   *git.Repo
	config *config.Config
	github GitHub
	remote github.Repo
}

var errRepoResolve = errors.New("repository resolution failed")

func openSession(cmd *cobra.Command, env Env, repoFlag string, mode accessMode) (*session, error) {
	repo, err := git.Open(cmd.Context(), "")
	if err != nil {
		return nil, err
	}
	cfgPath, err := cmd.Flags().GetString("config")
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(repo.Root(), cfgPath)
	if err != nil {
		return nil, err
	}
	s := &session{repo: repo, config: cfg}
	if mode == accessLocal {
		return s, nil
	}

	s.remote, err = env.Repository(repoFlag)
	if err != nil {
		if repoFlag != "" {
			return nil, fmt.Errorf("--repo: %w (%w)", err, errRepoResolve)
		}
		return nil, fmt.Errorf("%w (use --repo to specify [HOST/]OWNER/REPO) (%w)", err, errRepoResolve)
	}
	if mode == accessOnline {
		s.github, err = env.GitHub(s.remote)
		if err != nil {
			return nil, fmt.Errorf("%w\nRun `gh auth login` first", err)
		}
	}
	return s, nil
}

func (s *session) planner() *release.Planner {
	p := &release.Planner{Git: s.repo, Repo: s.remote}
	if s.github != nil {
		p.GitHub = s.github
	}
	return p
}

func (s *session) requireBranch(cmd *cobra.Command, flag, purpose string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	name, err := s.repo.CurrentBranch(cmd.Context())
	if err != nil {
		return "", err
	}
	if name == "" {
		if ref, ok := strings.CutPrefix(os.Getenv("GITHUB_REF"), "refs/heads/"); ok {
			name = ref
		}
	}
	if name == "" {
		return "", fmt.Errorf("no branch is checked out to %s; pass --base", purpose)
	}
	if strings.HasPrefix(name, "gh-readonly-queue/") {
		return "", fmt.Errorf("%s is a merge queue branch; run on pushes to the target branch instead", name)
	}
	return name, nil
}

func (s *session) currentBranch(cmd *cobra.Command) string {
	if name, err := s.repo.CurrentBranch(cmd.Context()); err == nil && name != "" {
		return name
	}
	if ref, ok := strings.CutPrefix(os.Getenv("GITHUB_REF"), "refs/heads/"); ok {
		return ref
	}
	return ""
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func setOutputs(pairs ...string) error {
	file := os.Getenv("GITHUB_OUTPUT")
	if file == "" {
		return nil
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	delim := "gh_bump_" + hex.EncodeToString(raw)

	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, "%s<<%s\n%s\n%s\n", pairs[i], delim, pairs[i+1], delim)
	}
	out, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := out.WriteString(b.String()); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
