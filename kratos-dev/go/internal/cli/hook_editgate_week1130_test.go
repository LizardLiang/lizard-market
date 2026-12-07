package cli

import (
	"encoding/json"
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

// 4b: a quoted pattern holding two `.(…)` groups joined by `|` was denied in
// plan mode. The parentheses of a quoted span were cut into segments and the
// fragment `|B\.` read as a relative-path program.
func TestOdysseusQuotedAlternationWeek1130(t *testing.T) {
	legit := []string{
		`grep -rn -E "EmissionFactors\.(Add|Remove)|B\.(Add|Remove)" . | head`,
		`grep -rn -E "A\.(Add|Remove)" --include=*.cs . | head`,
		`grep -rn -E "Files\.(Add|Remove)" .`,
		`grep -n -E "x\.(Add|Remove)" a.cs | head`,
		`grep -n -E "x\.(a)|y\.(b)" a.cs`,
		`grep -n -E 'x\.(a)|y\.(b)' a.cs`,
		`cd D:/repo; grep -n -E "context\.[A-Za-z]+\.(Add|AddRange|Remove|Update)|\.Add\(|SaveChanges|Mediator|mediator|Send\(" a.cs b.cs | head -20; grep -rn -E "EmissionFactors\.(Add|Remove)|EmissionFactorVariables\.(Add|Remove)|EmFactorGhgDbMappings\.(Add|Remove)|EmFactorFiles\.(Add|Remove)" --include=*.cs . | head`,
	}
	for _, cmd := range legit {
		t.Run("allow/"+strings.ReplaceAll(cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusBashDecision(cmd); got.Decision != "" {
				t.Errorf("%q: decision = %q (%s), want none", cmd, got.Decision, got.Reason)
			}
		})
	}
	deny := []string{
		`grep -rn -E "x\.(a)|y\.(b)" . | tee out.txt`,
		`grep -rn -E "x\.(a)|y\.(b)" . | sh`,
		`grep -rn -E "x\.(a)|y\.(b)" . | xargs rm`,
		`grep "a|b" f > out.txt`,
		`grep -E "x\.(a)|y\.(b)" f > out.txt`,
		`grep -E "x\.(a)|y\.(b)" f | head > out.txt`,
		`grep -E "x\.(a)|y\.(b)" $(rm -rf build)`,
		`grep -E "x\.(a)|$(rm -rf build)" f`,
		`grep -E "x\.(a)|y\.(b)" f; rm -rf build`,
	}
	for _, cmd := range deny {
		t.Run("deny/"+strings.ReplaceAll(cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusBashDecision(cmd); got.Decision != "deny" {
				t.Errorf("%q: decision = %q, want deny", cmd, got.Decision)
			}
		})
	}
}

// 4c: plan mode may create the folders its Write allowlist already covers.
func TestOdysseusMkdirPlanningDirsWeek1130(t *testing.T) {
	legit := []string{
		`mkdir -p D:/repo/.claude/feature/2026-12-07-some-slug/spec-delta`,
		`mkdir -p D:/repo/.claude/feature/2026-12-07-some-slug/spec-delta 2>&1; echo ok`,
		`mkdir -p D:\repo\.claude\feature\2026-12-07-some-slug\spec-delta`,
		`mkdir -p .claude/feature/2026-12-07-some-slug/spec-delta`,
		`mkdir .claude/feature/2026-12-07-some-slug`,
		`mkdir -p "D:/repo/.claude/feature/s/spec-delta"`,
		`mkdir -p .claude/.Arena/tactical-plans`,
		`mkdir -p .claude/.Arena/flows`,
		`mkdir -p .claude/.Arena/flows .claude/.Arena/tactical-plans`,
	}
	for _, cmd := range legit {
		t.Run("allow/"+strings.ReplaceAll(cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusBashDecision(cmd); got.Decision != "" {
				t.Errorf("%q: decision = %q (%s), want none", cmd, got.Decision, got.Reason)
			}
		})
	}
	deny := []string{
		`mkdir -p D:/repo/src/new`,
		`mkdir -p .claude/.Arena`,
		`mkdir -p .claude/feature`,
		`mkdir -p .claude/feature/s/other`,
		`mkdir -p .claude/feature/s/spec-delta/sub`,
		`mkdir -p .claude/.Arena/flows/sub`,
		`mkdir -p .claude/.Arena/flows src/new`,
		`mkdir -p .claude/feature/$SLUG/spec-delta`,
		`mkdir -p .claude/feature/*/spec-delta`,
		`mkdir -p .claude/feature/{a,b}/spec-delta`,
		`mkdir -p ../.claude/feature/s/spec-delta`,
		`mkdir -p .claude/feature/s/../../../src/spec-delta`,
		`mkdir -m 777 .claude/feature/s/spec-delta`,
		`mkdir -p .claude/feature/s/spec-delta > out.txt`,
		`mkdir -p .claude/feature/s/spec-delta; rm -rf build`,
		`mkdir -p`,
		`mkdir`,
		`mkdir -p .claude/feature/s/spec-delta && touch x`,
		`mkdir -p $(echo src)`,
	}
	for _, cmd := range deny {
		t.Run("deny/"+strings.ReplaceAll(cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusBashDecision(cmd); got.Decision != "deny" {
				t.Errorf("%q: decision = %q, want deny", cmd, got.Decision)
			}
		})
	}
}

// 4d: a report that changed no code needs no fail-then-pass evidence, and a
// phase checkpoint that stopped before any change is a non-completion report.
func TestAresEvidenceNoCodeWeek1130(t *testing.T) {
	const evidenceMsg = "fail-then-pass"
	noCode := "ARES COMPLETE\n\nTask list:\n1. [x] read the gate — done\nFiles created/modified: none\n" +
		"LANDED-NOT-APPLICABLE: no files changed\nNot run: none\nReach: not applicable — no code changed\n"
	withCode := "ARES COMPLETE\n\nTask list:\n1. [x] fix — done\nFiles created/modified: src/handler.go\n" +
		"Landed: feat/x@bf8b5ad\nNot run: none\nReach: none beyond the request\n"
	cases := []struct {
		name, report string
		wantEvidence bool
	}{
		{"no code, landed waiver, reach not applicable", noCode, false},
		{"no code with markdown reach", strings.Replace(noCode, "Reach: not", "**Reach:** not", 1), false},
		{"code changed, no evidence", withCode, true},
		{"code changed, reach not applicable but real landed hash", strings.Replace(strings.Replace(withCode, "none beyond the request", "not applicable — no code changed", 1), "x", "x", 1), true},
		{"code changed, evidence present", withCode + "Evidence: item — RED: fails → GREEN: passes\n", false},
		{"no code but a code reach line", strings.Replace(noCode, "not applicable — no code changed", "h.go X — reached by Y → test", 1), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := subagentStopInput{AgentType: "ares", Cwd: t.TempDir()}
			got := strings.Contains(reachFailureText(aresReachGateFailures(tc.report, in)), evidenceMsg)
			if got != tc.wantEvidence {
				t.Fatalf("evidence failure = %v, want %v", got, tc.wantEvidence)
			}
		})
	}
}

