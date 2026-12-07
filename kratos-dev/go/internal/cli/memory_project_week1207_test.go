package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/LizardLiang/lizard-market/plugins/kratos/internal/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func memoryAddIn(t *testing.T, text, project string) {
	t.Helper()
	cmd := MemoryAddCmd()
	cmd.SetArgs([]string{text, "--category", "context", "--project", project, "--force"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	require.NoError(t, cmd.Execute())
}

func memoryListTexts(t *testing.T, project string) []string {
	t.Helper()
	cmd := MemoryListCmd()
	cmd.SetArgs([]string{"--project", project})
	var out bytes.Buffer
	cmd.SetOut(&out)
	require.NoError(t, cmd.Execute())
	var res struct {
		Memories []struct {
			Text string `json:"text"`
		} `json:"memories"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &res))
	var texts []string
	for _, m := range res.Memories {
		texts = append(texts, m.Text)
	}
	return texts
}

// `memory add --project X` stores the git root, so `memory list --project X`
// resolves X the same way, and rows stored earlier under a subfolder or a
// worktree path of that root still list.
func TestMemoryListResolvesProjectLikeAddWeek1207(t *testing.T) {
	repo, sub, wt := makeRepoWithWorktree(t)
	setupMemoryTestDB(t)

	memoryAddIn(t, "added from subfolder", sub)
	memoryAddIn(t, "added from worktree", wt)
	conn, err := db.GetConnection()
	require.NoError(t, err)
	for text, proj := range map[string]string{
		"legacy subfolder row": normalizeProjectPath(sub),
		"legacy worktree row":  normalizeProjectPath(filepath.Join(repo, ".claude", "worktrees", "x")),
		"sibling prefix row":   normalizeProjectPath(repo) + "-other",
	} {
		_, err = conn.Exec(`INSERT INTO user_memories (text, category, project, created_at) VALUES (?, 'context', ?, 1)`, text, proj)
		require.NoError(t, err)
	}
	require.NoError(t, conn.Close())

	for name, dir := range map[string]string{"root": repo, "subfolder": sub, "worktree": wt} {
		got := memoryListTexts(t, dir)
		assert.ElementsMatch(t, []string{"added from subfolder", "added from worktree", "legacy subfolder row", "legacy worktree row"}, got, name)
	}

	// Outside a repository the path is matched exactly, never as a prefix.
	plain := t.TempDir()
	inner := filepath.Join(plain, "inner")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	memoryAddIn(t, "inner fact", inner)
	assert.Equal(t, []string{"inner fact"}, memoryListTexts(t, inner))
	assert.Empty(t, memoryListTexts(t, plain), "a non-repo folder must not list the projects below it")
}

func TestGitPathOutputRejectsOldGitEcho(t *testing.T) {
	for in, want := range map[string]bool{
		"C:/work/repo/.git\n":                  true,
		"/work/repo/.git":                      true,
		"--path-format=absolute\n../.git":      false,
		"--path-format=absolute":               false,
		".git":                                 false,
		"../.git":                              false,
		"":                                     false,
		"/work/a\n/work/b":                     false,
		"fatal: not a git repository (or any)": false,
	} {
		_, ok := gitPathOutput([]byte(in))
		assert.Equal(t, want, ok, in)
	}
}
