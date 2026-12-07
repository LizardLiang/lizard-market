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
