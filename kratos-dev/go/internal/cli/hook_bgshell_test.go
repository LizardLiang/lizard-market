package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Line shapes below come from real Ares transcripts: a background start is a user entry whose toolUseResult
// carries backgroundTaskId, and its end is a queued_command attachment holding
// a <task-notification>.

func bgStartLine(taskID, resultText string, ts time.Time) string {
	return bgStartLineWith(taskID, resultText, ts, nil)
}

// bgStartLineWith adds fields to the toolUseResult of a start entry, such as the
// timedOutAfterMs and subagentCapApplied the harness writes when it
// auto-backgrounds a command.
func bgStartLineWith(taskID, resultText string, ts time.Time, extra map[string]any) string {
	res := map[string]any{"stdout": "", "backgroundTaskId": taskID}
	for k, v := range extra {
		res[k] = v
	}
	b, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": rfc3339(ts),
		"message": map[string]any{"role": "user", "content": []map[string]any{
			{"type": "tool_result", "tool_use_id": "toolu_" + taskID, "content": resultText},
		}},
		"toolUseResult": res,
	})
	return string(b)
}

func bgAutoLine(taskID string, ts time.Time) string {
	return bgStartLineWith(taskID, "Command was moved to the background (ID: "+taskID+") after running for 180s.", ts,
		map[string]any{"timedOutAfterMs": 180000, "subagentCapApplied": true})
}

func bgHandbackLine(ts time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": rfc3339(ts),
		"message": map[string]any{"content": []map[string]any{
			{"type": "tool_use", "id": "toolu_hb", "name": "SubagentHandback", "input": map[string]any{"message": "done"}},
		}},
	})
	return string(b)
}

func bgRunningLine(taskID string, ts time.Time) string {
	return bgStartLine(taskID, "Command running in background with ID: "+taskID+". Output is being written to: x.output.", ts)
}

func bgMovedLine(taskID string, ts time.Time) string {
	return bgStartLine(taskID, "Command was moved to the background (ID: "+taskID+") after running for 180s.", ts)
}

func bgStringResultLine(ts time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"type":          "user",
		"timestamp":     rfc3339(ts),
		"message":       map[string]any{"role": "user", "content": "plain text"},
		"toolUseResult": "Error: some tool failed",
	})
	return string(b)
}

func bgStopLine(name, key, taskID string, ts time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": rfc3339(ts),
		"message": map[string]any{"content": []map[string]any{
			{"type": "tool_use", "id": "toolu_stop", "name": name, "input": map[string]any{key: taskID}},
		}},
	})
	return string(b)
}