func TestAresBlockedCheckpointNonCompletionWeek1130(t *testing.T) {
	body := "\nTask list:\n1. [ ] phase 4 — not run\nFiles created/modified: none\nLANDED-NOT-APPLICABLE: no edits\nReach: not applicable — no code changed\n"
	yes := []string{
		"ARES PHASE CHECKPOINT (BLOCKED, phase 4 not run)" + body,
		"**ARES PHASE CHECKPOINT (BLOCKED, phase 4 not run)**" + body,
		"\n\n  ares phase checkpoint (blocked: tool missing)" + body,
		"## ARES PHASE CHECKPOINT (BLOCKED)" + body,
	}
	for _, r := range yes[:3] {
		if !isNonCompletionReport(r) {
			t.Errorf("%q: want non-completion", r[:40])
		}
	}
	no := []string{
		"ARES PHASE CHECKPOINT\n\nPhase 4 of 5 complete." + body,
		"ARES PHASE CHECKPOINT\n\nNote: (BLOCKED) earlier" + body,
		"ARES COMPLETE\n\nARES PHASE CHECKPOINT (BLOCKED, phase 4 not run)" + body,
		yes[3],
	}
	for _, r := range no {
		if isNonCompletionReport(r) {
			t.Errorf("%q: want completion report", r[:40])
		}
	}
	in := subagentStopInput{AgentType: "ares", Cwd: t.TempDir()}
	if f := aresReportFailures(yes[0], in); len(f) != 0 {
		t.Errorf("blocked checkpoint failures = %v, want none", f)
	}
	normal := "ARES PHASE CHECKPOINT\n\nPhase 4 of 5 complete.\nTask list:\n1. [x] step\nFiles created/modified: src/a.go\nLanded: feat/x@bf8b5ad\nReach: none beyond the request\n"
	if f := aresReportFailures(normal, in); len(f) == 0 {
		t.Errorf("normal checkpoint with no evidence must still fail")
	}
}

