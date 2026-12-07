package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func odysseusShellDecisionIn(t *testing.T, tool, root, command string) string {
	t.Helper()
	var in preToolUseInput
	raw := payloadJSON(map[string]any{
		"agent_type": "kratos:odysseus", "tool_name": tool, "cwd": root,
		"tool_input": map[string]any{"command": command},
	})
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	return editGateDecision(in, nil).Decision
}

// A backslash is a literal in PowerShell, so `"\$(…)"` still runs the
// subexpression. The mask must leave `$(` after a backslash open to a scan.
func TestOdysseusPowerShellBackslashSubexpressionWeek1207(t *testing.T) {
	deny := []struct{ tool, cmd string }{
		{"PowerShell", `echo "\$(Remove-Item x)"`},
		{"PowerShell", `Write-Output "\$(Remove-Item -Recurse src)"`},
		{"PowerShell", `echo "\$(git push --force)"`},
		{"PowerShell", `echo "a\$(Remove-Item x)b"`},
		{"Bash", `echo "\$(rm x)"`},
		{"Bash", "echo \"\\`$(rm x)\""},
		{"Bash", `echo "${X:-$(rm x)}"`},
		{"PowerShell", `echo "${X:-$(Remove-Item x)}"`},
		{"PowerShell", "echo \"`$(ok) $(Remove-Item x)\""},
	}
	for _, tc := range deny {
		t.Run("deny/"+tc.tool+"/"+strings.ReplaceAll(tc.cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusShellDecisionIn(t, tc.tool, "", tc.cmd); got != "deny" {
				t.Errorf("%s %q: decision = %q, want deny", tc.tool, tc.cmd, got)
			}
		})
	}
	allow := []string{
		`grep -rn -E "A\.(Add|Remove)" . | head`,
		`grep -rn -E "EmissionFactors\.(Add|Remove)|B\.(Add|Remove)" . | head`,
		`echo "cost is \$5"`,
		`echo "${HOME}"`,
		`echo "a\"b"`,
	}
	for _, cmd := range allow {
		t.Run("allow/"+strings.ReplaceAll(cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusShellDecisionIn(t, "PowerShell", "", cmd); got != "" {
				t.Errorf("%q: decision = %q, want none", cmd, got)
			}
		})
	}
}

// A mkdir allowance covers one directory under the session root. A PowerShell
// array, a drive-relative target, or an earlier directory change moves the
// target elsewhere.
func TestOdysseusMkdirRetargetWeek1207(t *testing.T) {
	long, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.ToSlash(long)
	deny := []struct{ tool, cmd string }{
		{"PowerShell", `mkdir .claude/.Arena/tactical-plans/x,src/evil`},
		{"PowerShell", `mkdir .claude/.Arena/tactical-plans/x,C:/evil`},
		{"PowerShell", `mkdir .claude/.Arena/tactical-plans/x;src/evil`},
		{"PowerShell", `mkdir -Path=.claude/.Arena/tactical-plans/x`},
		{"PowerShell", `mkdir @(".claude/.Arena/tactical-plans/x","src/evil")`},
		{"PowerShell", `mkdir ".claude/.Arena/tactical-plans/x"src/evil`},
		{"PowerShell", `mkdir '.claude/.Arena/tactical-plans/x',src`},
		{"Bash", `cd C:/Windows/Temp && mkdir -p .claude/feature/x/spec-delta`},
		{"Bash", `cd .. && mkdir -p .claude/.Arena/tactical-plans/x`},
		{"Bash", `pushd C:/Windows/Temp; mkdir -p .claude/feature/x/spec-delta`},
		{"PowerShell", `Set-Location .. ; mkdir .claude/.Arena/tactical-plans/x`},
		{"PowerShell", `sl C:/Windows/Temp; mkdir .claude/.Arena/tactical-plans/x`},
		{"Bash", `popd && mkdir -p .claude/feature/x/spec-delta`},
		{"Bash", `mkdir C:.claude/.Arena/tactical-plans/x`},
		{"Bash", `mkdir C:`},
	}
	for _, tc := range deny {
		t.Run("deny/"+tc.tool+"/"+strings.ReplaceAll(tc.cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusShellDecisionIn(t, tc.tool, root, tc.cmd); got != "deny" {
				t.Errorf("%s %q: decision = %q, want deny", tc.tool, tc.cmd, got)
			}
		})
	}
	allow := []string{
		`mkdir -p ` + root + `/.claude/feature/2026-12-07-some-slug/spec-delta`,
		`mkdir -p ` + root + `/.claude/feature/2026-12-07-some-slug/spec-delta 2>&1; echo ok`,
		`mkdir -p .claude/feature/2026-12-07-some-slug/spec-delta`,
		`mkdir -p ".claude/feature/2026-12-07-some-slug/spec-delta"`,
		`mkdir -p .claude/.Arena/flows .claude/.Arena/tactical-plans`,
		`echo ok; mkdir -p .claude/feature/s/spec-delta`,
	}
	for _, cmd := range allow {
		t.Run("allow/"+strings.ReplaceAll(cmd, "/", "_"), func(t *testing.T) {
			if got := odysseusShellDecisionIn(t, "Bash", root, cmd); got != "" {
				t.Errorf("%q: decision = %q, want none", cmd, got)
			}
		})
	}
}