func TestHasOutstandingShellTask(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"running in background, no notice", []string{bgRunningLine("bk1", ago(time.Minute))}, true},
		{"moved to background, no notice", []string{bgMovedLine("bk1", ago(time.Minute))}, true},
		{"completed notice follows", []string{bgRunningLine("bk1", ago(2*time.Minute)), handbackTaskNotificationLineAt("bk1", "completed", ago(time.Minute))}, false},
		{"killed notice follows", []string{bgRunningLine("bk1", ago(2*time.Minute)), handbackTaskNotificationLineAt("bk1", "killed", ago(time.Minute))}, false},
		{"notice for another task", []string{bgRunningLine("bk1", ago(2*time.Minute)), handbackTaskNotificationLineAt("bk2", "completed", ago(time.Minute))}, true},
		{"one of two ended", []string{bgRunningLine("bk1", ago(3*time.Minute)), bgRunningLine("bk2", ago(2*time.Minute)), handbackTaskNotificationLineAt("bk1", "completed", ago(time.Minute))}, true},
		{"both ended", []string{bgRunningLine("bk1", ago(3*time.Minute)), bgRunningLine("bk2", ago(2*time.Minute)), handbackTaskNotificationLineAt("bk1", "completed", ago(time.Minute)), handbackTaskNotificationLineAt("bk2", "failed", ago(time.Minute))}, false},
		{"TaskStop call", []string{bgRunningLine("bk1", ago(2*time.Minute)), bgStopLine("TaskStop", "task_id", "bk1", ago(time.Minute))}, false},
		{"KillShell call", []string{bgRunningLine("bk1", ago(2*time.Minute)), bgStopLine("KillShell", "shell_id", "bk1", ago(time.Minute))}, false},
		{"auto-backgrounded on timeout is not a wait", []string{bgAutoLine("bk1", ago(time.Minute))}, false},
		{"timedOutAfterMs alone marks auto", []string{bgStartLineWith("bk1", "moved", ago(time.Minute), map[string]any{"timedOutAfterMs": 120000})}, false},
		{"subagentCapApplied alone marks auto", []string{bgStartLineWith("bk1", "moved", ago(time.Minute), map[string]any{"subagentCapApplied": true})}, false},
		{"explicit and auto open together", []string{bgRunningLine("bk1", ago(3*time.Minute)), bgAutoLine("bk2", ago(2*time.Minute))}, true},
		{"explicit one ended, auto one open", []string{bgRunningLine("bk1", ago(3*time.Minute)), bgAutoLine("bk2", ago(2*time.Minute)), handbackTaskNotificationLineAt("bk1", "completed", ago(time.Minute))}, false},
		{"hand-back attempt after the start", []string{bgRunningLine("bk1", ago(3*time.Minute)), bgHandbackLine(ago(time.Minute))}, false},
		{"hand-back attempt before the start", []string{bgHandbackLine(ago(3 * time.Minute)), bgRunningLine("bk1", ago(time.Minute))}, true},
		{"older than the stall timeout", []string{bgRunningLine("bk1", ago(45*time.Minute))}, false},
		{"string toolUseResult is not a start", []string{bgStringResultLine(ago(time.Minute))}, false},
		{"no background task", []string{userPromptLine("implement")}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "agent.jsonl")
			if err := os.WriteFile(p, []byte(strings.Join(c.lines, "\n")+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if got := hasOutstandingShellTask(p, now); got != c.want {
				t.Fatalf("hasOutstandingShellTask = %v, want %v", got, c.want)
			}
		})
	}

	t.Run("start without a timestamp", func(t *testing.T) {
		var m map[string]any
		if err := json.Unmarshal([]byte(bgRunningLine("bk1", now)), &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "timestamp")
		b, _ := json.Marshal(m)
		p := filepath.Join(t.TempDir(), "agent.jsonl")
		if err := os.WriteFile(p, append(b, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
		if hasOutstandingShellTask(p, now) {
			t.Fatal("an unbounded wait must not count")
		}
	})
	t.Run("missing file", func(t *testing.T) {
		if hasOutstandingShellTask(filepath.Join(t.TempDir(), "none.jsonl"), now) {
			t.Fatal("unreadable transcript must not count")
		}
	})
}

// TestAresStopAllowsBackgroundShellWait pins the stop gate: a waiting message
// is let through while a background shell task runs, and the Final Block checks
// run once it ends.
func TestAresStopAllowsBackgroundShellWait(t *testing.T) {
	payload := func(root, sess, agent, main string) string {
		b, _ := json.Marshal(map[string]interface{}{
			"agent_type":             "kratos:ares",
			"agent_id":               agent,
			"cwd":                    root,
			"session_id":             sess,
			"transcript_path":        main,
			"last_assistant_message": "Waiting for the full vitest suite to finish.",
		})
		return string(b)
	}
	now := time.Now()

	t.Run("task running: allow, state file untouched", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG1", "aresBG1", bgRunningLine("bk1", now))
		resp := runSubagentStop(t, payload(root, "sessBG1", "aresBG1", main))
		if !resp.allowed() {
			t.Fatalf("expected allow while a background shell task runs, got block: %q", resp.Reason)
		}
		if _, err := os.Stat(gateStatePath(root, "", "ares-stop-state.json")); err == nil {
			t.Error("the wait must not write ares-stop-state.json")
		}
	})

	t.Run("explicit task started 10 minutes ago, completion words: still exempt", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG4", "aresBG4", bgRunningLine("bk1", now.Add(-10*time.Minute)))
		in := strings.Replace(payload(root, "sessBG4", "aresBG4", main), "Waiting for the full vitest suite to finish.", "All tasks complete. I changed hook.go.", 1)
		if resp := runSubagentStop(t, in); !resp.allowed() {
			t.Fatalf("expected allow for an explicit background task, got block: %q", resp.Reason)
		}
	})

	t.Run("auto-backgrounded task: checks run", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG5", "aresBG5", bgAutoLine("bk1", now.Add(-10*time.Minute)))
		in := strings.Replace(payload(root, "sessBG5", "aresBG5", main), "Waiting for the full vitest suite to finish.", "All tasks complete. I changed hook.go.", 1)
		if resp := runSubagentStop(t, in); resp.allowed() {
			t.Fatal("expected block: an auto-backgrounded task is not a wait")
		}
	})

	t.Run("hand-back attempt after the start: checks run", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG6", "aresBG6", bgRunningLine("bk1", now.Add(-10*time.Minute)), bgHandbackLine(now.Add(-time.Minute)))
		if resp := runSubagentStop(t, payload(root, "sessBG6", "aresBG6", main)); resp.allowed() {
			t.Fatal("expected block once Ares attempted a hand-back")
		}
	})

	t.Run("explicit and auto tasks open: exempt", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG7", "aresBG7", bgRunningLine("bk1", now.Add(-10*time.Minute)), bgAutoLine("bk2", now.Add(-9*time.Minute)))
		if resp := runSubagentStop(t, payload(root, "sessBG7", "aresBG7", main)); !resp.allowed() {
			t.Fatalf("expected allow with an explicit task open, got block: %q", resp.Reason)
		}
	})

	t.Run("task ended: checks run", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG2", "aresBG2", bgRunningLine("bk1", now), handbackTaskNotificationLine("bk1", "completed"))
		if resp := runSubagentStop(t, payload(root, "sessBG2", "aresBG2", main)); resp.allowed() {
			t.Fatal("expected block once the task ended and no Final Block exists")
		}
	})

	t.Run("task stopped by TaskStop: checks run", func(t *testing.T) {
		root := t.TempDir()
		main := writeHandbackTranscript(t, "sessBG3", "aresBG3", bgRunningLine("bk1", now), bgStopLine("TaskStop", "task_id", "bk1", now))
		if resp := runSubagentStop(t, payload(root, "sessBG3", "aresBG3", main)); resp.allowed() {
			t.Fatal("expected block once the task was stopped")
		}
	})
}
