package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// noScratchRoots lets a test treat a repository under t.TempDir as the user's
// checkout.
func noScratchRoots(t *testing.T) {
	t.Helper()
	old := gateScratchRoots
	gateScratchRoots = func() []string { return nil }
	t.Cleanup(func() { gateScratchRoots = old })
}

// The git rules of spawned agents do not apply to a throwaway copy under the OS
// temp directory.
func TestGitRulesPassInScratchCopies(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash
	pad := filepath.Join(base, "claude-1000", "s", "1", "scratchpad")
	wt := filepath.Join(pad, "wt")
	if err := os.MkdirAll(filepath.Join(wt, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	checkout, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range gateScratchRoots() {
		if aresInside(aresNormPath(checkout), aresNormPath(root)) {
			t.Skip("the source tree is inside a temp directory")
		}
	}
	S, R := slash(wt), slash(checkout)

	transcripts := t.TempDir()
	marked := writeMarkedChildTranscript(t, transcripts, "sess-1", "child1", `{"type":"user","message":{"role":"user","content":"WORKING TREE IS READ-ONLY."}}`)

	cases := []struct {
		name, cwd, cmd string
		deny           bool
	}{
		{"cwd in the scratchpad", S, "git checkout main", false},
		{"cwd below the scratchpad", S + "/src", "git reset --hard HEAD~1", false},
		{"cwd in the scratchpad, chain", S, "git checkout -q -- src && npm test", false},
		{"cwd in the scratchpad, cd stays in it", S, "cd src && git restore a.ts", false},
		{"cwd in the temp directory", slash(base), "git switch main", false},
		{"git -C plain scratch path", R, "git -C " + S + " checkout -q --detach", false},
		{"git -C plain temp path", R, "git -C " + slash(base) + " reset --hard", false},

		{"git -C variable", R, `git -C "$X" checkout main`, true},
		{"git -C unquoted variable", R, "git -C $X checkout main", true},
		{"git -C quoted scratch path", R, `git -C "` + S + `" checkout main`, true},
		{"git -C backslash", R, "git -C " + S + `\x checkout main`, true},
		{"git -C parent component", R, "git -C " + S + "/../x checkout main", true},
		{"git -C missing directory", R, "git -C " + S + "-nope checkout main", true},
		{"git -C the real checkout", R, "git -C " + R + " checkout main", true},
		{"a second -C", R, "git -C " + S + " -C " + R + " checkout main", true},
		{"--work-tree", R, "git -C " + S + " checkout main --work-tree=" + R, true},
		{"git -C scratch followed by another git", R, "git -C " + S + " checkout main && git checkout main", true},
		{"git -C scratch with a substitution", R, "git -C " + S + " checkout $(git checkout main)", true},
		{"cd into the scratchpad from the real checkout", R, "cd " + S + " && git checkout main", true},
		{"the real checkout", R, "git checkout main", true},
		{"cwd in the scratchpad, cd to the real checkout", S, "cd " + R + " && git checkout main", true},
		{"cwd in the scratchpad, -C the real checkout", S, "git -C " + R + " reset --hard", true},
		{"cwd in the scratchpad, GIT_DIR", S, "GIT_DIR=" + R + "/.git git checkout main", true},
		{"a quoted -c value before -C the real checkout", S, `git -c "user.name=a b" -C ` + R + " reset --hard", true},
		{"a quoted word anywhere in the command", S, `git checkout -q -- src && echo "done"`, true},
		{"single quote", S, "git checkout 'main'", true},
		{"backslash", S, `git checkout ma\in`, true},
		{"variable", S, "git checkout $BRANCH", true},
		{"backtick", S, "git checkout `cat ref`", true},
		{"commit with a quoted message is not a gated form", S, `git commit -m "x"`, false},
		{"stash keeps the shared list safe", S, "git stash pop", true},
		{"stash behind a wrapper", S, "git checkout x && timeout 9 git stash pop", true},
		{"core.worktree points at another tree", S, "git -c core.worktree=" + R + " checkout -- .", true},
		{"stash with git -C", R, "git -C " + S + " stash drop", true},
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(base, "link")
		if err := os.Symlink(checkout, link); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, []struct {
			name, cwd, cmd string
			deny           bool
		}{
			{"git -C a link to the real checkout", R, "git -C " + slash(link) + " checkout main", true},
			{"cwd is a link to the real checkout", slash(link), "git checkout main", true},
			{"git -C /tmp", R, "git -C /tmp checkout main", false},
		}...)
	}

	agents := []struct {
		name, agentType, transcript string
	}{
		{"ares", "kratos:ares", ""},
		{"read-only child", "general-purpose", marked},
	}
	for _, agent := range agents {
		for _, tc := range cases {
			// The read-only child pattern reads one -C and no other option, so
			// it never saw these forms.
			if agent.name == "read-only child" && (tc.name == "a second -C" || strings.HasPrefix(tc.name, "a quoted -c") || strings.HasPrefix(tc.name, "core.worktree")) {
				continue
			}
			t.Run(agent.name+"/"+tc.name, func(t *testing.T) {
				got := spawnedAgentGate(preToolUseInput{
					ToolName: "Bash", SessionID: "sess-1", Cwd: tc.cwd, TranscriptPath: agent.transcript,
					AgentType: agent.agentType, AgentID: "child1",
					ToolInput: preToolUseToolInput{Command: tc.cmd},
				})
				if tc.deny && got.Decision != "deny" {
					t.Errorf("%q: want deny, got %q", tc.cmd, got.Decision)
				}
				if !tc.deny && got.Decision != "" {
					t.Errorf("%q: want no decision, got %q (%s)", tc.cmd, got.Decision, got.Reason)
				}
			})
		}
	}

	t.Run("hook bypass stays denied in the scratchpad", func(t *testing.T) {
		got := aresBashGate("git commit --no-verify -m x", S, "a1")
		if got.Decision != "deny" || !strings.Contains(got.Reason, "hooks") {
			t.Fatalf("got %q %q", got.Decision, got.Reason)
		}
	})
}
