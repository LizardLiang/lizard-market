package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// In the week of 2026-12-21 the landed gate blocked 17 hand-backs whose commit
// sat in the repository the mission named on its `WORKTREE:` line, not in the
// session directory. The gate now reads the commit from the mission directory
// when the session directory does not hold it.
func TestLandedGateReadsMissionWorktreeWeek1221(t *testing.T) {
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

	transcript := func(prompt string) subagentStopInput {
		line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": prompt}})
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "agent-a1.jsonl")
		if err := os.WriteFile(p, append(line, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return subagentStopInput{AgentType: "kratos:ares", AgentID: "a1", Cwd: cwd, AgentTranscriptPath: p}
	}
	bare := "Landed: feat/x@" + hash
	cases := []struct {
		name, prompt, report string
		wantFail             bool
	}{
		{"mission names the other repo", "MISSION: fix\nWORKTREE: " + other + " (branch feat/x). Work only there.\n", bare, false},
		{"mission path in backticks", "WORKTREE: `" + filepath.ToSlash(other) + "`\n", bare, false},
		{"no WORKTREE line still fails", "MISSION: fix\n", bare, true},
		{"WORKTREE without the commit still fails", "WORKTREE: " + t.TempDir() + "\n", bare, true},
		{"relative WORKTREE is ignored", "WORKTREE: ../other\n", bare, true},
		{"explicit repo suffix wins over the mission", "WORKTREE: " + other + "\n", bare + " (repo " + cwd + ")", true},
		{"a made-up hash fails in both", "WORKTREE: " + other + "\n", "Landed: feat/x@deadbeef1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := transcript(tc.prompt)
			got := aresLandedGateFailure(tc.report, landedRepoDir(tc.report, in.Cwd, landedMissionDir(in)))
			if (got != "") != tc.wantFail {
				t.Fatalf("failure = %q, wantFail %v", got, tc.wantFail)
			}
			// The same answer must come out of the full report check, the
			// path both the stop gate and the hand-back gate run.
			full := "Task list:\n1. [x] fix\nModified b.txt\nImplementation complete.\n" + tc.report
			landedFailed := false
			for _, f := range aresReportFailures(full, in) {
				if strings.HasPrefix(f, "Landed:") {
					landedFailed = true
				}
			}
			if landedFailed != tc.wantFail {
				t.Fatalf("aresReportFailures landed failure = %v, want %v", landedFailed, tc.wantFail)
			}
		})
	}
}

// Two Hermes ran at once in a session with no active feature and shared
// .claude/tmp/hermes-checklist.json: one was blocked 3 times on the other's
// tier marks. `hermes-list check` also searched from the current directory and
// wrote stray files in subdirectories. Each spawn now owns a file, the stop
// gate reads that file, and --file names it from any directory.
func TestHermesChecklistPerAgentWeek1221(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"hA", "hB"} {
		if err := handleHermesStart(subagentStartInput{AgentID: id, AgentType: "kratos:hermes", Cwd: root}); err != nil {
			t.Fatal(err)
		}
	}
	tmp := filepath.Join(root, ".claude", "tmp")
	fileA := filepath.Join(tmp, "hermes-checklist-hA.json")
	fileB := filepath.Join(tmp, "hermes-checklist-hB.json")
	if got := findHermesChecklistFor(root, "hA"); got != fileA {
		t.Fatalf("findHermesChecklistFor(hA) = %q, want %q", got, fileA)
	}

	// Mark every tier for A from an unrelated directory.
	t.Chdir(t.TempDir())
	for tier := range tierShortForms {
		cmd := HermesListCmd()
		cmd.SetArgs([]string{"check", tier, "--file", fileA})
		cmd.SetOut(os.Stderr)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("check %s --file: %v", tier, err)
		}
	}
	a, _ := readHermesChecklistState(fileA)
	b, _ := readHermesChecklistState(fileB)
	for _, key := range tierOrder {
		if !a.Tiers[key] {
			t.Errorf("A: tier %s not marked", key)
		}
		if b.Tiers[key] {
			t.Errorf("B: tier %s marked by A's calls", key)
		}
	}

	// The stop gate reads each agent's own file: A, fully marked, may stop;
	// B, unmarked, is blocked, and its message carries B's --file path.
	stop := func(id string) subagentStopOutput {
		b, _ := json.Marshal(map[string]any{"agent_type": "kratos:hermes", "agent_id": id, "cwd": root})
		return runSubagentStop(t, string(b))
	}
	if resp := stop("hA"); !resp.allowed() {
		t.Errorf("A marked every tier in its own file and was still blocked")
	}
	respB := stop("hB")
	if respB.allowed() {
		t.Errorf("B marked nothing and was allowed to stop")
	}
	if raw, _ := json.Marshal(respB); !strings.Contains(string(raw), "hermes-checklist-hB.json") {
		t.Errorf("B's block message does not name its own checklist file: %s", raw)
	}

	// --file refuses an existing file that is not a checklist.
	other := filepath.Join(root, "status.json")
	if err := os.WriteFile(other, []byte(`{"tiers":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := HermesListCmd()
	cmd.SetArgs([]string{"check", "T1", "--file", other})
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	if err := cmd.Execute(); err == nil {
		t.Error("--file accepted a file that is not a hermes checklist")
	}
	if raw, _ := os.ReadFile(other); string(raw) != `{"tiers":{}}` {
		t.Errorf("--file wrote to a file that is not a hermes checklist: %s", raw)
	}

	// An agent id that is not a plain token keeps the shared legacy name.
	if got := hermesFallbackChecklistName("../x"); got != "hermes-checklist.json" {
		t.Errorf("hermesFallbackChecklistName(../x) = %q", got)
	}
}
