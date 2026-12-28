package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memorySearchResult struct {
	Category string `json:"category"`
	Project  string `json:"project"`
	Memories []struct {
		Text string `json:"text"`
	} `json:"memories"`
	Count int `json:"count"`
	Total int `json:"total"`
}

func memorySearch(t *testing.T, args ...string) (memorySearchResult, string) {
	t.Helper()
	cmd := MemoryCmd()
	cmd.SetArgs(append([]string{"search"}, args...))
	var out bytes.Buffer
	cmd.SetOut(&out)
	require.NoError(t, cmd.Execute())
	var res memorySearchResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &res))
	return res, out.String()
}

func (r memorySearchResult) texts() []string {
	texts := []string{}
	for _, m := range r.Memories {
		texts = append(texts, m.Text)
	}
	return texts
}

func memoryAddRow(t *testing.T, text, category, project string) {
	t.Helper()
	cmd := MemoryAddCmd()
	cmd.SetArgs([]string{text, "--category", category, "--project", project, "--force"})
	cmd.SetOut(&bytes.Buffer{})
	require.NoError(t, cmd.Execute())
}

func TestMemorySearch(t *testing.T) {
	setupMemoryTestDB(t)
	project := t.TempDir()
	memoryAddRow(t, "Prefers TABS over spaces", "preference", "")
	memoryAddRow(t, "tabs in Makefiles", "context", project)
	memoryAddRow(t, "uses 100% coverage", "context", "")
	memoryAddRow(t, "ÉCOLE is the demo tenant", "context", "")

	t.Run("match ignores case", func(t *testing.T) {
		res, _ := memorySearch(t, "Tabs")
		assert.ElementsMatch(t, []string{"Prefers TABS over spaces", "tabs in Makefiles"}, res.texts())
		assert.Equal(t, 2, res.Count)
		assert.Equal(t, 2, res.Total)
		assert.Equal(t, "all", res.Category)
	})
	t.Run("match ignores case beyond ASCII", func(t *testing.T) {
		res, _ := memorySearch(t, "école")
		assert.Equal(t, []string{"ÉCOLE is the demo tenant"}, res.texts())
	})
	t.Run("wildcard characters are literal", func(t *testing.T) {
		res, _ := memorySearch(t, "%")
		assert.Equal(t, []string{"uses 100% coverage"}, res.texts())
	})
	t.Run("no match is an empty list", func(t *testing.T) {
		res, raw := memorySearch(t, "nothing like this")
		assert.Empty(t, res.Memories)
		assert.Contains(t, raw, `"memories":[]`)
		assert.Equal(t, 0, res.Total)
	})
	t.Run("category filter", func(t *testing.T) {
		res, _ := memorySearch(t, "tabs", "--category", "preference")
		assert.Equal(t, []string{"Prefers TABS over spaces"}, res.texts())
	})
	t.Run("project filter", func(t *testing.T) {
		res, _ := memorySearch(t, "tabs", "--project", project)
		assert.Equal(t, []string{"tabs in Makefiles"}, res.texts())
		assert.NotEmpty(t, res.Project)
	})
	t.Run("limit caps the list, total counts every match", func(t *testing.T) {
		res, _ := memorySearch(t, "tabs", "--limit", "1")
		assert.Equal(t, 1, res.Count)
		assert.Equal(t, 2, res.Total)
	})
	t.Run("default limit is 20", func(t *testing.T) {
		for i := range 25 {
			memoryAddRow(t, fmt.Sprintf("bulk row %d", i), "context", "")
		}
		res, _ := memorySearch(t, "bulk row")
		assert.Equal(t, 20, res.Count)
		assert.Equal(t, 25, res.Total)
		all, _ := memorySearch(t, "bulk row", "--limit", "0")
		assert.Equal(t, 25, all.Count)
	})
	t.Run("blank text is refused", func(t *testing.T) {
		cmd := MemoryCmd()
		cmd.SetArgs([]string{"search", "  "})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		assert.Error(t, cmd.Execute())
	})
}
