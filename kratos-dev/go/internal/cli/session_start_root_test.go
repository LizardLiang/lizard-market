package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nodeEval runs script with the session-start.cjs exports bound to `ss` and the
// JSON fixture bound to `fx`, and returns stdout.
func nodeEval(t *testing.T, fixture any, script string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available")
	}
	hook, err := filepath.Abs(filepath.Join(hooksDirPath(), "session-start.cjs"))
	require.NoError(t, err)
	fx, err := json.Marshal(fixture)
	require.NoError(t, err)
	full := "const ss = require(" + strconv.Quote(filepath.ToSlash(hook)) + ");\nconst fx = JSON.parse(process.argv[1]);\n" + script
	out, err := exec.Command(node, "-e", full, string(fx)).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node run failed: %v (%s)", err, ee.Stderr)
		}
		t.Fatalf("node run failed: %v", err)
	}
	return string(out)
}

func rulesScope(t *testing.T, rules []memoryFixtureItem, cwd, root, scope string, budget int) string {
	return nodeEval(t, map[string]any{"rules": rules, "cwd": cwd, "root": root, "scope": scope, "budget": budget},
		"process.stdout.write(ss.buildRulesReport(fx.rules, fx.cwd, fx.budget || undefined, fx.scope, fx.root, true) || '');")
}

// The resolver maps a linked worktree and a subfolder to the main checkout root
// and falls back to the cwd when git has nothing to say. Git output is injected.
func TestResolveProjectRootInjectedGit(t *testing.T) {
	cases := []struct {
		name, common, top, want string
	}{
		{"main checkout or subfolder or worktree", "C:/work/repo/.git", "", "C:/work/repo"},
		{"backslash common dir", `C:\work\repo\.git`, "", "C:/work/repo"},
		{"submodule falls back to toplevel", "/p/.git/modules/sub", "/p/sub", "/p/sub"},
		{"not a repo", "", "", "/plain/dir"},
	}
	for _, c := range cases {
		got := nodeEval(t, map[string]any{"common": c.common, "top": c.top},
			"const git = (a) => (a.includes('--git-common-dir') ? fx.common : fx.top) || null;\n"+
				"process.stdout.write(ss.resolveProjectRoot('/plain/dir', git));")
		want := c.want
		if c.name == "not a repo" {
			want = "/plain/dir"
		}
		assert.Equal(t, want, got, c.name)
	}
	// a throwing git is swallowed
	got := nodeEval(t, nil, "process.stdout.write(ss.resolveProjectRoot('/x', () => { throw new Error('boom'); }));")
	assert.Equal(t, "/x", got)
}

func rootTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// makeRepoWithWorktree builds a temp repo with a subfolder and a linked worktree.
func makeRepoWithWorktree(t *testing.T) (repo, sub, wt string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo = filepath.Join(base, "repo")
	sub = filepath.Join(repo, "pkg", "inner")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	rootTestGit(t, repo, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(sub, "f.txt"), []byte("x"), 0o644))
	rootTestGit(t, repo, "add", ".")
	rootTestGit(t, repo, "commit", "-q", "-m", "init")
	wt = filepath.Join(base, "wt")
	rootTestGit(t, repo, "worktree", "add", "-q", wt, "-b", "side")
	return repo, sub, wt
}

func TestResolveProjectRootRealRepo(t *testing.T) {
	repo, sub, wt := makeRepoWithWorktree(t)
	want := normalizeProjectPath(repo)
	for name, dir := range map[string]string{"root": repo, "subfolder": sub, "worktree": wt, "worktree-sub": wt} {
		got := nodeEval(t, map[string]any{"dir": dir},
			"process.stdout.write(ss.normalizeProject(ss.resolveProjectRoot(fx.dir)));")
		assert.Equal(t, want, got, name)
	}
	plain := t.TempDir()
	got := nodeEval(t, map[string]any{"dir": plain}, "process.stdout.write(ss.resolveProjectRoot(fx.dir));")
	assert.Equal(t, filepath.ToSlash(plain), filepath.ToSlash(got), "non-repo stays the cwd")
}

func TestRulesScopeAndRootMatch(t *testing.T) {
	root := "/w/proj"
	rules := []memoryFixtureItem{
		{Text: "root rule", Project: "/w/proj"},
		{Text: "subfolder rule", Project: "/w/proj/pkg/app"},
		{Text: "worktree-path rule", Project: "/w/proj/.claude/worktrees/x"},
		{Text: "sibling prefix rule", Project: "/w/proj-other"},
		{Text: "other rule", Project: "/w/else"},
		{Text: "global rule"},
	}
	proj := rulesScope(t, rules, "/w/proj/pkg/app", root, "project", 0)
	assert.True(t, strings.HasPrefix(proj, "## Standing rules for this project\n"), proj)
	for _, want := range []string{"root rule", "subfolder rule", "worktree-path rule"} {
		assert.Contains(t, proj, want)
	}
	for _, no := range []string{"sibling prefix", "other rule", "global rule"} {
		assert.NotContains(t, proj, no)
	}
	glob := rulesScope(t, rules, "/w/proj/pkg/app", root, "global", 0)
	assert.True(t, strings.HasPrefix(glob, "## Standing rules\n"), glob)
	assert.Contains(t, glob, "global rule")
	assert.NotContains(t, glob, "root rule")
	assert.NotContains(t, glob, "subfolder rule")
	// no project rule: the project part prints nothing
	assert.Equal(t, "", rulesScope(t, []memoryFixtureItem{{Text: "g"}}, "/w/proj", root, "project", 0))
	assert.Equal(t, "", rulesScope(t, []memoryFixtureItem{{Text: "p", Project: "/w/proj"}}, "/w/proj", root, "global", 0))
}

