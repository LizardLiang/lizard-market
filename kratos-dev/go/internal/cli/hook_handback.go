package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// The Hermes hand-back gate. One PreToolUse hook, matched on the
// SubagentHandback tool, stops Hermes from delivering its verdict before its
// own review children have reported.
//
// Hermes spawns three review children (and, after that, validation agents)
// through the Task tool. Every one of those spawns is async: the tool result
// is "Async agent launched successfully", not the child's findings. A child's
// real report arrives later, as an <agent-message from="…"> entry in
// Hermes's own transcript, and that arrival resumes Hermes. Nothing stopped
// Hermes from calling SubagentHandback the moment its own first pass ended,
// before any child had reported — the 09-17 incident, where two
// confirmed BLOCKERs never reached the caller.
//
// This gate reads Hermes's own subagent transcript, matches each launch to
// its own report or terminal notification, and denies the hand-back while
// any launched child is still outstanding — UNLESS the transcript shows no
// progress for handbackStallTimeout, in which case it releases the hand-back
// (no decision) with a visible additionalContext naming who never reported.
// It never allows outright, and it holds no state of its own: every call
// recomputes its verdict from the transcript and the clock. The stateless
// redesign replaced a denial counter that counted consecutive DENIALS, not
// elapsed time — three retries of one denied tool call (routine for a model)
// tripped it and reopened the gate with all three children still outstanding,
// reproducing the 09-17 incident through the gate meant to stop it.
//
// Counting is scoped to JSON structure, not raw substring search. Hermes
// itself, or one of its children, can Read or Grep this very file, this
// plan, or a fixture that quotes "Async agent launched successfully" or
// <agent-message from="…"> in plain prose — a raw text scan over the
// transcript would count that quoted text as a real launch or report and
// deny every hand-back forever. Scoping a launch to a tool_result whose
// tool_use_id answers a real Agent/Task tool_use, and scoping a report to a
// non-tool-result entry, keeps an unrelated Read/Grep result inert.

// handbackStallTimeout bounds how long this gate keeps denying with no
// forward motion. Real data for calibration (09-17 transcript):
// children finished 11 to 22 minutes after launch, and the longest gap
// between two sibling finishes was 8 minutes — 30 minutes clears both with
// room to spare before the gate lets a hand-back through with children still
// missing.
const handbackStallTimeout = 30 * time.Minute

// handbackNow is the clock this gate reads, a package variable so a test can
// inject a fixed time instead of racing the real one.
var handbackNow = time.Now

// handbackAsyncLaunchMarker is the literal text the harness returns as a tool
// result when a subagent spawns a child asynchronously.
const handbackAsyncLaunchMarker = "Async agent launched successfully"

// handbackLaunchIDRE pairs a launch marker with the child's agent id, printed
// on the same transcript line as "agentId: <id>". Used only as a fallback —
// scanHandbackTranscript prefers the structured toolUseResult.agentId field
// on the same JSONL entry when it is present.
var handbackLaunchIDRE = regexp.MustCompile(`agentId:\s*([A-Za-z0-9_-]+)`)

// handbackReportRE matches a child's hand-back arriving in the parent's own
// transcript: <agent-message from="<agentId>">. Operates on already
// JSON-decoded text, where a `"` is a real quote character, not `\"`.
var handbackReportRE = regexp.MustCompile(`<agent-message from="([^"]+)">`)

// handbackTaskNotificationRE pulls the task id out of a <task-notification>
// block, regardless of its <status>. A child that crashed, was stopped, or
// otherwise never sends an <agent-message> still ends with one of these —
// without it, a dead child would leave the gate denying forever.
var handbackTaskNotificationRE = regexp.MustCompile(`(?s)<task-notification>.*?<task-id>([^<]+)</task-id>`)

func handbackGateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "handback-gate",
		Short: "Handle PreToolUse for SubagentHandback — deny Hermes's hand-back until every launched child has finished",
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				debugLog("handback-gate: stdin read error: %v", err)
				return nil
			}
			handleHandbackGate(raw)
			return nil
		},
	}
}

