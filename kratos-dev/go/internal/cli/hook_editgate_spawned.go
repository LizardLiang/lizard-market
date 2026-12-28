package cli

import (
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Rules for spawned agents, added after the 2026-10-20 → 10-31 transcript
// review. Until then a spawned non-Odysseus agent passed the edit gate
// untouched (editGateDecisionRest step 1). Three incidents that week were
// shell commands a prompt rule already forbade:
//
//   - 2026-10-23 14:47: an Ares `git stash push -q -m … -- <path>` created no
//     stash (flags misordered), and the following `git stash pop` applied the
//     user's own stash@{0} into the feature worktree — worktrees share one
//     stash list.
//   - 2026-10-24 09:11: Ares committed with `SKIP_LOCAL_CI=1`, bypassing the
//     pre-commit hook it was told to respect.
//   - 2026-10-21 07:00: a Hermes review child ran `git checkout -q --detach`
//     and left the user's worktree off its branch, although its prompt
//     carried the WORKING TREE IS READ-ONLY block word for word.
//
// Prose rules teach the model what to avoid; the gate makes the avoidance
// mechanical. Everything here is fail-closed only for the listed heads and
// fail-open for anything it cannot classify.

// aresGitDenyReason is the deny text for a forbidden git form in an Ares
// subagent.
const aresGitDenyReason = "Ares never runs git stash/checkout/switch/restore/clean or a hard reset outside its own .claude/worktrees/agent-<id>/ checkout, which it reaches with one cd \"<absolute own worktree>\" && ... chain or git -C <absolute own worktree> ..., except git restore --staged with explicit file paths: worktrees share one stash list and the user's dirty files are off-limits. Baseline = copy the files to the scratchpad or use a temporary worktree (git worktree add). Creating a branch (checkout -b / switch -c) is allowed. In a throwaway copy under the OS temp directory or the session scratchpad, run it as one whole command: git -C <absolute plain path> ... (no quote, backslash, $ or backtick anywhere in the command; stash stays denied)."

// aresHookBypassDenyReason is the deny text for a commit that skips the
// project's own hooks.
const aresHookBypassDenyReason = "Ares never bypasses the project's hooks (SKIP_LOCAL_CI, HUSKY=0, --no-verify). A slow or failing hook goes into the report as `Not run:` with the reason; the user decides."

// gateAresGitRE matches the git forms Ares may not run, on the effective text
// of one shell segment (wrappers and leading assignments stripped). Creating a
// branch is excluded by the negative lookahead-free form below: the branch
// creation flags are matched first and the segment is then left alone.
var (
	gateAresGitHeadRE   = regexp.MustCompile(`(?i)^git\s+(?:(?:-[Cc]|--git-dir|--work-tree|--namespace)\s+(?:"[^"]*"|'[^']*'|\S+)\s+|--?[A-Za-z][^\s]*\s+)*(checkout|switch|stash|clean|restore|reset)\b(.*)$`)
	gateAresBranchNewRE = regexp.MustCompile(`(?i)^\s*(?:-b|-B|-c|-C)\b`)
	gateAresResetHardRE = regexp.MustCompile(`(?i)--(?:hard|merge|keep)\b`)
	gateAresStashReadRE = regexp.MustCompile(`(?i)^\s*(?:list|show)\b`)
	// Hook bypass tokens are checked on the masked segment text so a commit
	// message that merely mentions them does not trip the rule.
	gateHookBypassRE = regexp.MustCompile(`(?i)(?:^|[\s;&|])(?:SKIP_LOCAL_CI=|HUSKY=0\b|--no-verify\b)`)
)

var (
	// gateAgentWorktreeRootRE reads the root of a harness agent worktree,
	// `<root>/.claude/worktrees/agent-<id>`, from a normalized path. The
	// harness creates it for an `isolation: worktree` Ares at an old commit,
	// so the agent has to move it to the feature commit with a hard reset; the
	// user's dirty files are not in it.
	gateAgentWorktreeRootRE = regexp.MustCompile(`^(.*?/\.claude/worktrees/agent-[^/]+)(?:/|$)`)
	// gateGitRedirectsTreeRE spots options and variables that point git at
	// another tree than the directory the command runs in, in any spelling
	// (`--git-dir=`, `export GIT_DIR=`, `$env:GIT_DIR =`).
	gateGitRedirectsTreeRE = regexp.MustCompile(`(?i)--git-dir|--work-tree|GIT_DIR|GIT_WORK_TREE|GIT_COMMON_DIR`)
	// gateCheckoutPathRE is `git checkout [<rev>] -- <file>`: a restore of files.
	gateCheckoutPathRE = regexp.MustCompile(`(?:^|\s)--(?:\s|$)`)
	// gateDirVerbs change the directory the following commands run in.
	gateDirVerbs = map[string]bool{
		"cd": true, "chdir": true, "pushd": true, "popd": true,
		"set-location": true, "sl": true, "push-location": true, "pop-location": true,
	}
	// gateDynamicCodeHeads run text the gate cannot read.
	gateDynamicCodeHeads = map[string]bool{
		"eval": true, "source": true, ".": true, "iex": true, "invoke-expression": true,
		"invoke-command": true, "icm": true, "&": true,
	}
)

// aresNormPath lower-cases, slashes and cleans a path, and writes a Git Bash
// `/c/…` drive path as `c:/…`, so two spellings of one directory compare equal.
func aresNormPath(p string) string {
	p = strings.ToLower(path.Clean(gateSlashPath(strings.TrimSpace(p))))
	if len(p) >= 3 && p[0] == '/' && p[1] >= 'a' && p[1] <= 'z' && p[2] == '/' {
		p = p[1:2] + ":" + p[2:]
	}
	return p
}

// aresWorktreeRoot returns the agent worktree root a directory sits in, or "".
func aresWorktreeRoot(dir string) string {
	if m := gateAgentWorktreeRootRE.FindStringSubmatch(aresNormPath(dir)); m != nil {
		return m[1]
	}
	return ""
}

func aresInside(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

// aresResolveInside resolves a `cd` or `git -C` operand against dir. It
// returns false for anything that is not a literal path inside root: a
// variable, `~`, `-`, a glob, a drive-relative path, or a relative path with a
// `..` component (what `..` reaches depends on where an earlier, conditional
// `cd` left the shell).
func aresResolveInside(dir, target, root string) (string, bool) {
	target = strings.TrimSpace(target)
	if len(target) >= 2 && (target[0] == '"' || target[0] == '\'') && target[len(target)-1] == target[0] {
		target = target[1 : len(target)-1]
	}
	target = gateSlashPath(target)
	if target == "" || strings.HasPrefix(target, "-") || strings.ContainsAny(target, "$~%`(){}*?<>|;&!\"' \t\r\n") {
		return "", false
	}
	var p string
	switch {
	case gateAbsPathRE.MatchString(target):
		p = aresNormPath(target)
	case strings.Contains(target, ":"):
		return "", false
	default:
		for _, part := range strings.Split(target, "/") {
			if part == ".." {
				return "", false
			}
		}
		p = aresNormPath(dir + "/" + target)
	}
	return p, aresInside(p, root)
}

// aresDirExists reports whether a `cd` operand, already resolved inside the
// worktree, names a directory on disk. A cd to such a directory cannot fail,
// so a command chained after it with `&&`, `;`, `||` or a newline in the same
// shell runs in that directory. A subshell, a group, a substitution or a
// background `&` runs elsewhere. A relative operand is read against the payload
// cwd.
func aresDirExists(cwd, operand string) bool {
	t := strings.TrimSpace(operand)
	if len(t) >= 2 && (t[0] == '"' || t[0] == '\'') && t[len(t)-1] == t[0] {
		t = t[1 : len(t)-1]
	}
	t = gateSlashPath(t)
	if !gateAbsPathRE.MatchString(t) {
		t = gateSlashPath(cwd) + "/" + t
	}
	st, err := os.Stat(filepath.FromSlash(t))
	return err == nil && st.IsDir()
}

// aresDirOperand returns the one operand of a `cd`-like command, or false when
// there is a redirect, a second argument or a flag.
func aresDirOperand(rest string) (string, bool) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", false
	}
	if q := rest[0]; q == '"' || q == '\'' {
		end := strings.IndexByte(rest[1:], q)
		if end < 0 || strings.TrimSpace(rest[end+2:]) != "" {
			return "", false
		}
		return rest[:end+2], true
	}
	if strings.ContainsAny(rest, " \t") {
		return "", false
	}
	return rest, true
}

