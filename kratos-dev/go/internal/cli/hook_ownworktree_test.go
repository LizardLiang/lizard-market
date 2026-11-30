package cli

import "testing"

// The first two commands are real denials: the payload cwd was the main
// checkout while the command named the agent's own worktree. The last group is
// a real `git restore --staged` denial.
func TestAresOwnWorktreeFromOutsideCwd(t *testing.T) {
	const (
		main  = `C:\repo\src\module`
		id    = "abc123"
		wt    = "/c/repo/.claude/worktrees/agent-abc123"
		other = "/c/repo/.claude/worktrees/agent-def456"
	)
	cases := []struct {
		name  string
		cmd   string
		agent string
		deny  bool
	}{
		{"cd into own worktree, one && chain", `cd ` + wt + ` && git status --short | head -3 && git reset --hard 27fb5d63 | tail -1`, id, false},
		{"cd into own worktree, reset after a semicolon", `cd ` + wt + ` && git status --short | head -3; git reset --hard 27fb5d63`, id, true},
		{"cd piped, so it runs in a subshell", `cd ` + wt + ` | git reset --hard abc`, id, true},
		{"cd inside a subshell", `(cd ` + wt + ` && git status); git reset --hard abc`, id, true},
		{"cd then || reset", `cd ` + wt + ` || git reset --hard abc`, id, true},
		{"cd in the background", `cd ` + wt + ` & git reset --hard abc`, id, true},
		{"cd then a semicolon", `cd ` + wt + `; git reset --hard abc`, id, true},
		{"cd on a later line", "echo x\ncd " + wt + " && git reset --hard abc", id, true},
		{"real: git -C own worktree reset", `git -C ` + wt + ` reset --hard 27fb5d63`, id, false},
		{"backslash drive path", `cd C:\repo\.claude\worktrees\agent-abc123 && git reset --hard abc`, id, false},
		{"quoted cd operand", `cd "` + wt + `" && git reset --hard abc`, id, false},
		{"checkout path after cd", `cd ` + wt + ` && git checkout -- src/a.ts`, id, false},
		{"relative cd into own worktree from a known cwd", `cd .claude/worktrees/agent-abc123 && git reset --hard abc`, id, true},
		{"no agent id in the payload", `cd ` + wt + ` && git reset --hard abc`, "", true},
		{"a different agent's worktree", `cd ` + other + ` && git reset --hard abc`, id, true},
		{"git -C a different agent's worktree", `git -C ` + other + ` reset --hard abc`, id, true},
		{"agent id is a prefix of another id", `cd ` + wt + `x && git reset --hard abc`, id, true},
		{"reset runs before the cd", `git reset --hard abc; cd ` + wt, id, true},
		{"git status before the cd, reset after", `git status; cd ` + wt + ` && git reset --hard abc`, id, true},
		{"second reset without -C after a -C reset", `git -C ` + wt + ` reset --hard abc && git reset --hard def`, id, true},
		{"cd out of the worktree after entering", `cd ` + wt + ` && cd .. && git reset --hard abc`, id, true},
		{"cd elsewhere first", `cd /c/repo && cd ` + wt + ` && git reset --hard abc`, id, true},
		{"variable operand", `cd $W && git reset --hard abc`, id, true},
		{"GIT_DIR set", `cd ` + wt + ` && GIT_DIR=/c/x/.git git reset --hard abc`, id, true},
		{"--work-tree", `cd ` + wt + ` && git --work-tree=/c/x reset --hard abc`, id, true},
		{"stash in own worktree", `cd ` + wt + ` && git stash`, id, true},
		{"clean in own worktree", `cd ` + wt + ` && git clean -fd`, id, true},
		{"switch in own worktree", `cd ` + wt + ` && git switch main`, id, true},
		{"checkout dot in the main checkout", `git checkout -- .`, id, true},

		{"restore --staged anywhere", `git restore --staged -- test/unit/pages/recognition-template/RecognitionTemplateListPage.test.tsx`, id, false},
		{"restore -S", `git restore -S src/a.ts`, id, false},
		{"restore --staged -q", `git restore --staged -q src/a.ts`, id, false},
		{"restore --staged --worktree", `git restore --staged --worktree src/a.ts`, id, true},
		{"restore -SW", `git restore -SW src/a.ts`, id, true},
		{"restore -W", `git restore -W src/a.ts`, id, true},
		{"restore --worktree", `git restore --worktree src/a.ts`, id, true},
		{"restore --source", `git restore --source=HEAD~1 src/a.ts`, id, true},
		{"restore --staged --source", `git restore --staged --source=HEAD~1 src/a.ts`, id, true},
		{"plain restore", `git restore src/a.ts`, id, true},
		{"restore -- file named like a flag", `git restore -- --staged`, id, true},
		{"restore --staged dot", `git restore --staged .`, id, true},
		{"restore --staged repo root pathspec", `git restore --staged :/`, id, true},
		{"restore --staged pathspec magic", `git restore --staged ':(glob)src/*.ts'`, id, true},
		{"restore --staged glob", `git restore --staged 'src/*.ts'`, id, true},
		{"restore --staged directory", `git restore --staged src/`, id, true},
		{"restore --staged no operand", `git restore --staged`, id, true},
		{"restore --staged dot after dashes", `git restore --staged -- .`, id, true},
		{"restore --staged -C main checkout dot", `git -C /c/repo restore --staged .`, id, true},
		{"restore --staged dot inside own worktree", `cd ` + wt + ` && git restore --staged .`, id, false},
		{"restore --staged dot component", `git restore --staged ./.`, id, true},
		{"restore --staged parent component", `git restore --staged src/..`, id, true},
		{"restore --staged two files", `git restore --staged src/a.ts src/b.ts`, id, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := aresBashGate(tc.cmd, main, tc.agent)
			if tc.deny && got.Decision != "deny" {
				t.Errorf("want deny, got %q", got.Decision)
			}
			if !tc.deny && got.Decision != "" {
				t.Errorf("want allow, got %q (%s)", got.Decision, got.Reason)
			}
		})
	}
}
