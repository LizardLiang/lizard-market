package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	fetchTimeout = 120 * time.Second
	fetchUsage   = "usage: kratos fetch [remote]"
)

// fetchRemoteRE matches a remote name: no leading dash, no path, URL or refspec.
var fetchRemoteRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// FetchCmd returns the 'fetch' command, the fetch that plan mode is meant to use.
//
// Trust boundary: the command guarantees the arguments (a fetch of a configured
// remote, nothing else). The repository's own config and the caller's
// environment are trusted, as they are for every git read the gate allows.
func FetchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "fetch [remote]",
		Short: "Run git fetch, optionally for one configured remote",
		Long:  "Runs `git fetch` or `git fetch <remote>` in the current git work tree. <remote> must be a name that `git remote` prints. It takes no flags, URLs, paths or refspecs.",
		// Cobra would consume `--` and read flags; every argument reaches
		// runFetch instead, which refuses what it does not know.
		DisableFlagParsing: true,
		SilenceUsage:       true,
		SilenceErrors:      true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
				return cmd.Help()
			}
			code, err := runFetch(args, os.Stdout, os.Stderr)
			if err != nil {
				return err
			}
			if code != 0 {
				os.Exit(code)
			}
			return nil
		},
	}
}

// runFetch validates args and runs git. The int is git's exit code; an error
// means git fetch was refused or did not finish.
func runFetch(args []string, stdout, stderr io.Writer) (int, error) {
	if len(args) > 1 || (len(args) == 1 && !fetchRemoteRE.MatchString(args[0])) {
		return 0, errors.New(fetchUsage + " (remote is the name of a configured remote)")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return 0, fmt.Errorf("git not found: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	// Nobody watches an agent's terminal, so git's own terminal prompt fails at
	// once. An askpass program or an ssh prompt can still wait for the timeout.
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	query := func(gitArgs ...string) (string, error) {
		c := exec.CommandContext(ctx, git, gitArgs...)
		c.Env = env
		var out bytes.Buffer
		c.Stdout = &out
		err := c.Run()
		return out.String(), err
	}
	if out, err := query("rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(out) != "true" {
		return 0, errors.New("kratos fetch: the current directory is not inside a git work tree")
	}
	if len(args) == 1 {
		out, err := query("remote")
		if err != nil {
			return 0, fmt.Errorf("kratos fetch: git remote failed: %w", err)
		}
		if !slices.Contains(strings.Fields(out), args[0]) {
			return 0, fmt.Errorf("kratos fetch: %q is not a configured remote", args[0])
		}
	}
	c := exec.CommandContext(ctx, git, append([]string{"fetch"}, args...)...)
	c.Env = env
	// A transport child can outlive git with the output still open. Hiding the
	// *os.File makes Go copy through its own pipe, which WaitDelay closes.
	c.Stdout, c.Stderr = struct{ io.Writer }{stdout}, struct{ io.Writer }{stderr}
	c.WaitDelay = 5 * time.Second
	err = c.Run()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("kratos fetch: git fetch did not finish within %s", fetchTimeout)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return 0, nil // git succeeded; only a leftover child held the output
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return exit.ExitCode(), nil
	}
	return 0, err
}