// 4e: an Ares run in a worktree its mission names (`WORKTREE: <abs path> …`)
// may revert its own edit there, under the rules of an agent-<id> worktree.
func TestAresMissionWorktreeWeek1130(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(base, "REPO_B")
	if err := os.MkdirAll(filepath.Join(main, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "init", "-q")
	if err := os.WriteFile(filepath.Join(main, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "add", "a.txt")
	gitRun(t, main, "commit", "-q", "-m", "first")
	wt := filepath.Join(base, "wt-x")
	wt2 := filepath.Join(base, "wt-y")
	gitRun(t, main, "worktree", "add", "-q", "-b", "feat/x", wt)
	gitRun(t, main, "worktree", "add", "-q", "-b", "feat/y", wt2)
	slash := filepath.ToSlash
	line := func(p string) string {
		return "Fix the thing.\n\nWORKTREE: " + p + " (branch feat/x @ bf8b5ad). Work only there.\n\nDone when tests pass."
	}
	run := func(prompt string, haveTranscript bool, cwd, cmd string) editGateResult {
		var tp string
		if haveTranscript {
			tp = writeHandbackTranscript(t, "sessE", "aE1", userPromptLine(prompt))
		} else {
			tp = filepath.Join(t.TempDir(), "sessE.jsonl")
		}
		in := preToolUseInput{ToolName: "Bash", AgentType: "kratos:ares", AgentID: "aE1", SessionID: "sessE", TranscriptPath: tp, Cwd: cwd}
		in.ToolInput.Command = cmd
		return spawnedAgentGate(in)
	}
	W, W2, M := slash(wt), slash(wt2), slash(main)
	cases := []struct {
		name, prompt, cwd, cmd string
		noTranscript           bool
		deny                   bool
	}{
		{"checkout rev -- file after cd", line(wt), main, `cd ` + W + ` && git checkout bf8b5ad -- f.go`, false, false},
		{"checkout -- files then status", line(wt), main, `cd ` + W + ` && git checkout -- a.go b.go && git status --short`, false, false},
		{"quoted cd operand", line(wt), main, `cd "` + W + `" && git checkout -- f.go`, false, false},
		{"payload cwd inside the worktree", line(wt), W, `git checkout -- f.go`, false, false},
		{"payload cwd in a subdirectory", line(wt), W + "/src", `git checkout -- f.go`, false, false},
		{"git -C the worktree", line(wt), main, `git -C ` + W + ` checkout -- f.go`, false, false},
		{"reset --hard after cd", line(wt), main, `cd ` + W + ` && git reset --hard HEAD`, false, false},
		{"restore after cd", line(wt), main, `cd ` + W + ` && git restore f.go`, false, false},
		{"slash worktree line", line(W), main, `cd ` + W + ` && git checkout -- f.go`, false, false},

		{"bare checkout of a file is denied as for agent worktrees", line(wt), main, `cd ` + W + ` && git checkout f.go && git status --short | head -20`, false, true},
		{"mission names the main checkout", line(main), main, `cd ` + M + ` && git checkout -- f.go`, false, true},
		{"mission names a subdirectory of the main checkout", line(filepath.Join(main, "src")), main, `cd ` + M + `/src && git checkout -- f.go`, false, true},
		{"mission names a missing path", line(filepath.Join(base, "wt-nope")), main, `cd ` + slash(filepath.Join(base, "wt-nope")) + ` && git checkout -- f.go`, false, true},
		{"mission names a relative path", line("wt-x"), main, `cd wt-x && git checkout -- f.go`, false, true},
		{"command cds to another worktree", line(wt), main, `cd ` + W2 + ` && git checkout -- f.go`, false, true},
		{"command cds to the main checkout", line(wt), main, `cd ` + M + ` && git checkout -- f.go`, false, true},
		{"cd to the worktree then out", line(wt), main, `cd ` + W + ` && cd ` + M + ` && git checkout -- f.go`, false, true},
		{"git -C another worktree", line(wt), main, `git -C ` + W2 + ` checkout -- f.go`, false, true},
		{"transcript unreadable", line(wt), main, `cd ` + W + ` && git checkout -- f.go`, true, true},
		{"no worktree line in the prompt", "Fix the thing.", main, `cd ` + W + ` && git checkout -- f.go`, false, true},
		{"stash in the mission worktree", line(wt), main, `cd ` + W + ` && git stash`, false, true},
		{"clean in the mission worktree", line(wt), main, `cd ` + W + ` && git clean -fd`, false, true},
		{"GIT_DIR in the mission worktree", line(wt), main, `cd ` + W + ` && GIT_DIR=` + M + `/.git git checkout -- f.go`, false, true},
		{"--work-tree in the mission worktree", line(wt), main, `cd ` + W + ` && git --work-tree=` + M + ` checkout -- f.go`, false, true},
		{"checkout dot in the main checkout", line(wt), main, `git checkout -- .`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := run(tc.prompt, !tc.noTranscript, tc.cwd, tc.cmd)
			if tc.deny && got.Decision != "deny" {
				t.Errorf("want deny, got %q", got.Decision)
			}
			if !tc.deny && got.Decision != "" {
				t.Errorf("want allow, got %q (%s)", got.Decision, got.Reason)
			}
		})
	}
}

// A mkdir target outside the session root stays denied although its path has
// the shape of a planning folder.
func TestOdysseusMkdirOutsideRootWeek1130(t *testing.T) {
	long, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.ToSlash(long)
	decide := func(target string) string {
		var in preToolUseInput
		raw := payloadJSON(map[string]any{
			"agent_type": "kratos:odysseus", "tool_name": "Bash", "cwd": root,
			"tool_input": map[string]any{"command": "mkdir -p " + target},
		})
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			t.Fatal(err)
		}
		return editGateDecision(in, nil).Decision
	}
	if got := decide(root + "/.claude/feature/s/spec-delta"); got != "" {
		t.Errorf("inside root: %q", got)
	}
	if got := decide(root + "-other/.claude/feature/s/spec-delta"); got != "deny" {
		t.Errorf("outside root: %q", got)
	}
}