// gateChainBreakRE spots, on a quote-masked command, every construct after
// which a failed `cd` leaves the next command in the old directory: `;`, `||`,
// a background `&`, a newline, a subshell, a group or a backtick substitution.
var gateChainBreakRE = regexp.MustCompile(`;|\|\||(?:^|[^&>])&(?:[^&]|$)|[\r\n(){}` + "`" + `]`)

// gateCdScopeBreakRE spots, on a quote-masked command, every construct that
// runs a later command in a shell other than the one the `cd` moved: a subshell,
// a group, a substitution or a background `&`. It does not match `;`, `||` or a
// newline, which keep the later command in the moved shell.
var gateCdScopeBreakRE = regexp.MustCompile(`(?:^|[^&>])&(?:[^&]|$)|[(){}` + "`" + `]`)

// gateCdThenAndRE matches a command that opens with `cd <operand> &&`.
var gateCdThenAndRE = regexp.MustCompile(`^\s*\S+\s+(?:"[^"]*"|'[^']*'|[^\s|&;]+)\s*&&`)

// aresOwnWorktreeRoot returns the root of the agent worktree an absolute,
// literal path names when that worktree belongs to agentID, or the mission
// worktree (a normalized root, "" when none) when the path sits inside it.
// The mission match runs first and also applies when agentID is empty.
// Otherwise "".
func aresOwnWorktreeRoot(target, agentID, mission string) string {
	target = strings.TrimSpace(target)
	if len(target) >= 2 && (target[0] == '"' || target[0] == '\'') && target[len(target)-1] == target[0] {
		target = target[1 : len(target)-1]
	}
	target = gateSlashPath(target)
	if strings.ContainsAny(target, "$~%`(){}*?<>|;&!\"' \t\r\n") || !gateAbsPathRE.MatchString(target) {
		return ""
	}
	if mission != "" && aresInside(aresNormPath(target), mission) {
		return mission
	}
	if agentID == "" {
		return ""
	}
	root := aresWorktreeRoot(target)
	if root == "" || path.Base(root) != "agent-"+strings.ToLower(agentID) {
		return ""
	}
	return root
}