// Each part keeps its own 9,500-character budget with 100+ long rules.
func TestRulesPartsEachFitTheirBudget(t *testing.T) {
	var rules []memoryFixtureItem
	for i := 0; i < 120; i++ {
		text := fmt.Sprintf("rule %03d ", i) + strings.Repeat("x", 150)
		p := ""
		if i%2 == 0 {
			p = "/w/proj/sub"
		}
		rules = append(rules, memoryFixtureItem{Text: text, Project: p})
	}
	for _, scope := range []string{"global", "project"} {
		got := rulesScope(t, rules, "/w/proj/sub", "/w/proj", scope, 0)
		assert.LessOrEqual(t, utf8.RuneCountInString(got)+1, 9500, scope)
		assert.Contains(t, got, "rules not shown", scope)
		assert.Equal(t, 1, strings.Count(got, "## Standing rules"), scope)
	}
}

// The scoped-fact tier of the main memory report uses the same root match.
func TestBuildMemoryReportScopedFactsMatchByRoot(t *testing.T) {
	data := map[string]any{"memories": []memoryFixtureItem{
		{Text: "fact in subfolder", Category: "context", Project: "/w/proj/pkg"},
		{Text: "fact elsewhere", Category: "context", Project: "/w/else"},
	}, "total": 2}
	got := nodeEval(t, map[string]any{"data": data},
		"process.stdout.write(ss.buildMemoryReport(fx.data, 0, '/w/proj/pkg/app', '/w/proj', true) || '');")
	assert.Contains(t, got, "fact in subfolder [context · this project]")
	assert.NotContains(t, got, "fact elsewhere")
}

// The default part stays under the cap at source=compact with a long handoff,
// keeps the output constraint and KRATOS_BIN, and names handoff.md when it cuts.
func TestSessionStartDefaultPartFitsCapWithLongHandoff(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	arena := filepath.Join(cwd, ".claude", ".Arena")
	require.NoError(t, os.MkdirAll(arena, 0o755))
	var b strings.Builder
	b.WriteString("# Session Handoff\n\n## Shipped\n")
	for i := 0; i < 12; i++ {
		b.WriteString("- " + strings.Repeat("h", 900) + "\n")
	}
	b.WriteString("\n## Environment\n")
	for i := 0; i < 15; i++ {
		b.WriteString("- " + strings.Repeat("e", 900) + "\n")
	}
	require.NoError(t, os.WriteFile(filepath.Join(arena, "handoff.md"), []byte(b.String()), 0o644))
	got := runSessionStartIn(t, home, cwd, "compact")
	assert.Less(t, utf8.RuneCountInString(got), 9500)
	assert.Contains(t, got, "Output constraint:")
	assert.Contains(t, got, "KRATOS_BIN:")
	assert.Contains(t, got, "cut by the hook cap")
	assert.Contains(t, got, ".claude/.Arena/handoff.md")
}

func TestResolveGitRootAndProjectRootOrEmpty(t *testing.T) {
	repo, sub, wt := makeRepoWithWorktree(t)
	want := normalizeProjectPath(repo)
	assert.Equal(t, want, projectRootOrEmpty(sub))
	assert.Equal(t, want, projectRootOrEmpty(repo))
	assert.Equal(t, want, projectRootOrEmpty(wt))
	assert.Equal(t, "", projectRootOrEmpty(""))

	plain := t.TempDir()
	assert.Equal(t, normalizeProjectPath(plain), projectRootOrEmpty(plain))
	missing := filepath.Join(repo, "does", "not", "exist")
	assert.Equal(t, normalizeProjectPath(missing), projectRootOrEmpty(missing))
}

func TestMemoryAddStoresProjectRoot(t *testing.T) {
	repo, sub, _ := makeRepoWithWorktree(t)
	useTempDB(t)
	res, err := runCLI(t, "memory", "add", "a rule about roots", "--category", "rule", "--project", sub)
	require.NoError(t, err)
	mem := res["memory"].(map[string]interface{})
	assert.Equal(t, normalizeProjectPath(repo), mem["project"])
	_ = runtime.GOOS
}
