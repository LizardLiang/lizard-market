package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"time"
)

// bgShellLine is the subset of one transcript entry that records a background
// shell task: the tool_result that starts it (toolUseResult.backgroundTaskId),
// the <task-notification> that ends it, and the TaskStop or KillShell call that
// kills it. toolUseResult stays raw because other tools write a string there.
type bgShellLine struct {
	Type          string          `json:"type"`
	Timestamp     string          `json:"timestamp"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Message       *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment *struct {
		Prompt json.RawMessage `json:"prompt"`
	} `json:"attachment"`
}

// hasOutstandingShellTask reports whether the transcript at path shows a
// background shell task that started and has neither a <task-notification> nor
// a TaskStop/KillShell call after it. A task is not outstanding when it is
// older than handbackStallTimeout, when its start carries no parseable
// timestamp, when a SubagentHandback call follows the newest open task's start,
// or when every open task was auto-backgrounded by the harness on a command
// timeout (the start result carries timedOutAfterMs or subagentCapApplied)
// rather than started with run_in_background. A server started on purpose with
// run_in_background that never notifies keeps the wait open for up to
// handbackStallTimeout; this hook does not detect it.
func hasOutstandingShellTask(path string, now time.Time) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	type startInfo struct {
		at   time.Time
		seq  int
		auto bool
	}
	started := map[string]startInfo{}
	done := map[string]bool{}
	handbackSeq := -1
	seq := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte("backgroundTaskId")) && !bytes.Contains(line, []byte("task-notification")) &&
			!bytes.Contains(line, []byte("TaskStop")) && !bytes.Contains(line, []byte("KillShell")) &&
			!bytes.Contains(line, []byte("SubagentHandback")) {
			continue
		}
		seq++
		var e bgShellLine
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		switch e.Type {
		case "assistant":
			if e.Message == nil {
				continue
			}
			for _, b := range handbackParseBlocks(e.Message.Content) {
				if b.Type == "tool_use" && b.Name == "SubagentHandback" {
					handbackSeq = seq
					continue
				}
				if b.Type != "tool_use" || (b.Name != "TaskStop" && b.Name != "KillShell") {
					continue
				}
				var in struct {
					TaskID  string `json:"task_id"`
					ShellID string `json:"shell_id"`
				}
				if json.Unmarshal(b.Input, &in) != nil {
					continue
				}
				if in.TaskID != "" {
					done[in.TaskID] = true
				}
				if in.ShellID != "" {
					done[in.ShellID] = true
				}
			}
		case "user":
			var res struct {
				BackgroundTaskID string `json:"backgroundTaskId"`
				TimedOutAfterMs  int    `json:"timedOutAfterMs"`
				SubagentCap      bool   `json:"subagentCapApplied"`
			}
			if json.Unmarshal(e.ToolUseResult, &res) == nil && res.BackgroundTaskID != "" {
				if ts, ok := parseHandbackTimestamp(e.Timestamp); ok {
					started[res.BackgroundTaskID] = startInfo{at: ts, seq: seq, auto: res.TimedOutAfterMs > 0 || res.SubagentCap}
				}
			}
			if e.Message == nil {
				continue
			}
			if s, ok := handbackRawString(e.Message.Content); ok {
				bgShellNotified(s, done)
				continue
			}
			for _, b := range handbackParseBlocks(e.Message.Content) {
				if b.Type == "text" {
					bgShellNotified(b.Text, done)
				}
			}
		case "attachment":
			if e.Attachment != nil {
				bgShellNotified(handbackBlockText(e.Attachment.Prompt), done)
			}
		}
	}
	if sc.Err() != nil {
		return false
	}
	open, newest, explicit := false, -1, false
	for id, st := range started {
		if done[id] || now.Sub(st.at) >= handbackStallTimeout {
			continue
		}
		open = true
		if st.seq > newest {
			newest = st.seq
		}
		if !st.auto {
			explicit = true
		}
	}
	return open && explicit && handbackSeq < newest
}

// bgShellNotified marks every task named by a <task-notification> in text,
// whatever its status, as ended.
func bgShellNotified(text string, done map[string]bool) {
	for _, m := range handbackTaskNotificationRE.FindAllStringSubmatch(text, -1) {
		done[m[1]] = true
	}
}