// aresStaysInOwnWorktree is the rule that lets Ares run a hard reset, a path
// checkout or a restore. Both parts must hold:
//
//  1. every git command runs inside `<root>/.claude/worktrees/agent-<id>/`:
//     the payload cwd is inside it; or the first directory the command names
//     is an absolute literal path into the worktree of the payload's own
//     agentID and either a `cd` to it opens the command (no git command runs
//     before it and either the rest is one `&&` chain, so a failed `cd` ends it,
//     or the `cd` target is a directory that exists on disk and cannot fail, and
//     no subshell, group, substitution or background `&` follows) or
//     the git command carries `-C <that path>` itself;
//  2. the command gives git no other place to act: every `cd`-like target and
//     every `git -C` operand is a literal path inside that same worktree, and
//     no `GIT_DIR` / `GIT_WORK_TREE` / `--git-dir` / `--work-tree` appears.
//
// A directory change the rule cannot read (a variable head, `eval`, a flag or
// redirect on the `cd`, `cd` used as a later word) returns false.
//
// mission is the normalized root of the worktree the agent's own prompt names
// on its `WORKTREE:` line (aresMissionWorktree), or "". It counts as the
// agent's own worktree under the same two parts.
func aresStaysInOwnWorktree(command, cwd, agentID, mission string) bool {
	root := aresWorktreeRoot(cwd)
	if root == "" && mission != "" && aresInside(aresNormPath(cwd), mission) {
		root = mission
	}
	inside := root != ""
	if (!inside && agentID == "" && mission == "") || gateGitRedirectsTreeRE.MatchString(command) {
		return false
	}
	dir := aresNormPath(cwd)
	resolve := func(from, operand string) (string, bool) {
		if root == "" {
			if root = aresOwnWorktreeRoot(operand, agentID, mission); root == "" {
				return "", false
			}
		}
		return aresResolveInside(from, operand, root)
	}
	segs, _, _ := flattenShellSegments(command)
	for n, seg := range segs {
		eff := strings.TrimSpace(gateEffectiveSegmentText(seg.raw))
		fields := strings.Fields(eff)
		if len(fields) == 0 {
			continue
		}
		head := strings.ToLower(strings.Trim(fields[0], `"'`))
		if strings.HasPrefix(head, "$") || gateDynamicCodeHeads[head] {
			return false
		}
		if gateDirVerbs[head] {
			operand, ok := aresDirOperand(strings.TrimPrefix(eff, fields[0]))
			if !ok {
				return false
			}
			if !inside && (n != 0 || !gateCdThenAndRE.MatchString(command)) {
				return false
			}
			start := !inside
			if dir, ok = resolve(dir, operand); !ok {
				return false
			}
			if start {
				if aresDirExists(cwd, operand) {
					if gateCdScopeBreakRE.MatchString(maskQuoted(stripHeredocBodies(command))) {
						return false
					}
				} else if gateChainBreakRE.MatchString(maskQuoted(command)) {
					return false
				}
			}
			inside = true
			continue
		}
		for _, f := range fields[1:] {
			if gateDirVerbs[strings.ToLower(strings.Trim(f, `"'`))] {
				return false
			}
		}
		if head != "git" {
			continue
		}
		cur, curInside := dir, inside
		for i := 1; i < len(fields); i++ {
			f := strings.Trim(fields[i], `"'`)
			if !strings.HasPrefix(f, "-") {
				break
			}
			switch {
			case f == "-C" && i+1 < len(fields):
				i++
				var ok bool
				if cur, ok = resolve(cur, fields[i]); !ok {
					return false
				}
				curInside = true
			case f == "-C", strings.HasPrefix(f, "-C"):
				return false
			case f == "-c":
				i++
			case f == "--namespace" || f == "--super-prefix" || f == "--config-env" || f == "--exec-path":
				return false // may take the next word as its value; the next option would go unread
			}
		}
		if !curInside {
			return false
		}
	}
	return true
}

