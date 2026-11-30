package cli

import (
	"bufio"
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
// a TaskStop/KillShell call after it. A task older than handbackStallTimeout,
// or one whose start carries no parseable timestamp, is not outstanding, so the
// wait stays bounded the way the child wait is.
func hasOutstandingShellTask(path string, now time.Time) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	started := map[string]time.Time{}
	done := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		var e bgShellLine
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		switch e.Type {
		case "assistant":
			if e.Message == nil {
				continue
			}
			for _, b := range handbackParseBlocks(e.Message.Content) {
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
			}
			if json.Unmarshal(e.ToolUseResult, &res) == nil && res.BackgroundTaskID != "" {
				if ts, ok := parseHandbackTimestamp(e.Timestamp); ok {
					started[res.BackgroundTaskID] = ts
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
	for id, at := range started {
		if !done[id] && now.Sub(at) < handbackStallTimeout {
			return true
		}
	}
	return false
}

// bgShellNotified marks every task named by a <task-notification> in text,
// whatever its status, as ended.
func bgShellNotified(text string, done map[string]bool) {
	for _, m := range handbackTaskNotificationRE.FindAllStringSubmatch(text, -1) {
		done[m[1]] = true
	}
}
