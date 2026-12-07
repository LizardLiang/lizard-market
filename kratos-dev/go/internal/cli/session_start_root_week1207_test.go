package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A root that did not come from git is the session's cwd. Matching rows under
// it by prefix loaded other projects' rules into a session started in a home
// folder.
func TestProjectMatchesNeedsGitForPrefixWeek1207(t *testing.T) {
	cases := []struct {
		name, stored, root string
		fromGit            any
		want               bool
	}{
		{"exact, no git", "/h/me", "/h/me", false, true},
		{"under cwd, no git", "/h/me/repo-a", "/h/me", false, false},
		{"under root, git", "/h/me/repo-a/pkg", "/h/me/repo-a", true, true},
		{"sibling prefix, git", "/h/me/repo-a-old", "/h/me/repo-a", true, false},
		{"flag absent means exact", "/h/me/repo-a", "/h/me", undefinedFlag, false},
	}
	for _, c := range cases {
		script := "const f = fx.fromGit === 'undef' ? undefined : fx.fromGit;\n" +
			"process.stdout.write(String(ss.projectMatches(fx.stored, fx.root, f)));"
		got := nodeEval(t, map[string]any{"stored": c.stored, "root": c.root, "fromGit": c.fromGit}, script)
		assert.Equal(t, map[bool]string{true: "true", false: "false"}[c.want], got, c.name)
	}
}

const undefinedFlag = "undef"

// A stored path inside a nested independent repository is not the outer
// project's. A `.git` file (linked worktree) does not make a path independent.
func TestProjectMatchesNestedRepoWeek1207(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "vendor", "lib")
	innerSub := filepath.Join(inner, "pkg")
	wt := filepath.Join(outer, "wt")
	require.NoError(t, os.MkdirAll(filepath.Join(inner, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(innerSub, 0o755))
	require.NoError(t, os.MkdirAll(wt, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: x"), 0o644))
	for name, c := range map[string]struct {
		stored string
		want   string
	}{
		"inner repo root":   {inner, "false"},
		"inner repo subdir": {innerSub, "false"},
		"linked worktree":   {wt, "true"},
		"plain subfolder":   {filepath.Join(outer, "docs"), "true"},
	} {
		got := nodeEval(t, map[string]any{"stored": c.stored, "root": outer},
			"process.stdout.write(String(ss.projectMatches(fx.stored, fx.root, true)));")
		assert.Equal(t, c.want, got, name)
	}
}

func TestResolveProjectRootRejectsBadGitOutputWeek1207(t *testing.T) {
	cases := []struct {
		name, common, top, wantRoot string
		wantGit                     bool
	}{
		{"old git echo", "--path-format=absolute\n../.git", "", "/plain/dir", false},
		{"echo then good toplevel", "--path-format=absolute", "/p/top", "/p/top", true},
		{"relative common dir", ".git", "", "/plain/dir", false},
		{"two lines", "/a/.git\n/b/.git", "", "/plain/dir", false},
		{"good", "/p/repo/.git", "", "/p/repo", true},
	}
	for _, c := range cases {
		got := nodeEval(t, map[string]any{"common": c.common, "top": c.top},
			"const git = (a) => (a.includes('--git-common-dir') ? fx.common : fx.top) || null;\n"+
				"const r = ss.resolveProjectRootInfo('/plain/dir', git);\nprocess.stdout.write(r.root + '|' + r.fromGit);")
		want := c.wantRoot + "|false"
		if c.wantGit {
			want = c.wantRoot + "|true"
		}
		assert.Equal(t, want, got, c.name)
	}
}

// Git fails inside a repository: the project part says its list may be short.
// Outside any repository it stays silent.
func TestRulesProjectNoticeWhenGitFailsWeek1207(t *testing.T) {
	broken := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(broken, ".git"), 0o755)) // not a valid repo: git fails
	plain := t.TempDir()
	script := "const cap = () => ({ out: JSON.stringify({ memories: [] }) });\n" +
		"process.stdout.write(ss.formatRules(fx.cwd, cap, 'project') || '');"
	got := nodeEval(t, map[string]any{"cwd": filepath.ToSlash(broken)}, script)
	assert.Contains(t, got, "project rules may be incomplete")
	assert.Contains(t, got, "kratos memory list --category rule --project")
	assert.Equal(t, "", nodeEval(t, map[string]any{"cwd": filepath.ToSlash(plain)}, script))
}
