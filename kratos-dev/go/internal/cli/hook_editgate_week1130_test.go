package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 4a: a Landed line whose `(repo …)` text carries prose after a semicolon.
func TestAresLandedGateRepoProse(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	cwd, _ := gitRepo(t)
	other, _ := gitRepo(t)
	if l, err := filepath.EvalSymlinks(other); err == nil {
		other = l
	}
	gitIn := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", other}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.WriteFile(filepath.Join(other, "b.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn("add", "b.txt")
	gitIn("commit", "-q", "-m", "second")
	hash := gitIn("rev-parse", "--short", "HEAD")
	prose := "; two commits, " + hash + " then 48b10898d"
	cases := []struct {
		name, report string
		wantFail     bool
	}{
		{"prose after semicolon", "Landed: feat/x@" + hash + " (repo " + other + prose + ")", false},
		{"quoted path then prose", "Landed: feat/x@" + hash + " (repo `" + other + "`" + prose + ")", false},
		{"relative path then prose", "Landed: feat/x@" + hash + " (repo work/REPO_B" + prose + ")", true},
		{"nonexistent path then prose", "Landed: feat/x@" + hash + " (repo " + filepath.Join(other, "nope") + prose + ")", true},
		{"prose only", "Landed: feat/x@" + hash + " (repo two commits; " + other + ")", true},
		{"prose path in other repo lacks commit", "Landed: feat/x@" + hash + " (repo " + cwd + prose + ")", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := aresLandedGateFailure(tc.report, cwd)
			if (got != "") != tc.wantFail {
				t.Fatalf("failure = %q, wantFail %v", got, tc.wantFail)
			}
		})
	}
}
