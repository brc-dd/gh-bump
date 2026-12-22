// Package release orchestrates release planning, release pull requests,
// tagging, GitHub release publishing, and lifecycle hooks.
package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/brc-dd/gh-bump/internal/version"
)

// HookOptions configures shell hook execution.
type HookOptions struct {
	Dir    string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
}

// RunHook executes command via bash (-e -o pipefail) or sh (-e) in opts.Dir.
func RunHook(ctx context.Context, command string, opts HookOptions) error {
	if strings.TrimSpace(command) == "" {
		return errors.New("hook command is empty")
	}
	var cmd *exec.Cmd
	if bash, err := exec.LookPath("bash"); err == nil {
		cmd = exec.CommandContext(ctx, bash, "-e", "-o", "pipefail", "-c", command)
	} else if sh, err := exec.LookPath("sh"); err == nil {
		cmd = exec.CommandContext(ctx, sh, "-e", "-c", command)
	} else {
		return errors.New("bash or sh is required to run hooks")
	}
	cmd.Dir = opts.Dir
	cmd.Env = append(os.Environ(), opts.Env...)
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr
	cmd.WaitDelay = time.Second

	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("command exited with status %d: %s", exit.ExitCode(), command)
	}
	return fmt.Errorf("run command %q: %w", command, err)
}

// VersionEnv returns GH_BUMP_* environment variables for v's components.
func VersionEnv(v version.Version) []string {
	return []string{
		"GH_BUMP_MAJOR=" + strconv.FormatUint(v.Major, 10),
		"GH_BUMP_MINOR=" + strconv.FormatUint(v.Minor, 10),
		"GH_BUMP_PATCH=" + strconv.FormatUint(v.Patch, 10),
		"GH_BUMP_PRERELEASE=" + v.Pre,
	}
}