// aresRestoreIndexOnly reports whether the arguments after `git restore` only
// reset the index of named files: `--staged` (or `-S`) with no other option
// than `-q`, so no file on disk changes, and at least one explicit path. A
// `.` or `..` operand (also as a last path component), `:/`, any `:`-prefixed
// pathspec magic, a glob character, a variable, an operand ending in `/`, and no
// operand at all are refused: they could drop the user's whole staged set. A
// bare directory name such as `src` cannot be told from a file without reading
// the disk, so it passes.
// `--worktree`, `-W`, a combined `-SW` and `--source` are not in the option list.
func aresRestoreIndexOnly(rest string) bool {
	staged, operands, afterDashes := false, 0, false
	for _, f := range strings.Fields(rest) {
		if !afterDashes && f == "--" {
			afterDashes = true
			continue
		}
		if !afterDashes && strings.HasPrefix(f, "-") {
			switch f {
			case "--staged", "-S":
				staged = true
			case "-q", "--quiet":
			default:
				return false
			}
			continue
		}
		p := strings.Trim(f, `"'`)
		if p == "" || p == "." || p == ".." || strings.HasSuffix(p, "/.") || strings.HasSuffix(p, "/..") || strings.HasPrefix(p, ":") || strings.HasSuffix(p, "/") || strings.HasSuffix(p, `\`) ||
			strings.ContainsAny(p, "*?[$`") {
			return false
		}
		operands++
	}
	return staged && operands > 0
}

