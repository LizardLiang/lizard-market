package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// week1214Now is the fixed clock the week-1214 gate tests run against.
var week1214Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func setWeek1214Clock(t *testing.T) {
	t.Helper()
	old := handbackNow
	handbackNow = func() time.Time { return week1214Now }
	t.Cleanup(func() { handbackNow = old })
}

func week1214TS(ago time.Duration) string {
	return week1214Now.Add(-ago).UTC().Format(time.RFC3339Nano)
}

// writeWeek1214Main writes a main transcript that launched agent "abc" with an
// async Agent call, followed by the given extra lines.
func writeWeek1214Main(t *testing.T, dir, session string, extra ...string) string {
	t.Helper()
	lines := []string{
		`{"type":"assistant","timestamp":"` + week1214TS(time.Hour) + `","message":{"content":[{"type":"tool_use","id":"tu1","name":"Agent","input":{}}]}}`,
		`{"type":"user","timestamp":"` + week1214TS(time.Hour) + `","toolUseResult":{"agentId":"abc"},"message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"Async agent launched successfully. agentId: abc"}]}}`,
	}
	lines = append(lines, extra...)
	p := filepath.Join(dir, session+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeWeek1214Sub writes child "abc" with n assistant turns whose last entry
// is stamped lastAgo before the fixed clock.
func writeWeek1214Sub(t *testing.T, dir, session string, n int, lastAgo time.Duration) {
	t.Helper()
	sub := filepath.Join(dir, session, "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","timestamp":"%s"}`+"\n", week1214TS(lastAgo))
	}
	if err := os.WriteFile(filepath.Join(sub, "agent-abc.jsonl"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The resume-turn cap protects against paying for a finished agent's context.
// A child that is still running is not resumed: the message reaches a live
// agent, so the cap does not apply.
func TestSendMessageRunningAgentWeek1214(t *testing.T) {
	setWeek1214Clock(t)
	stop := "STOP " + strings.Repeat("and hand back what is green now. ", 19)
	if len(stop) < 600 {
		t.Fatalf("stop message is %d chars, want >= 600", len(stop))
	}
	notified := `{"type":"user","timestamp":"` + week1214TS(time.Minute) + `","message":{"content":"<task-notification><task-id>abc</task-id></task-notification>"}}`
	reported := `{"type":"user","timestamp":"` + week1214TS(time.Minute) + `","message":{"content":"<agent-message from=\"abc\">done</agent-message>"}}`

	cases := []struct {
		name    string
		extra   []string
		turns   int
		lastAgo time.Duration
		missing bool
		message string
		want    string
	}{
		{"running, normal message", nil, 151, 10 * time.Second, false, "please also fix the other file", ""},
		{"running, long stop message", nil, 151, 10 * time.Second, false, stop, ""},
		{"finished by notification", []string{notified}, 81, 10 * time.Second, false, "please also fix the other file", "deny"},
		{"finished by agent-message", []string{reported}, 201, 10 * time.Second, false, "please also fix the other file", "deny"},
		{"no launch, stale child", nil, 151, 2 * time.Hour, false, "please also fix the other file", "deny"},
		{"main transcript unreadable", nil, 151, 10 * time.Second, true, "please also fix the other file", "deny"},
		{"session restarted after the launch", []string{sessionStartLine("SessionStart:resume", week1214Now.Add(-2*time.Minute))}, 151, 5 * time.Minute, false, "please also fix the other file", "deny"},
		{"session restarted, child wrote after it", []string{sessionStartLine("SessionStart:resume", week1214Now.Add(-20*time.Minute))}, 151, 10 * time.Second, false, "please also fix the other file", ""},
		{"session restarted before the launch", []string{sessionStartLine("SessionStart:resume", week1214Now.Add(-2*time.Hour))}, 151, 10 * time.Second, false, "please also fix the other file", ""},
		{"few turns, main transcript unreadable", nil, 10, 10 * time.Second, true, "please also fix the other file", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tp := writeWeek1214Main(t, dir, "sess-1", tc.extra...)
			writeWeek1214Sub(t, dir, "sess-1", tc.turns, tc.lastAgo)
			if tc.missing {
				if err := os.Remove(tp); err != nil {
					t.Fatal(err)
				}
			}
			in := preToolUseInput{ToolName: "SendMessage", SessionID: "sess-1", Cwd: "C:/repo", TranscriptPath: tp}
			res := editGateDecisionWith(in, gateToolExtra{To: "abc", Message: tc.message}, irisLedger())
			if res.Decision != tc.want {
				t.Fatalf("decision = %q (%s), want %q", res.Decision, res.Reason, tc.want)
			}
		})
	}
}

// A command the harness moved to the background on a timeout is a task the
// agent waits on, the same as one started with run_in_background.
func TestAutoBackgroundedShellTaskWaitsWeek1214(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"capped, 3 minutes, no notice", []string{bgAutoLine("bk1", ago(3*time.Minute))}, true},
		{"capped, notice follows", []string{bgAutoLine("bk1", ago(3*time.Minute)), handbackTaskNotificationLineAt("bk1", "completed", ago(time.Minute))}, false},
		{"capped, 31 minutes", []string{bgAutoLine("bk1", ago(31*time.Minute))}, false},
		{"capped, hand-back after the start", []string{bgAutoLine("bk1", ago(3*time.Minute)), bgHandbackLine(ago(time.Minute))}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "agent.jsonl")
			if err := os.WriteFile(p, []byte(strings.Join(c.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := hasOutstandingShellTask(p, now); got != c.want {
				t.Fatalf("hasOutstandingShellTask = %v, want %v", got, c.want)
			}
		})
	}
}

// An interpreter flag between python and -m, and the py launcher, still run a
// test module.
func TestTestCmdInterpreterFlagsWeek1214(t *testing.T) {
	yes := []string{
		`python -I -m unittest discover -s migration -p "test_*.py" -v`,
		`python3 -m pytest`,
		`py -3 -m pytest`,
		`python -I -X utf8 -m unittest`,
	}
	no := []string{
		`python -I tools/gen.py`,
		`python -c "import unittest"`,
	}
	for _, c := range yes {
		if !testCmdRE.MatchString(c) {
			t.Errorf("%q: want a test command", c)
		}
	}
	for _, c := range no {
		if testCmdRE.MatchString(c) {
			t.Errorf("%q: want not a test command", c)
		}
	}
}

// Ares in its own worktree may restore a file and then run more commands. A
// leading cd to an existing directory inside the worktree cannot fail, so the
// commands after it cannot run in another directory. A mission line may carry
// the path followed by a dash and prose.
func TestAresOwnWorktreeChainWeek1214(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	noScratchRoots(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(base, "REPO_C")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "init", "-q")
	if err := os.WriteFile(filepath.Join(main, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, main, "add", "a.txt")
	gitRun(t, main, "commit", "-q", "-m", "first")
	wt := filepath.Join(base, "wt-x")
	gitRun(t, main, "worktree", "add", "-q", "-b", "feat/x", wt)
	if err := os.MkdirAll(filepath.Join(wt, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	W, M := filepath.ToSlash(wt), filepath.ToSlash(main)

	gate := func(prompt, cmd string) editGateResult {
		tp := writeHandbackTranscript(t, "sessW", "aW1", userPromptLine(prompt))
		in := preToolUseInput{ToolName: "Bash", AgentType: "kratos:ares", AgentID: "aW1", SessionID: "sessW", TranscriptPath: tp, Cwd: M}
		in.ToolInput.Command = cmd
		return spawnedAgentGate(in)
	}
	prompt := "Fix the thing.\n\nWORKTREE: " + W + " (branch feat/x). Work only there.\n"
	cases := []struct {
		name, cmd string
		deny      bool
	}{
		{"heredoc after the restore", "cd \"" + W + "/sub\" && git checkout -- f && python - <<'EOF'\nprint(1)\nEOF", false},
		{"command after the heredoc", "cd \"" + W + "/sub\" && git checkout -- f && python - <<'EOF'\nprint(1)\nEOF\ngit diff --stat", false},
		{"semicolon after the restore", "cd \"" + W + "\" && git checkout -- f; git status --short", false},
		{"cd target does not exist", "cd \"" + W + "/missing\" && git checkout -- f; git status", true},
		{"second cd leaves the worktree", "cd \"" + W + "\" && git checkout -- f; cd .. ; git checkout -- g", true},
		{"cd to the main checkout", "cd \"" + M + "\" && git checkout -- f", true},
		{"subshell cd then restore", "(cd \"" + W + "\" && true); git checkout -- a.txt", true},
		{"substitution cd then restore", "$(cd \"" + W + "\" && true) && git checkout -- a.txt", true},
		{"background after the cd chain", "cd \"" + W + "\" && true & git checkout -- a.txt", true},
		{"background git after the cd", "cd \"" + W + "\" && git status & git reset --hard", true},
		{"background then newline", "cd \"" + W + "\" && git status &\ngit checkout -- a.txt", true},
		{"backtick cd then restore", "`cd \"" + W + "\" && true` && git checkout -- a.txt", true},
		{"backtick cd, missing target", "`cd \"" + W + "/missing\" && true` && git checkout -- a.txt", true},
		{"or-list after the restore", "cd \"" + W + "\" && git checkout -- f || git status", false},
		{"cd to the main checkout, then a semicolon", "cd \"" + M + "\" && git checkout -- f; git status", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := gate(prompt, tc.cmd)
			if tc.deny && got.Decision != "deny" {
				t.Errorf("want deny, got %q", got.Decision)
			}
			if !tc.deny && got.Decision != "" {
				t.Errorf("want allow, got %q (%s)", got.Decision, got.Reason)
			}
		})
	}

	mission := func(line string) string {
		tp := writeHandbackTranscript(t, "sessM", "aM1", userPromptLine("Fix it.\n\n"+line+"\n"))
		return aresMissionWorktree(preToolUseInput{AgentType: "kratos:ares", AgentID: "aM1", SessionID: "sessM", TranscriptPath: tp})
	}
	if got := mission("WORKTREE: " + W + " \u2014 it does not exist yet."); got != aresNormPath(W) {
		t.Errorf("dash after the path: got %q, want %q", got, aresNormPath(W))
	}
	if got := mission("WORKTREE: `" + W + "`, work only there."); got != aresNormPath(W) {
		t.Errorf("backticks and comma: got %q, want %q", got, aresNormPath(W))
	}
	if got := mission("WORKTREE: " + M + " \u2014 x"); got != "" {
		t.Errorf("main checkout: got %q, want empty", got)
	}
}

