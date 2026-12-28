package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fetchGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fetchRepos builds a clone of a local bare remote, then pushes one commit to
// the remote from a second clone, so the first clone is one commit behind.
func fetchRepos(t *testing.T) (work, newHead string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	bare, work, other := filepath.Join(root, "bare.git"), filepath.Join(root, "work"), filepath.Join(root, "other")
	fetchGit(t, root, "init", "--bare", "-b", "master", bare)
	commit := func(dir, msg string) {
		fetchGit(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", msg)
		fetchGit(t, dir, "push", "origin", "HEAD:master")
	}
	fetchGit(t, root, "clone", bare, other)
	commit(other, "one")
	fetchGit(t, root, "clone", bare, work)
	commit(other, "two")
	fetchGit(t, work, "remote", "add", "up-stream.2", bare)
	return work, fetchGit(t, other, "rev-parse", "HEAD")
}

func chdirFor(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func TestFetchArguments(t *testing.T) {
	cases := []struct {
		name string
		args []string
		ok   bool
	}{
		{"none", nil, true},
		{"origin", []string{"origin"}, true},
		{"dot and dash", []string{"up-stream.2"}, true},
		{"upload-pack", []string{"--upload-pack=./x"}, false},
		{"flag", []string{"-q"}, false},
		{"double dash", []string{"--"}, false},
		{"two arguments", []string{"origin", "master"}, false},
		{"refspec", []string{"origin", "a:b"}, false},
		{"parent path", []string{"../other"}, false},
		{"absolute path", []string{"/tmp/x"}, false},
		{"url", []string{"https://h/r.git"}, false},
		{"ext transport", []string{"ext::sh"}, false},
		{"space", []string{"a b"}, false},
		{"empty", []string{""}, false},
		{"65 characters", []string{strings.Repeat("a", 65)}, false},
		{"not configured", []string{"nope"}, false},
	}
	work, _ := fetchRepos(t)
	chdirFor(t, work)
	before := fetchGit(t, work, "rev-parse", "origin/master")
	// The rejected rows run first: an accepted row moves the ref.
	for _, pass := range []bool{false, true} {
		for _, tc := range cases {
			if tc.ok != pass {
				continue
			}
			t.Run(tc.name, func(t *testing.T) {
				code, err := runFetch(tc.args, io.Discard, io.Discard)
				if (err == nil) != tc.ok || code != 0 {
					t.Fatalf("runFetch(%q) = %d, %v; want ok %v", tc.args, code, err, tc.ok)
				}
				if !tc.ok {
					if got := fetchGit(t, work, "rev-parse", "origin/master"); got != before {
						t.Fatalf("a rejected argument moved origin/master")
					}
				}
			})
		}
	}
}

func TestFetchCommandFetches(t *testing.T) {
	work, newHead := fetchRepos(t)
	chdirFor(t, work)
	before := fetchGit(t, work, "rev-parse", "origin/master")
	run := func(args ...string) error {
		cmd := FetchCmd()
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		return cmd.Execute()
	}
	for _, args := range [][]string{{"--upload-pack=./x"}, {"-q", "origin"}, {"--", "origin"}, {"--help", "origin"}} {
		if err := run(args...); err == nil {
			t.Errorf("fetch %q: no error", args)
		}
	}
	if got := fetchGit(t, work, "rev-parse", "origin/master"); got != before {
		t.Fatalf("a rejected argument moved origin/master")
	}
	if err := run("origin"); err != nil {
		t.Fatal(err)
	}
	if got := fetchGit(t, work, "rev-parse", "origin/master"); got != newHead {
		t.Errorf("origin/master = %s, want %s", got, newHead)
	}
}

// git's own failure reaches the caller as its exit code.
func TestFetchExitCodeAndWorkTree(t *testing.T) {
	work, _ := fetchRepos(t)
	fetchGit(t, work, "remote", "add", "gone", filepath.Join(work, "missing.git"))
	chdirFor(t, work)
	if code, err := runFetch([]string{"gone"}, io.Discard, io.Discard); err != nil || code == 0 {
		t.Errorf("unreachable remote: code %d, err %v; want git's exit code", code, err)
	}
	for _, dir := range []string{t.TempDir(), filepath.Join(work, ".git")} {
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := runFetch(nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "work tree") {
			t.Errorf("%s: err = %v, want a work tree error", dir, err)
		}
	}
}

// A process that outlives git, as a hung transport does, must not hold the
// caller's output open. The caller's output is a file here, as in the command.
func TestFetchLeftoverChildReleasesOutput(t *testing.T) {
	work, newHead := fetchRepos(t)
	hook := "#!/bin/sh\nsleep 12 &\n"
	if err := os.WriteFile(filepath.Join(work, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	chdirFor(t, work)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	start := time.Now()
	code, err := runFetch([]string{"origin"}, w, w)
	w.Close()
	if err != nil || code != 0 {
		t.Fatalf("runFetch = %d, %v; git itself succeeded", code, err)
	}
	if _, err := io.ReadAll(r); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("output stayed open for %s", d)
	}
	if got := fetchGit(t, work, "rev-parse", "origin/master"); got != newHead {
		t.Errorf("origin/master = %s, want %s", got, newHead)
	}
}

// The child keeps the caller's credential and transport settings, and never
// prompts. A reference-transaction hook records what the child of the fetch saw.
func TestFetchChildEnvironment(t *testing.T) {
	work, _ := fetchRepos(t)
	out := filepath.ToSlash(filepath.Join(t.TempDir(), "child-env"))
	hook := "#!/bin/sh\nenv > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(work, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ASKPASS", "my-askpass")
	t.Setenv("GIT_SSH", "my-ssh")
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	chdirFor(t, work)
	if code, err := runFetch([]string{"origin"}, io.Discard, io.Discard); err != nil || code != 0 {
		t.Fatalf("runFetch = %d, %v", code, err)
	}
	seen, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(seen), "\n")
	for _, want := range []string{"GIT_ASKPASS=my-askpass", "GIT_SSH=my-ssh", "GIT_TERMINAL_PROMPT=0"} {
		if !slices.Contains(lines, want) {
			t.Errorf("child environment lacks %s", want)
		}
	}
}