// handleHandbackGate runs the gate for one raw PreToolUse payload and prints
// the decision, if any. Every error path is silent and non-blocking, the
// same contract handleEditGate keeps.
func handleHandbackGate(raw []byte) {
	var input preToolUseInput
	if err := json.Unmarshal(raw, &input); err != nil {
		debugLog("handback-gate: json parse error: %v", err)
		return
	}

	res := handbackGateDecision(input)
	emitPreToolUseDecision(res.Decision, res.Reason, res.AdditionalContext)
}

// handbackGateResult is one gate verdict. Decision "" means the tool call is
// not blocked — either nothing to say at all, or the stall-timeout release
// below, which still has something to say without blocking it.
type handbackGateResult struct {
	Decision string // "" (no decision) or "deny"
	Reason   string
	// AdditionalContext is set only on a release: Decision stays "" (the
	// hand-back proceeds), but the children that stalled or died are named so
	// the report can mark them parent-only (Hermes) or write
	// `Reach: child failed (...)` (Ares).
	AdditionalContext string
}

// handbackGateDecision is the whole policy, as a pure function of the
// payload and the clock (handbackNow), so the table test can exercise every
// branch without touching a real transcript for the "no decision" cases, and
// a time-based test can inject a fixed clock instead of racing the real one.
func handbackGateDecision(input preToolUseInput) handbackGateResult {
	if input.ToolName != "SubagentHandback" {
		return handbackGateResult{}
	}

	agentType := strings.ToLower(input.AgentType)

	// Ares and Hephaestus deliver their final report as this very tool call's
	// own input.message — no transcript read needed, the content is right
	// here before the call even completes. Denying here, not only at
	// SubagentStop, catches a missing report before the agent's turn ends at
	// all.
	if strings.Contains(agentType, "ares") {
		//
		// Ares's reach-check child runs async, like Hermes's review
		// children: a hand-back that lands before the child reports leaves
		// the report to arrive on a finished agent. Wait for the child first;
		// the content gate below runs only once none is outstanding.
		child, waited := outstandingChildDecision(handbackTranscriptPath(input), input, true)
		if waited && child.Decision == "deny" {
			return child
		}
		failures := aresReportFailures(input.ToolInput.Message, subagentStopInput{
			Cwd:                 input.Cwd,
			TranscriptPath:      input.TranscriptPath,
			AgentTranscriptPath: handbackTranscriptPath(input),
		})
		if f, ok := handbackSizeFailure(input.ToolInput.Message, "ares"); ok {
			failures = append(failures, f)
		}
		res := handbackContentGateDecision("ares", gateStatePath(input.Cwd, "", "ares-handback-state.json"), input.AgentID, failures)
		if waited && res.Decision == "" {
			res.AdditionalContext = child.AdditionalContext
		}
		return res
	}
	if strings.Contains(agentType, "hephaestus") {
		failures := hephaestusSectionFailures(input.ToolInput.Message)
		return handbackContentGateDecision("hephaestus", gateStatePath(input.Cwd, "", "hephaestus-handback-state.json"), input.AgentID, failures)
	}

	if !strings.Contains(agentType, "hermes") {
		return handbackGateResult{}
	}

	res, waited := outstandingChildDecision(handbackTranscriptPath(input), input, false)
	if waited && res.Decision == "deny" {
		return res
	}
	if f, ok := handbackSizeFailure(input.ToolInput.Message, "hermes"); ok {
		size := handbackContentGateDecision("hermes", gateStatePath(input.Cwd, "", "hermes-handback-state.json"), input.AgentID, []string{f})
		if size.Decision == "deny" {
			return size
		}
	}
	return res
}

// Hand-back size caps. Every hand-back lands in the orchestrator's context in
// full: 2026-10-22 → 10-28 the Ares checkpoints ran 8–13 KB each (53 of them)
// and one Hermes hand-back was 55 KB, the main driver of 18 compactions in one
// session, after which environment facts were lost and re-derived from the
// raw transcript. The report body belongs in a file; the hand-back carries
// the Final Block / verdict and the file's path. Counted in characters, the
// unit the model sees; capped at gateMaxBlocks denials like every other
// content check.
const (
	aresHandbackMaxChars   = 10000
	hermesHandbackMaxChars = 10000
)