// aresForbiddenGit reports whether one segment is a git form Ares may not run.
// own is the result of aresStaysInOwnWorktree for the whole command. Inside an
// agent worktree a hard reset, `checkout -- <file>` and `restore` are allowed;
// anywhere else only `restore --staged <explicit files>` is. Stash and clean
// never are, because the stash list is shared.
func aresForbiddenGit(seg shellSegment, own bool) bool {
	eff := strings.TrimLeft(strings.TrimSpace(gateEffectiveSegmentText(seg.raw)), "({ ")
	m := gateAresGitHeadRE.FindStringSubmatch(eff)
	if m == nil {
		return false
	}
	sub, rest := strings.ToLower(m[1]), m[2]
	switch sub {
	case "checkout":
		if gateAresBranchNewRE.MatchString(rest) {
			return false
		}
		return !(own && gateCheckoutPathRE.MatchString(rest))
	case "switch":
		return !gateAresBranchNewRE.MatchString(rest)
	case "stash":
		return !gateAresStashReadRE.MatchString(rest)
	case "reset":
		return gateAresResetHardRE.MatchString(rest) && !own
	case "restore":
		return !own && !aresRestoreIndexOnly(rest)
	}
	return true // clean
}

// aresBashGate denies the git forms and hook bypasses listed above. Any other
// command is left to Claude Code's normal permission flow. cwd is the payload's
// working directory; aresStaysInOwnWorktree decides whether a reset, a path
// checkout or a restore may run.
func aresBashGate(command, cwd, agentID string) editGateResult {
	return aresBashGateWith(command, cwd, agentID, nil)
}

// aresBashGateWith is aresBashGate with a lookup for the worktree the agent's
// own prompt names. The lookup reads a transcript, so it runs at most once, and
// only when a git form is denied while no own worktree is known.
func aresBashGateWith(command, cwd, agentID string, missionRoot func() string) (res editGateResult) {
	defer func() {
		if r := recover(); r != nil {
			debugLog("edit-gate: ares shell rule panic: %v", r)
			res = editGateResult{Decision: "deny", Reason: "The Ares shell check failed on this command. Split it into simpler commands."}
		}
	}()
	own := aresStaysInOwnWorktree(command, cwd, agentID, "")
	looked := false
	for _, seg := range splitShellSegments(command) {
		if gateHookBypassRE.MatchString(seg.masked) {
			return editGateResult{Decision: "deny", Reason: aresHookBypassDenyReason}
		}
		if !aresForbiddenGit(seg, own) {
			continue
		}
		if !gateRunsGitStash(seg.raw) && gateScratchCopy(command, cwd) {
			continue
		}
		if !own && !looked && missionRoot != nil {
			looked = true
			if root := missionRoot(); root != "" {
				own = aresStaysInOwnWorktree(command, cwd, agentID, root)
			}
		}
		if aresForbiddenGit(seg, own) {
			return editGateResult{Decision: "deny", Reason: aresGitDenyReason}
		}
	}
	return editGateResult{}
}

// gateWorktreeLineRE reads the `WORKTREE: <abs path> (branch …). Work only
// there.` line an orchestrator puts in a mission that runs in a worktree it
// made itself.
var gateWorktreeLineRE = regexp.MustCompile(`(?mi)^\s*WORKTREE:\s*(\S.*?)\s*$`)

