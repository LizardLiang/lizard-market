package cli

import (
	"encoding/json"
	"io"
	"os"
	"strings"
)

// spawnRefusedTailBytes bounds the transcript read: the last attempt is always
// near the end, and a main transcript can pass 60 MB.
const spawnRefusedTailBytes = 4 << 20

// spawnLastAttemptRefused reports whether the newest finished Agent/Task call
// for this subagent type and scope in the session transcript was refused by the harness
// (the auto-mode classifier or a user denial), so the agent never started. A
// refusal by a hook does not count: this gate's own deny writes no spawn to
// the ledger, so the count then stands for an earlier spawn that did run. A
// call with no result yet (the one being decided now) is skipped. Unreadable
// input returns false: the cap stays in force.
func spawnLastAttemptRefused(transcriptPath, target, scope string) bool {
	if transcriptPath == "" || target == "" {
		return false
	}
	f, err := os.Open(transcriptPath)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > spawnRefusedTailBytes {
		if _, err := f.Seek(-spawnRefusedTailBytes, io.SeekEnd); err != nil {
			return false
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	type result struct {
		isError bool
		text    string
	}
	var calls []string
	scopes := map[string]string{}
	results := map[string]result{}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.Contains(line, `"tool_use`) && !strings.Contains(line, `"tool_result"`) {
			continue
		}
		var entry struct {
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Message == nil {
			continue
		}
		var blocks []struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Name  string `json:"name"`
			Input struct {
				SubagentType string `json:"subagent_type"`
				Prompt       string `json:"prompt"`
			} `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(entry.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				if (b.Name == "Agent" || b.Name == "Task") && strings.EqualFold(strings.TrimSpace(b.Input.SubagentType), target) {
					calls = append(calls, b.ID)
					scopes[b.ID] = gateSpawnScope(b.Input.Prompt, target)
				}
			case "tool_result":
				results[b.ToolUseID] = result{isError: b.IsError, text: string(b.Content)}
			}
		}
	}
	for i := len(calls) - 1; i >= 0; i-- {
		r, done := results[calls[i]]
		if !done {
			continue
		}
		// The refusal must be for the same scope as the spawn it excuses, and
		// carry the harness's own wording: an agent that ran and failed with
		// "permission denied" in its error did run.
		return r.isError && scopes[calls[i]] == scope && !strings.Contains(r.text, "hook error") &&
			(strings.Contains(r.text, "Permission for this action was denied") || strings.Contains(r.text, "The user doesn't want to proceed"))
	}
	return false
}