// handbackSizeFailure returns the failure text when message exceeds max.
func handbackSizeFailure(message, agent string) (string, bool) {
	max := aresHandbackMaxChars
	if agent == "hermes" {
		max = hermesHandbackMaxChars
	}
	n := len([]rune(message))
	if n <= max {
		return "", false
	}
	where := rewriteStateText(".claude/feature/<name>/implementation-notes.md or the session scratchpad")
	if agent == "hermes" {
		where = rewriteStateText(".claude/feature/<name>/code-review.md or .claude/tmp/hermes-review-<timestamp>.md")
	}
	return fmt.Sprintf("report is %d chars (cap %d, %d over) — do not trim it a few lines at a time: write the full report to %s, then hand back only the summary block and that path", n, max, n-max, where), true
}

// handbackChildState is what one scan of an agent's own transcript says about
// the children it launched. Missing holds the launched ids that neither
// finished nor died, sorted. Dead maps a launched id to the error line its own
// transcript ends in.
type handbackChildState struct {
	Missing      []string
	Dead         map[string]string
	LastProgress time.Time
	HasProgress  bool
}

// scanOutstandingChildren reads the transcript at path and classifies every
// launched child. A child counts as dead when its own transcript (resolved from
// the main transcript path and session id the way gateAgentTurns does) ends in
// an API error: Claude Code sends no report or notification for it, so nothing
// else would release the parent. A missing or unreadable child transcript keeps
// the child outstanding, because it may not exist yet right after the launch.
func scanOutstandingChildren(path, transcriptPath, sessionID string) (handbackChildState, error) {
	launched, finished, launchedAt, last, has, err := scanHandbackTranscript(path)
	if err != nil {
		return handbackChildState{}, err
	}
	st := handbackChildState{Dead: map[string]string{}, LastProgress: last, HasProgress: has}
	restart, restarted := latestSessionStart(transcriptPath)
	for id := range launched {
		if finished[id] {
			continue
		}
		childPath := subagentTranscriptPath(transcriptPath, sessionID, id)
		if line, ok := childAPIError(childPath); ok {
			st.Dead[id] = line
			continue
		}
		if restarted {
			if at, ok := launchedAt[id]; ok && at.Before(restart) {
				if end, ok := childLastTimestamp(childPath); ok && end.Before(restart) {
					st.Dead[id] = "lost when the session restarted at " + restart.UTC().Format("15:04") + " UTC"
					continue
				}
			}
		}
		st.Missing = append(st.Missing, id)
	}
	sort.Strings(st.Missing)
	return st, nil
}

