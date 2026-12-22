// Package git is a thin wrapper around the git CLI.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrNotFound is returned when a revision does not resolve to a commit.
var ErrNotFound = errors.New("revision not found")

// Error describes a failed git command.
type Error struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	cmd := "git"
	if len(e.Args) > 0 {
		cmd += " " + e.Args[0]
	}
	if msg := strings.TrimSpace(e.Stderr); msg != "" {
		return fmt.Sprintf("%s: %s", cmd, msg)
	}
	return fmt.Sprintf("%s: %v", cmd, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// ExitCode returns the process exit code, or -1 if unavailable.
func (e *Error) ExitCode() int {
	var exit *exec.ExitError
	if errors.As(e.Err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func isExitOne(err error) bool {
	var gitErr *Error
	return errors.As(err, &gitErr) && gitErr.ExitCode() == 1
}

// Repo runs git commands rooted at a working tree.
type Repo struct {
	bin    string
	root   string
	prefix string
}

// Open finds the git working tree containing dir ("" means current directory).
func Open(ctx context.Context, dir string) (*Repo, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("git not found in PATH: %w", err)
	}
	r := &Repo{bin: bin, root: dir}
	out, err := r.text(ctx, "rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		return nil, err
	}
	top, prefix, _ := strings.Cut(out, "\n")
	r.root = strings.TrimRight(top, "\r")
	r.prefix = strings.TrimRight(prefix, "\r")
	return r, nil
}

// Root returns the absolute path of the repository top-level directory.
func (r *Repo) Root() string { return r.root }

// Prefix returns the subdir path where Open was called, with trailing slash or "".
func (r *Repo) Prefix() string { return r.prefix }

func (r *Repo) run(ctx context.Context, args ...string) ([]byte, error) {
	return r.runInput(ctx, "", args...)
}

func (r *Repo) runInput(ctx context.Context, input string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Dir = r.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, &Error{Args: args, Stderr: stderr.String(), Err: err}
	}
	return stdout.Bytes(), nil
}

func (r *Repo) text(ctx context.Context, args ...string) (string, error) {
	out, err := r.run(ctx, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// CurrentBranch returns the checked-out branch name, or "" when detached.
func (r *Repo) CurrentBranch(ctx context.Context) (string, error) {
	name, err := r.text(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		if isExitOne(err) {
			return "", nil
		}
		return "", err
	}
	return name, nil
}

// Resolve returns the full commit hash of rev (peeling annotated tags).
func (r *Repo) Resolve(ctx context.Context, rev string) (string, error) {
	hash, err := r.text(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil {
		if isExitOne(err) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, rev)
		}
		return "", err
	}
	return hash, nil
}

// TreeOf returns the tree hash of the commit rev.
func (r *Repo) TreeOf(ctx context.Context, rev string) (string, error) {
	hash, err := r.text(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{tree}")
	if err != nil {
		if isExitOne(err) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, rev)
		}
		return "", err
	}
	return hash, nil
}

// IsShallow reports whether the clone has truncated history.
func (r *Repo) IsShallow(ctx context.Context) (bool, error) {
	out, err := r.text(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, err
	}
	return out == "true", nil
}

// IsAncestor reports whether ancestor is reachable from descendant.
func (r *Repo) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := r.run(ctx, "merge-base", "--is-ancestor", "--end-of-options", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if isExitOne(err) {
		return false, nil
	}
	return false, err
}

// Commit is a raw commit returned by git log.
type Commit struct {
	Hash        string
	Parents     []string
	AuthorName  string
	AuthorEmail string
	AuthorDate  time.Time
	CommitDate  time.Time
	Message     string
}

// LogOptions configures Repo.Log.
type LogOptions struct {
	To           string
	Exclude      []string
	Paths        []string
	ExcludePaths []string
	FirstParent  bool
}

const (
	logFormat = "%H%x00%P%x00%an%x00%ae%x00%aI%x00%cI%x00%B"
	logFields = 7
)

// Log lists commits matching opts, newest first in topological order.
func (r *Repo) Log(ctx context.Context, opts LogOptions) ([]Commit, error) {
	to := opts.To
	if to == "" {
		to = "HEAD"
	}
	revs, err := revisionInput(to, opts.Exclude)
	if err != nil {
		return nil, err
	}

	args := []string{
		"log", "-z", "--format=" + logFormat,
		"--topo-order", "--no-show-signature", "--no-color", "--encoding=UTF-8",
	}
	if opts.FirstParent {
		args = append(args, "--first-parent")
	}
	if len(opts.Paths)+len(opts.ExcludePaths) > 0 {
		args = append(args, "--full-history", "--parents")
	}
	args = append(args, "--stdin", "--")
	args = append(args, buildPathspecs(opts.Paths, opts.ExcludePaths)...)

	out, err := r.runInput(ctx, revs, args...)
	if err != nil {
		return nil, err
	}
	return parseLog(out)
}

// ChangedOnPaths returns the subset of hashes that modify paths relative to
// their first parent. Used to drop off-path merge commits retained by --full-history.
func (r *Repo) ChangedOnPaths(ctx context.Context, hashes, paths, excludePaths []string) (map[string]bool, error) {
	changed := make(map[string]bool, len(hashes))
	if len(hashes) == 0 {
		return changed, nil
	}
	var input strings.Builder
	for _, h := range hashes {
		if !validRev(h) {
			return nil, fmt.Errorf("invalid revision %q", h)
		}
		input.WriteString(h + "\n")
	}
	args := append([]string{"log", "--no-walk=unsorted", "--first-parent", "--format=%H", "--stdin", "--"},
		buildPathspecs(paths, excludePaths)...)
	out, err := r.runInput(ctx, input.String(), args...)
	if err != nil {
		return nil, err
	}
	for h := range strings.FieldsSeq(string(out)) {
		changed[h] = true
	}
	return changed, nil
}

// HasCommits reports whether rev contains any commit not in exclude.
func (r *Repo) HasCommits(ctx context.Context, rev string, exclude []string) (bool, error) {
	revs, err := revisionInput(rev, exclude)
	if err != nil {
		return false, err
	}
	out, err := r.runInput(ctx, revs, "rev-list", "--max-count=1", "--stdin")
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// Tag is a git tag pointing (directly or via tag object) to a commit.
type Tag struct {
	Name      string
	Commit    string
	Date      time.Time
	Annotated bool
}

const tagFormat = "%(refname:strip=2)%00%(objecttype)%00%(objectname)%00%(*objecttype)%00%(*objectname)%00%(creatordate:iso-strict)%00%(*committerdate:iso-strict)"

// Tags lists commit tags. When mergedInto is non-empty, only tags reachable
// from that revision are returned.
func (r *Repo) Tags(ctx context.Context, mergedInto string) ([]Tag, error) {
	args := []string{"for-each-ref", "--format=" + tagFormat}
	if mergedInto != "" {
		args = append(args, "--merged="+mergedInto)
	}
	args = append(args, "refs/tags")

	out, err := r.text(ctx, args...)
	if err != nil || out == "" {
		return nil, err
	}

	var tags []Tag
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\x00")
		if len(f) != 7 {
			return nil, fmt.Errorf("git for-each-ref: unexpected line %q", line)
		}
		t := Tag{Name: f[0]}
		switch {
		case f[1] == "commit":
			t.Commit = f[2]
		case f[1] == "tag" && f[3] == "commit":
			t.Commit = f[4]
			t.Annotated = true
		default:
			continue
		}
		stamp := f[5]
		if stamp == "" {
			stamp = f[6]
		}
		if stamp != "" {
			date, err := time.Parse(time.RFC3339, stamp)
			if err != nil {
				return nil, fmt.Errorf("git for-each-ref: tag %s date: %w", t.Name, err)
			}
			t.Date = date
		}
		tags = append(tags, t)
	}
	return tags, nil
}

// ReadFile reads path (repo-relative, forward slashes) at commit rev.
func (r *Repo) ReadFile(ctx context.Context, rev, filePath string) ([]byte, bool, error) {
	oid, err := r.text(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+":"+filePath)
	if err != nil {
		if isExitOne(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	kind, err := r.text(ctx, "cat-file", "-t", oid)
	if err != nil {
		return nil, false, err
	}
	if kind != "blob" {
		return nil, false, fmt.Errorf("%s at %s is a %s, not a file", filePath, rev, kind)
	}
	data, err := r.run(ctx, "cat-file", "blob", oid)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// History returns up to limit first-parent commits reaching rev that modified filePath.
func (r *Repo) History(ctx context.Context, rev, filePath string, limit int) ([]string, error) {
	if !validRev(rev) {
		return nil, fmt.Errorf("invalid revision %q", rev)
	}
	out, err := r.runInput(ctx, rev+"\n", "log", "--first-parent", fmt.Sprintf("--max-count=%d", limit), "--format=%H", "--stdin", "--", filePath)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// CreateTag creates a lightweight local tag name at rev. It is idempotent if
// the tag already points to the same commit and errors if it points elsewhere.
func (r *Repo) CreateTag(ctx context.Context, name, rev string) error {
	if name == "" || strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid tag name %q", name)
	}
	commit, err := r.Resolve(ctx, rev)
	if err != nil {
		return err
	}
	ref := "refs/tags/" + name
	existing, err := r.Resolve(ctx, ref)
	switch {
	case err == nil && existing == commit:
		return nil
	case err == nil:
		return fmt.Errorf("tag %s already points to %s, not %s", name, existing, commit)
	case !errors.Is(err, ErrNotFound):
		return err
	}
	_, err = r.run(ctx, "update-ref", ref, commit, "")
	return err
}

func revisionInput(include string, exclude []string) (string, error) {
	var b strings.Builder
	for i, rev := range append([]string{include}, exclude...) {
		if !validRev(rev) {
			return "", fmt.Errorf("invalid revision %q", rev)
		}
		if i > 0 {
			b.WriteByte('^')
		}
		b.WriteString(rev)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func validRev(rev string) bool {
	return rev != "" && !strings.HasPrefix(rev, "-") && !strings.ContainsAny(rev, "\r\n")
}

func buildPathspecs(paths, excludePaths []string) []string {
	specs := append([]string(nil), paths...)
	for _, p := range excludePaths {
		specs = append(specs, ":(exclude)"+p)
	}
	return specs
}

func parseLog(out []byte) ([]Commit, error) {
	if len(out) == 0 {
		return nil, nil
	}
	fields := strings.Split(string(out), "\x00")
	if fields[len(fields)-1] == "" {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%logFields != 0 {
		return nil, fmt.Errorf("git log: unexpected %d fields", len(fields))
	}
	commits := make([]Commit, 0, len(fields)/logFields)
	for i := 0; i < len(fields); i += logFields {
		f := fields[i : i+logFields]
		ad, err := time.Parse(time.RFC3339, f[4])
		if err != nil {
			return nil, fmt.Errorf("git log %s author date: %w", f[0], err)
		}
		cd, err := time.Parse(time.RFC3339, f[5])
		if err != nil {
			return nil, fmt.Errorf("git log %s commit date: %w", f[0], err)
		}
		commits = append(commits, Commit{
			Hash:        f[0],
			Parents:     strings.Fields(f[1]),
			AuthorName:  f[2],
			AuthorEmail: f[3],
			AuthorDate:  ad,
			CommitDate:  cd,
			Message:     strings.TrimRight(f[6], "\r\n"),
		})
	}
	return commits, nil
}
