package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Scratch copies. The git rules of spawned agents protect the user's checkout.
// Those rules do not apply to a tree under the OS temp directory (the session
// scratchpad is one). A temporary worktree there still shares the refs and the
// stash list of the user's repository: a reset moves the branch checked out in
// it, and stash stays under the rules.

// gateScratchRoots lists the directories that hold throwaway copies. It is a
// variable so a test that builds its fake user checkout under t.TempDir can
// empty it.
var gateScratchRoots = func() []string {
	roots := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		roots = append(roots, "/tmp")
	}
	return roots
}

// gatePlainDashCRE matches `git -C <path> <subcommand> …` with <path> one plain
// word.
var gatePlainDashCRE = regexp.MustCompile("^\\s*git[ \t]+-C[ \t]+([^ \t~*?\\[]+)[ \t]+[a-z]")

// gateUnreadableChars quote, escape or expand a word. The operand scan splits on
// spaces, so with one of them it can miss a `-C` or a `cd`.
const gateUnreadableChars = "'\"\\$`"

// gateShellJoinChars are the characters that can add a second command to a line.
const gateShellJoinChars = ";&|<>()$`{}\r\n"

// gateScratchDir resolves the links of an existing absolute directory and
// returns it with the scratch root that holds it.
func gateScratchDir(dir string) (resolved, root string, ok bool) {
	if !gateAbsPathRE.MatchString(gateSlashPath(dir)) {
		return "", "", false
	}
	real, err := filepath.EvalSymlinks(filepath.FromSlash(dir))
	if err != nil {
		return "", "", false
	}
	resolved = gateSlashPath(real)
	for _, r := range gateScratchRoots() {
		realRoot, err := filepath.EvalSymlinks(r)
		if err != nil {
			continue
		}
		root = aresNormPath(realRoot)
		if aresInside(aresNormPath(resolved), root) {
			return resolved, root, true
		}
	}
	return "", "", false
}

// gateScratchCopy reports that a command qualifies for the scratch exemption.
// A command with a character from gateUnreadableChars, the word `stash` or
// `core.worktree` never qualifies. Two forms do: the whole command is one plain
// `git -C <scratch path> …`, or the payload cwd is inside a scratch root and
// every `cd` and `git -C` operand, judged on its text, stays inside it.
func gateScratchCopy(command, cwd string) bool {
	lower := strings.ToLower(command)
	if strings.ContainsAny(command, gateUnreadableChars) || gateGitRedirectsTreeRE.MatchString(command) ||
		strings.Contains(lower, "stash") || strings.Contains(lower, "core.worktree") {
		return false
	}
	trimmed := strings.TrimSpace(command)
	if m := gatePlainDashCRE.FindStringSubmatch(trimmed); m != nil && !strings.ContainsAny(trimmed, gateShellJoinChars) {
		if !strings.Contains("/"+m[1]+"/", "/../") {
			if _, _, ok := gateScratchDir(m[1]); ok {
				return true
			}
		}
	}
	dir, root, ok := gateScratchDir(cwd)
	return ok && aresStaysInOwnWorktree(command, dir, "", root)
}