// gateFirstUserText returns the text of the first user entry in a transcript
// head, or "".
func gateFirstUserText(head string) string {
	for _, line := range strings.Split(head, "\n") {
		var entry struct {
			Type    string `json:"type"`
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Type != "user" || entry.Message == nil {
			continue
		}
		if s, ok := handbackRawString(entry.Message.Content); ok {
			return s
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(entry.Message.Content, &blocks) != nil {
			return ""
		}
		var texts []string
		for _, b := range blocks {
			if b.Type == "text" {
				texts = append(texts, b.Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

// aresMissionWorktree returns the normalized root of the worktree the agent's
// own first prompt names on its `WORKTREE:` line, or "". The directory must
// exist, be absolute and literal, hold a `.git` file (not a directory) and have
// a main root elsewhere, so a mission that names the main checkout or one of its
// subdirectories gains nothing. An unreadable transcript, a missing line or any
// failed test returns "": the git forms stay denied.
func aresMissionWorktree(input preToolUseInput) string {
	prompt := gateFirstUserText(gateReadTranscriptHead(spawnedTranscriptPath(input)))
	m := gateWorktreeLineRE.FindStringSubmatch(prompt)
	if m == nil {
		return ""
	}
	value := strings.TrimLeft(m[1], "`\"'")
	if end := strings.IndexAny(value, " \t"); end >= 0 {
		value = value[:end]
	}
	value = strings.Trim(gateSlashPath(strings.TrimRight(strings.TrimSpace(value), "`\"'.,;")), "`\"'")
	if value == "" || !gateAbsPathRE.MatchString(value) || strings.ContainsAny(value, "$~%`(){}*?<>|;&!\"' \t\r\n") {
		return ""
	}
	disk := filepath.FromSlash(value)
	if st, err := os.Stat(disk); err != nil || !st.IsDir() {
		return ""
	}
	if st, err := os.Stat(filepath.Join(disk, ".git")); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	main := gateMainRootLookup(value)
	if main == "" || aresNormPath(main) == aresNormPath(value) {
		return ""
	}
	return aresNormPath(value)
}

// readOnlyChildMarker is the first line of the block hermes.md puts in every
// review child and validator prompt. A spawned agent whose transcript opens
// with it has promised not to touch the working tree.
const readOnlyChildMarker = "WORKING TREE IS READ-ONLY"

// readOnlyChildDenyReason is the deny text for a mutating git form in a
// read-only review child.
const readOnlyChildDenyReason = "This agent's prompt declares the working tree read-only (Hermes review child or validator). git checkout/switch/reset/stash/clean/restore are not available here; inspect with git show <rev>:<path>, git diff and git log instead. In a throwaway copy under the OS temp directory or the session scratchpad, run it as one whole command: git -C <absolute plain path> ... (no quote, backslash, $ or backtick anywhere in the command; stash stays denied)."

// gateMutatingGitRE matches the git forms a read-only child may not run, on
// the effective text of one segment. Unlike the Ares rule, branch creation is
// denied too: a reviewer has no business creating branches.
var gateMutatingGitRE = regexp.MustCompile(`(?i)^git\s+(?:-C\s+(?:"[^"]*"|'[^']*'|\S+)\s+)?(?:checkout|switch|stash|clean|restore|reset)\b`)

// readOnlyChildTranscriptBytes bounds how much of a child's transcript is read
// to find the marker: the prompt is the first user entry, so the marker sits
// in the first few kilobytes when it is there at all.
const readOnlyChildTranscriptBytes = 256 * 1024

// gateReadTranscriptHead returns up to readOnlyChildTranscriptBytes of the
// file, or "" when it cannot be read.
func gateReadTranscriptHead(p string) string {
	if p == "" {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, readOnlyChildTranscriptBytes))
	if err != nil {
		return ""
	}
	return string(data)
}

// spawnedTranscriptPath resolves the spawned agent's own transcript. Claude
// Code hands a subagent's hook the parent's transcript_path; its own file is
// the sibling <dir>/<session_id>/subagents/agent-<agent_id>.jsonl
// (subagentTranscriptPath). A payload that already names a subagent file is
// used as is.
func spawnedTranscriptPath(input preToolUseInput) string {
	tp := strings.ReplaceAll(input.TranscriptPath, `\`, "/")
	if strings.Contains(tp, "/subagents/agent-") {
		return input.TranscriptPath
	}
	return subagentTranscriptPath(input.TranscriptPath, input.SessionID, input.AgentID)
}

// mutatingGitSegment reports whether any segment of the command is a mutating
// git form.
func mutatingGitSegment(command string) bool {
	for _, seg := range splitShellSegments(command) {
		if gateMutatingGitRE.MatchString(strings.TrimSpace(gateEffectiveSegmentText(seg.raw))) {
			return true
		}
	}
	return false
}

// readOnlyChildGitGate denies a mutating git form in a spawned agent whose
// transcript head carries the read-only marker. The transcript is read only
// once a mutating form is seen — a rare event — so the hot path of every
// other spawned agent's Bash call stays a pure string check. An unreadable
// or marker-less transcript fails open.
func readOnlyChildGitGate(input preToolUseInput) editGateResult {
	command := input.ToolInput.Command
	if !mutatingGitSegment(command) {
		return editGateResult{}
	}
	if !gateRunsGitStash(command) && gateScratchCopy(command, input.Cwd) {
		return editGateResult{}
	}
	head := gateReadTranscriptHead(spawnedTranscriptPath(input))
	if head == "" || !strings.Contains(head, readOnlyChildMarker) {
		return editGateResult{}
	}
	return editGateResult{Decision: "deny", Reason: readOnlyChildDenyReason}
}

// spawnedAgentGate is step 1 of editGateDecisionRest for every spawned agent
// that is not Odysseus: an Ares payload gets the Ares shell rules; any other
// spawned agent gets the read-only-child git guard. Only Bash and PowerShell
// are examined; edits by spawned agents are never gated here.
func spawnedAgentGate(input preToolUseInput) editGateResult {
	switch input.ToolName {
	case "Bash", "PowerShell":
	default:
		return editGateResult{}
	}
	if strings.Contains(strings.ToLower(input.AgentType), "ares") {
		return aresBashGateWith(input.ToolInput.Command, input.Cwd, input.AgentID, func() string { return aresMissionWorktree(input) })
	}
	return readOnlyChildGitGate(input)
}

// gateSpawnScopeRE reads the scope line an orchestrator puts in a review or
// fix prompt when several worktrees are in play at once. The per-turn review
// cap (irisSpawnCapScoped) counts per scope when the line is present, so two
// Hermes reviews of two worktrees in one turn both pass while a second review
// of the same worktree still trips. 2026-10-25 16:28: the second Hermes (button
// branch, its own worktree) was denied and waited ten hours for the next turn.
// A `SCOPE:` line splits one worktree by module: 2026-10-30, four of five
// parallel module reviews in one worktree were denied.
var gateSpawnScopeRE = regexp.MustCompile(`(?mi)^\s*(?:WORKTREE|WORKDIR|BRANCH|SCOPE):\s*(\S.*?)\s*$`)

// gateSpawnScope returns the normalized scope named in a spawn prompt, or "".
// The first worktree/branch line and, for a Hermes spawn only, the first SCOPE
// line key together, so two modules of one worktree get two scopes and an extra
// worktree line cannot split one. Iris writes a free-text SCOPE label in Ares
// fix missions, so an Ares spawn keys on the worktree lines alone.
func gateSpawnScope(prompt, target string) string {
	hermes := strings.Contains(strings.ToLower(target), "hermes")
	var base, module string
	for _, m := range gateSpawnScopeRE.FindAllStringSubmatch(prompt, -1) {
		v := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.Trim(m[1], "`\"'"), `\`, "/"), "/"))
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(m[0])), "SCOPE") {
			if hermes && module == "" {
				module = v
			}
		} else if base == "" {
			base = v
		}
	}
	if base != "" && module != "" {
		return base + "|" + module
	}
	return base + module
}

// gateControlMessageRE recognizes a SendMessage body that steers a running
// agent rather than adding work: stop, hand back, status. Such a message is
// allowed at any context size (gateMaxResumeTurns otherwise denies it), so a
// long-running Ares can be told to wrap up without TaskStop killing the run
// mid-suite — 2026-10-28 15:02 and 16:11, the only remaining option was
// TaskStop and the finished code was lost once.
var gateControlMessageRE = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:stop|halt|pause|wrap(?:\s+it)?\s+up|hand\s*back|finish\s+up|status\??|progress\??|how\s+long|eta\??)\b`)

// gateControlMessageMaxLen bounds a control message: anything longer carries
// new scope and pays for the agent's context like any other resume.
const gateControlMessageMaxLen = 300

func isGateControlMessage(message string) bool {
	m := strings.TrimSpace(message)
	return m != "" && len(m) <= gateControlMessageMaxLen && gateControlMessageRE.MatchString(m)
}
