package git

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Change describes one file difference between a scratch worktree and a base commit.
type Change struct {
	Path    string
	Deleted bool
	Mode    string
	Blob    string
}

// AddWorktree creates a detached worktree at dir checked out to rev.
func (r *Repo) AddWorktree(ctx context.Context, dir, rev string) (*Repo, error) {
	if dir == "" || strings.HasPrefix(dir, "-") {
		return nil, fmt.Errorf("invalid worktree directory %q", dir)
	}
	if !validRev(rev) {
		return nil, fmt.Errorf("invalid revision %q", rev)
	}
	abs, err := r.absPath(dir)
	if err != nil {
		return nil, err
	}
	if _, err := r.run(ctx, "worktree", "add", "--detach", "--quiet", abs, rev); err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	return &Repo{bin: r.bin, root: root}, nil
}

// RemoveWorktree forcefully deletes the worktree at dir.
func (r *Repo) RemoveWorktree(ctx context.Context, dir string) error {
	if dir == "" || strings.HasPrefix(dir, "-") {
		return fmt.Errorf("invalid worktree directory %q", dir)
	}
	abs, err := r.absPath(dir)
	if err != nil {
		return err
	}
	_, err = r.run(ctx, "worktree", "remove", "--force", abs)
	return err
}

// Changes stages all working-tree changes and returns the diff against commit base.
func (r *Repo) Changes(ctx context.Context, base string) ([]Change, error) {
	commit, err := r.Resolve(ctx, base)
	if err != nil {
		return nil, err
	}
	if _, err := r.run(ctx, "add", "--all"); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, "diff", "--cached", "--raw", "-z", "--no-renames", "--no-abbrev", commit)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var changes []Change
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || !strings.HasPrefix(fields[i], ":") {
			return nil, fmt.Errorf("git diff: unexpected entry %q", fields[i])
		}
		ch := Change{Path: fields[i+1]}
		if meta[4] == "D" {
			ch.Deleted = true
		} else {
			ch.Mode, ch.Blob = meta[1], meta[3]
		}
		changes = append(changes, ch)
	}
	slices.SortFunc(changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return changes, nil
}

// ReadBlob reads a git blob object by OID.
func (r *Repo) ReadBlob(ctx context.Context, oid string) ([]byte, error) {
	if !validRev(oid) {
		return nil, fmt.Errorf("invalid object name %q", oid)
	}
	return r.run(ctx, "cat-file", "blob", oid)
}

func (r *Repo) absPath(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.root, dir)
	}
	return filepath.Abs(dir)
}