// Plan mode: asking a kratos command for its help text is a read, and a
// backslash-escaped backtick inside double quotes is literal text.
func TestOdysseusReadOnlyWeek1214(t *testing.T) {
	bt := "`"
	allow := []string{
		`kratos spec --help`,
		`kratos memory add x --help`,
		`kratos memory add x -h`,
		`kratos memory rm 12`,
		`kratos spec write y`,
		`kratos memory rm -- --help`,
		`kratos todo add probe-item --source -h`,
		`kratos todo add x --source --help`,
		`kratos pipeline update --feature -h --stage 9 --status complete`,
		`kratos install --help`,
		`kratos hook -h`,
		"f=a.html; grep -o \"a\\" + bt + ":\\" + bt + "b.\\{15\\}\" $f | head -1",
		"grep \"a\\" + bt + "b\" f",
		`C:/tools/kratos.exe spec --help 2>&1 | head -30`,
	}
	for _, cmd := range allow {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "" {
				t.Errorf("%q: decision = %q, want none", cmd, got)
			}
		})
	}
	deny := []string{
		"grep \"a" + bt + "rm x" + bt + "b\" f",
		"echo \"" + bt + "\" ; rm x",
		`kratos install -- --help`,
		`kratos init --dir -h`,
		`kratos uninstall --source --help`,
		"echo " + bt + "echo \"\\" + bt + "rm x\\" + bt + "\"" + bt,
		"x=" + bt + "echo \"\\" + bt + "rm -rf build\\" + bt + "\"" + bt,
	}
	for _, cmd := range deny {
		t.Run("deny/"+cmd, func(t *testing.T) {
			if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "deny" {
				t.Errorf("%q: decision = %q, want deny", cmd, got)
			}
		})
	}
}
