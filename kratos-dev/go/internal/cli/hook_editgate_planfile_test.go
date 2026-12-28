package cli

import (
	"path/filepath"
	"testing"
)

// Plan mode may write the plan itself: the planning-artifact folders of the
// project and the harness plan file under ~/.claude/plans/.
func TestOdysseusWritesPlanFiles(t *testing.T) {
	home := filepath.ToSlash(t.TempDir())
	setHomeEnv(t, home)
	root := filepath.ToSlash(t.TempDir())

	cases := []struct {
		name, path string
		deny       bool
	}{
		{"tactical plan", root + "/.claude/.Arena/tactical-plans/2026-12-28-x.md", false},
		{"flow shard", root + "/.claude/.Arena/flows/x.md", false},
		{"spec delta", root + "/.claude/feature/x/spec-delta/cap.md", false},
		{"harness plan file", home + "/.claude/plans/quiet-fox.md", false},
		{"harness plan folder, other type", home + "/.claude/plans/run.sh", true},
		{"harness plan folder, subfolder", home + "/.claude/plans/a/b.md", true},
		{"harness plan folder, traversal", home + "/.claude/plans/../settings.md", true},
		{"plans folder outside home", root + "/.claude/plans/x.md", true},
		{"other file in the Claude home", home + "/.claude/CLAUDE.md", true},
		{"source file", root + "/src/a.go", true},
	}
	for _, tool := range []string{"Write", "Edit"} {
		for _, tc := range cases {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				in := odysseusWriteAt(root, tc.path)
				in.ToolName = tool
				got := editGateDecision(in, nil)
				if tc.deny && got.Decision != "deny" {
					t.Errorf("%s: want deny, got %q", tc.path, got.Decision)
				}
				if !tc.deny && got.Decision != "" {
					t.Errorf("%s: want no decision, got %q (%s)", tc.path, got.Decision, got.Reason)
				}
			})
		}
	}
}
