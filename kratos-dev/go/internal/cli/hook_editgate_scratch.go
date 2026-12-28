package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Scratch copies. The git rules of spawned agents protect the user's checkout.
// A repository under the OS temp directory (the session scratchpad is one) is a
// throwaway copy, so those rules do not apply to it. Stash is the exception:
// a temporary worktree shares the stash list of the user's repository.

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

// gateScratchCopy reports that the git commands of a command act on a throwaway
// copy. A command with a character from gateUnreadableChars never qualifies.
// Two forms qualify: the whole command is one plain `git -C <scratch path> …`,
// or the payload cwd is inside a scratch root and every `cd` and `git -C`
// operand stays inside it.
func gateScratchCopy(command, cwd string) bool {
	if strings.ContainsAny(command, gateUnreadableChars) || gateGitRedirectsTreeRE.MatchString(command) {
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

// gateRunsGitStash reports whether any segment of the command is a git stash.
func gateRunsGitStash(command string) bool {
	for _, seg := range splitShellSegments(command) {
		eff := strings.TrimLeft(strings.TrimSpace(gateEffectiveSegmentText(seg.raw)), "({ ")
		if m := gateAresGitHeadRE.FindStringSubmatch(eff); m != nil && strings.EqualFold(m[1], "stash") {
			return true
		}
	}
	return false
}