// latestSessionStart returns the timestamp of the newest SessionStart resume or
// startup hook attachment in the main transcript at path. A session restart
// stops every running background child without a report or notification in
// the parent's transcript, so this instant bounds when a silent child died.
// A compact does not stop children and is not counted. ok is false on a read
// error or when no such attachment exists: the caller then changes nothing.
func latestSessionStart(path string) (time.Time, bool) {
	if path == "" {
		return time.Time{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()

	var latest time.Time
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		raw := sc.Bytes()
		if !bytes.Contains(raw, []byte(`"hook_success"`)) || !bytes.Contains(raw, []byte(`SessionStart`)) {
			continue
		}
		var entry struct {
			Type       string `json:"type"`
			Timestamp  string `json:"timestamp"`
			Attachment *struct {
				Type      string `json:"type"`
				HookName  string `json:"hookName"`
				HookEvent string `json:"hookEvent"`
			} `json:"attachment"`
		}
		if json.Unmarshal(raw, &entry) != nil || entry.Type != "attachment" || entry.Attachment == nil || entry.Attachment.Type != "hook_success" {
			continue
		}
		name := entry.Attachment.HookName
		if name != "SessionStart:resume" && name != "SessionStart:startup" && !(name == "" && entry.Attachment.HookEvent == "SessionStart") {
			continue
		}
		if ts, ok := parseHandbackTimestamp(entry.Timestamp); ok && (!found || ts.After(latest)) {
			latest, found = ts, true
		}
	}
	if err := sc.Err(); err != nil {
		debugLog("handback-gate: session-start scan failed for %s: %v", path, err)
		return time.Time{}, false
	}
	return latest, found
}

// childLastTimestamp returns the timestamp of the last entry in a child
// transcript that carries one. ok is false when the file is missing, unreadable
// or has no timestamp, which keeps the child outstanding.
func childLastTimestamp(path string) (time.Time, bool) {
	if path == "" {
		return time.Time{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()

	var last time.Time
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var entry struct {
			Timestamp string `json:"timestamp"`
		}
		if json.Unmarshal(sc.Bytes(), &entry) != nil {
			continue
		}
		if ts, ok := parseHandbackTimestamp(entry.Timestamp); ok && (!found || ts.After(last)) {
			last, found = ts, true
		}
	}
	if sc.Err() != nil {
		return time.Time{}, false
	}
	return last, found
}

// childAPIError reports whether the last assistant entry of the child
// transcript at path is an API error, and returns the first line of its text.
// Claude Code marks that entry with "isApiErrorMessage":true.
func childAPIError(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()

	line, isErr := "", false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		raw := sc.Bytes()
		// Parse JSON only for the lines that matter: an API-error marker, or
		// an assistant entry that supersedes an earlier error. Every other
		// line (tool results, user turns) is skipped on a substring check.
		if !bytes.Contains(raw, []byte(`"isApiErrorMessage"`)) {
			if bytes.Contains(raw, []byte(`"type":"assistant"`)) {
				isErr, line = false, ""
			}
			continue
		}
		var entry handbackLine
		if json.Unmarshal(raw, &entry) != nil || entry.Type != "assistant" || entry.Message == nil {
			continue
		}
		isErr, line = false, ""
		if !entry.IsAPIError {
			continue
		}
		for _, b := range handbackParseBlocks(entry.Message.Content) {
			if b.Type == "text" && strings.HasPrefix(strings.TrimSpace(b.Text), "API Error") {
				isErr = true
				line = strings.TrimSpace(strings.SplitN(strings.TrimSpace(b.Text), "\n", 2)[0])
				break
			}
		}
	}
	if err := sc.Err(); err != nil {
		debugLog("handback-gate: child transcript scan failed for %s: %v", path, err)
		return "", false
	}
	return line, isErr
}

// outstandingChildDecision is the wait-for-children policy the Hermes and the
// Ares hand-back gates share. done is false when the gate has nothing to say
// (no path, unreadable transcript, no outstanding or dead child, or no usable
// timestamp to measure a stall against) and the caller carries on. When done
// is true the result is either a deny, or a release carrying an
// AdditionalContext that names what never reported.
func outstandingChildDecision(path string, input preToolUseInput, ares bool) (handbackGateResult, bool) {
	if path == "" {
		return handbackGateResult{}, false
	}
	st, err := scanOutstandingChildren(path, input.TranscriptPath, input.SessionID)
	if err != nil {
		debugLog("handback-gate: transcript read error for %s: %v", path, err)
		return handbackGateResult{}, false
	}
	if len(st.Missing) == 0 {
		if len(st.Dead) == 0 {
			return handbackGateResult{}, false
		}
		return handbackGateResult{AdditionalContext: handbackDeadContext(st.Dead, ares)}, true
	}
	if !st.HasProgress {
		// No launch or finish event anywhere in the transcript carries a
		// parseable timestamp, so the stall clock has nothing to measure
		// against — this gate cannot tell a fresh launch from a genuine
		// stall. Fail open, the same discipline an unreadable transcript
		// gets above, rather than deny with no way to ever release.
		debugLog("handback-gate: no usable timestamp in %s, failing open with %d missing", path, len(st.Missing))
		return handbackGateResult{}, false
	}
	if handbackNow().Sub(st.LastProgress) >= handbackStallTimeout {
		ctx := handbackStallContext(st.Missing, ares)
		if len(st.Dead) > 0 {
			ctx += " " + handbackDeadContext(st.Dead, ares)
		}
		return handbackGateResult{AdditionalContext: ctx}, true
	}
	return handbackGateResult{Decision: "deny", Reason: handbackDenyReason(st.Missing)}, true
}

// handbackContentGateDecision applies the same capped block-count guard
// evaluateGateBlock uses at SubagentStop, but shaped for the PreToolUse
// hand-back gate's result type: deny while failures remain, up to
// gateMaxBlocks attempts, then let the call through with a debug log instead
// of denying forever. A hand-back that passes clears the counter, so a later,
// unrelated failure in the same spawn starts counting from 0 rather than
// picking up an already-resolved count.
func handbackContentGateDecision(gateName, statePath, agentID string, failures []string) handbackGateResult {
	if len(failures) == 0 {
		clearGateBlock(statePath)
		return handbackGateResult{}
	}

	state := readGateBlockState(statePath)
	if agentID != "" && state.AgentID != "" && state.AgentID != agentID {
		// A different spawn than the one that left this count — never carry it over.
		state = gateBlockState{}
	}
	if state.BlockCount >= gateMaxBlocks {
		debugLog("%s-handback: max block attempts reached (%d), allowing hand-back despite missing: %s", gateName, state.BlockCount, strings.Join(failures, "; "))
		return handbackGateResult{}
	}
	state.AgentID = agentID
	state.BlockCount++
	writeGateBlockState(statePath, state)
	return handbackGateResult{Decision: "deny", Reason: fmt.Sprintf(
		"Hand-back missing: %s. Fix the report and call SubagentHandback again. (attempt %d/%d)",
		strings.Join(failures, "; "), state.BlockCount, gateMaxBlocks,
	)}
}

// handbackTranscriptPath resolves Hermes's own subagent transcript. The
// payload's transcript_path names the calling session's transcript file;
// Claude Code writes every spawned subagent's own transcript as a sibling
// directory next to it: <dir>/<session_id>/subagents/agent-<agent_id>.jsonl.
// Any missing field fails open — this gate must never guess a path.
func handbackTranscriptPath(input preToolUseInput) string {
	if input.TranscriptPath == "" || input.SessionID == "" || input.AgentID == "" {
		return ""
	}
	return subagentTranscriptPath(input.TranscriptPath, input.SessionID, input.AgentID)
}

// subagentTranscriptPath is the sibling-directory path of a spawned subagent's
// transcript: <dir(transcriptPath)>/<sessionID>/subagents/agent-<agentID>.jsonl.
// Backslashes in transcriptPath count as separators on every platform. Any
// empty argument yields "".
func subagentTranscriptPath(transcriptPath, sessionID, agentID string) string {
	if transcriptPath == "" || sessionID == "" || agentID == "" {
		return ""
	}
	dir := filepath.Dir(strings.ReplaceAll(transcriptPath, `\`, "/"))
	return filepath.Join(dir, sessionID, "subagents", "agent-"+agentID+".jsonl")
}

// handbackBlock is one content block inside a transcript entry's
// message.content array — an assistant's tool_use, a user's tool_result, or
// a plain text block. All three shapes share this one loose struct; a field
// a given block type does not carry is simply left at its zero value.
type handbackBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`          // tool_use
	Name      string          `json:"name"`        // tool_use
	Input     json.RawMessage `json:"input"`       // tool_use's own call arguments
	ToolUseID string          `json:"tool_use_id"` // tool_result
	Text      string          `json:"text"`        // text
	Content   json.RawMessage `json:"content"`     // tool_result's own nested content
}

// handbackLine is the subset of one transcript JSONL entry this gate reads.
//
// Origin is Claude Code's own structured peer hand-back marker. Ground truth
// from a real Hermes transcript (09-17, agent-ae8cddbbbfd689d03.jsonl
// — shape only, never its text): it sits at the TOP LEVEL of a "user" entry
// whose message content is a plain string in 2 of 3 real reports, and nested
// under attachment.origin on a "queued_command" attachment in the third.
// Reading only the attachment shape missed the first two entirely.
type handbackLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	// IsAPIError marks the synthetic assistant entry Claude Code writes when
	// the API call itself failed (its text starts with "API Error").
	IsAPIError bool `json:"isApiErrorMessage"`
	Origin     *struct {
		Kind     string `json:"kind"`
		From     string `json:"from"`
		Handback bool   `json:"handback"`
	} `json:"origin"`
	Message *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment *struct {
		Type string `json:"type"`
		// Prompt is json.RawMessage, not string: a real queued_command
		// attachment can carry it as a content-block array rather than a
		// plain string. A typed string field made json.Unmarshal fail on
		// that shape, and this gate skips a line it cannot parse — silently
		// dropping this attachment's own origin.handback along with it.
		Prompt json.RawMessage `json:"prompt"`
		Origin *struct {
			Kind     string `json:"kind"`
			From     string `json:"from"`
			Handback bool   `json:"handback"`
		} `json:"origin"`
	} `json:"attachment"`
	// ToolUseResult carries the harness's own structured record of an async
	// spawn on the same line as its tool_result — a more reliable source for
	// the child's id than parsing prose, when present.
	ToolUseResult *struct {
		AgentID string `json:"agentId"`
	} `json:"toolUseResult"`
}

// parseHandbackTimestamp parses a transcript entry's own timestamp field
// (RFC 3339, e.g. "2026-09-17T02:51:32.741Z" — the shape every real Claude
// Code transcript line carries). ok is false for an empty or unparseable
// value, which scanHandbackTranscript treats as "no progress signal here",
// not as a parse failure worth logging.
func parseHandbackTimestamp(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// scanHandbackTranscript walks Hermes's own subagent transcript once and
// returns which children it launched, which of those have finished — either
// by reporting (<agent-message from="…"> or the structured Origin marker) or
// by a terminal <task-notification> naming their id, whatever that
// notification's status — and the newest timestamp among the launch and
// finish events themselves (hasProgress is false when none carried a
// parseable one). A finish is only counted for an id this same transcript
// actually launched; an unrelated id appearing in some other message never
// counts.
func scanHandbackTranscript(path string) (launchedIDs, finishedIDs map[string]bool, launchedAt map[string]time.Time, lastProgress time.Time, hasProgress bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, nil, time.Time{}, false, err
	}
	defer f.Close()

	launchedIDs = map[string]bool{}
	finishedIDs = map[string]bool{}
	launchedAt = map[string]time.Time{}
	// pendingLaunchToolUseIDs holds the tool_use id of every Agent/Task call
	// Hermes has made so far, so a later tool_result can be recognized as
	// answering one of THOSE calls specifically — never a Read, Grep, or Bash
	// result that merely happens to quote the marker text.
	pendingLaunchToolUseIDs := map[string]bool{}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var entry handbackLine
		if json.Unmarshal(line, &entry) != nil {
			// One malformed line must not sink the whole scan — skip it.
			continue
		}

		beforeLaunched, beforeFinished := len(launchedIDs), len(finishedIDs)

		// The structured peer hand-back marker, read before the type switch
		// so it applies whichever entry type carries it (see the struct
		// comment above for the two real shapes).
		if entry.Origin != nil && entry.Origin.Kind == "peer" && entry.Origin.Handback && entry.Origin.From != "" && launchedIDs[entry.Origin.From] {
			finishedIDs[entry.Origin.From] = true
		}

		switch entry.Type {
		case "assistant":
			if entry.Message == nil {
				continue
			}
			for _, b := range handbackParseBlocks(entry.Message.Content) {
				if b.Type == "tool_use" && (b.Name == "Agent" || b.Name == "Task") {
					pendingLaunchToolUseIDs[b.ID] = true
				}
			}
		case "user":
			if entry.Message == nil {
				continue
			}
			if s, ok := handbackRawString(entry.Message.Content); ok {
				handbackScanText(s, launchedIDs, finishedIDs)
				continue
			}
			for _, b := range handbackParseBlocks(entry.Message.Content) {
				switch b.Type {
				case "tool_result":
					if !pendingLaunchToolUseIDs[b.ToolUseID] {
						continue
					}
					text := handbackBlockText(b.Content)
					if !strings.Contains(text, handbackAsyncLaunchMarker) {
						continue
					}
					id := ""
					if entry.ToolUseResult != nil && entry.ToolUseResult.AgentID != "" {
						id = entry.ToolUseResult.AgentID
					} else if m := handbackLaunchIDRE.FindStringSubmatch(text); m != nil {
						id = m[1]
					}
					if id != "" {
						launchedIDs[id] = true
						if ts, ok := parseHandbackTimestamp(entry.Timestamp); ok {
							launchedAt[id] = ts
						}
					}
				case "text":
					handbackScanText(b.Text, launchedIDs, finishedIDs)
				}
			}
		case "attachment":
			if entry.Attachment == nil {
				continue
			}
			if entry.Attachment.Origin != nil && entry.Attachment.Origin.Handback && entry.Attachment.Origin.From != "" {
				if launchedIDs[entry.Attachment.Origin.From] {
					finishedIDs[entry.Attachment.Origin.From] = true
				}
			}
			handbackScanText(handbackBlockText(entry.Attachment.Prompt), launchedIDs, finishedIDs)
		}

		if len(launchedIDs) != beforeLaunched || len(finishedIDs) != beforeFinished {
			if ts, ok := parseHandbackTimestamp(entry.Timestamp); ok && (!hasProgress || ts.After(lastProgress)) {
				lastProgress = ts
				hasProgress = true
			}
		}
	}
	if scanErr := sc.Err(); scanErr != nil {
		return nil, nil, nil, time.Time{}, false, scanErr
	}
	return launchedIDs, finishedIDs, launchedAt, lastProgress, hasProgress, nil
}

// handbackScanText marks a launched id finished when text carries either
// terminal marker for it: a hand-back or a task-notification. An id not in
// launchedIDs is never added — the text a report or notification sits inside
// is never itself proof that this transcript actually launched that id.
func handbackScanText(text string, launchedIDs, finishedIDs map[string]bool) {
	for _, m := range handbackReportRE.FindAllStringSubmatch(text, -1) {
		if launchedIDs[m[1]] {
			finishedIDs[m[1]] = true
		}
	}
	for _, m := range handbackTaskNotificationRE.FindAllStringSubmatch(text, -1) {
		if launchedIDs[m[1]] {
			finishedIDs[m[1]] = true
		}
	}
}

// handbackParseBlocks decodes a message.content value as a content-block
// array. A value that is not an array (e.g. a plain string) returns nil —
// callers try handbackRawString first for that shape.
func handbackParseBlocks(raw json.RawMessage) []handbackBlock {
	if len(raw) == 0 {
		return nil
	}
	var blocks []handbackBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

// handbackRawString decodes a JSON value as a plain string, reporting
// whether it was one. message.content and a tool_result's own content can
// each be either a bare string or an array of blocks.
func handbackRawString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// handbackBlockText extracts the text of a tool_result's own content value,
// whichever of the two shapes it takes.
func handbackBlockText(raw json.RawMessage) string {
	if s, ok := handbackRawString(raw); ok {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var sb strings.Builder
	for _, b := range blocks {
		sb.WriteString(b.Text)
	}
	return sb.String()
}

// handbackDenyReason tells Hermes exactly what to do next, one instruction
// per sentence, then lists who it is still waiting on.
func handbackDenyReason(missing []string) string {
	base := "End your turn now. The harness wakes you when a child reports. Call SubagentHandback once, after the last child."
	if len(missing) == 0 {
		return base
	}
	return base + " Still missing: " + strings.Join(missing, ", ") + "."
}

// handbackStallContext is the visible trace the 30-minute stall release
// leaves behind. The hand-back proceeds (handbackGateDecision sets no
// Decision alongside it), but the missing children must be named in the
// report, not silently dropped.
func handbackStallContext(missing []string, ares bool) string {
	base := "Stall timeout reached: no launch or finish for " + handbackStallTimeout.String() +
		". Still missing: " + strings.Join(missing, ", ") + ". You may hand back now. "
	if ares {
		return base + "Write `Reach: child failed (stall timeout, no report from " + strings.Join(missing, ", ") +
			")` and answer the four Reach questions yourself on the diff."
	}
	return base + "State in your report that these children's tiers are parent-only, not child-verified."
}

// handbackDeadContext is the trace a dead-child release leaves behind: which
// child died, with its own error line, and what the report must say about it.
func handbackDeadContext(dead map[string]string, ares bool) string {
	ids := make([]string, 0, len(dead))
	for id := range dead {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "child "+id+" failed: "+dead[id])
	}
	base := strings.Join(parts, "; ") + ". It will never report. You may hand back now. "
	if ares {
		return base + "Write `Reach: child failed (" + dead[ids[0]] + ")` and answer the four Reach questions yourself on the diff."
	}
	return base + "State in your report that its tier is parent-only, not child-verified."
}
