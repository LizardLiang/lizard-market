package cli

import (
	"bytes"
	"path"
	"regexp"
	"strings"
)

// Odysseus shell gate: deny only known writes.
//
// The gate used to allow only commands it could prove read-only. That list was
// patched in seven releases (v2.118 to v2.127) and the weekly denial count did
// not fall (27 to 28), because every new read idiom — a `for` loop, a `$(…)`
// capture, `head -c $((o+700))` — was a new false deny. The rule now runs the
// other way: a command runs unless one of its segments is a known write. The
// segment walk looks inside `for … do … done`, `$(…)`, backticks, braces and
// `&&`/`;` chains, so a write in a loop body or a substitution still denies.

const odysseusDocRedirectDenyReason = "A shell redirect or heredoc into a plan, flow or spec-delta file is denied. Use the Write or Edit tool for this file."

type shellWriteKind int

const (
	shellNoWrite shellWriteKind = iota
	shellWriteFound
	shellDocRedirect
)

var (
	// gateHeredocRE matches the `<<DELIM` opener of a here-document.
	gateHeredocRE = regexp.MustCompile(`<<-?[ \t]*(?:'([A-Za-z_][A-Za-z0-9_]*)'|"([A-Za-z_][A-Za-z0-9_]*)"|\\?([A-Za-z_][A-Za-z0-9_]*))`)
	// gateRedirectTargetRE finds a `>` redirect on a quote-masked segment and
	// captures its target. `->` and `=>` are not redirects.
	gateRedirectTargetRE = regexp.MustCompile(`(?:^|[^-=<>])(?:\d|&)?>>?\|?\s*([^\s;&|<>()]*)`)
	// gateDocTargetRE names the files Odysseus writes with the Write or Edit tool.
	gateDocTargetRE = regexp.MustCompile(`(?i)(?:tactical-plans/|\.Arena/flows/|/spec-delta/|^spec-delta/)`)
	// gateLeadingKeywordRE strips shell and PowerShell syntax that sits in front
	// of the command a segment runs.
	gateLeadingKeywordRE = regexp.MustCompile(`^(?:\(|!|(?:do|then|else|elif|if|while|until|time)\b|\$[A-Za-z_]\w*\s*[+-]?=\s*)\s*`)
)

var (
	// gateControlHeadRE spots a segment that opens a control construct, so the
	// bare variable in the next segment is its condition or loop variable.
	gateControlHeadRE = regexp.MustCompile(`(?i)^\s*(?:if|elseif|while|until|foreach|for|switch|return)\b`)
	// gateVarHeadRE is a bare variable in command position.
	gateVarHeadRE = regexp.MustCompile(`^\$(?:[A-Za-z]\w*|_\w+|\{[^}]*\})$`)
	// gatePSOperatorRE is the token after a PowerShell variable in a condition
	// or loop header, `$x -eq 1` or `$f in $list`.
	gatePSOperatorRE = regexp.MustCompile(`(?i)^(?:-(?:eq|ne|gt|ge|lt|le|like|notlike|match|notmatch|contains|notcontains|in|notin|and|or|is|isnot|as|replace|split|join|f|not)|in|[=+-]?=)$`)
	// gatePSMethodWriteRE spots a .NET call that deletes, moves or writes.
	gatePSMethodWriteRE = regexp.MustCompile(`(?i)\.(?:Delete|Kill|MoveTo|CopyTo|Remove|Save)\(|::(?:Open\w*)\(|::(?:Write\w*|Delete|Move|Copy|Create\w*|Append\w*|Set\w*)\(`)
	// gateFakeNullRE spots `> nul.txt` or `> /dev/null.bak`: a file whose name
	// only begins like the null device, which gateInertRedirectRE strips.
	gateFakeNullRE = regexp.MustCompile(`(?i)>\s*(?:/dev/null|nul)[A-Za-z0-9_./-]`)
	// gateVarRefRE spots a variable reference left in a segment's arguments.
	gateVarRefRE = regexp.MustCompile(`\$[A-Za-z_{]`)
	// gateFileCompileRE spots `file -C`, which writes a compiled magic file.
	gateFileCompileRE = regexp.MustCompile(`(?:^|\s)(?:-[A-Za-z]*C[A-Za-z]*|--compile)(?:\s|$)`)
	// gateHijackVars are variables whose assignment changes which program or
	// script later commands run.
	gateHijackVars = map[string]bool{
		"PATH": true, "PATHEXT": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "IFS": true, "BASH_ENV": true,
		"ENV": true, "NODE_OPTIONS": true, "GIT_SSH_COMMAND": true, "GIT_EXTERNAL_DIFF": true, "GIT_PAGER": true,
		"PAGER": true, "PSMODULEPATH": true,
		// git, ssh and most tools read their user config from these.
		"HOME": true, "XDG_CONFIG_HOME": true, "USERPROFILE": true, "HOMEDRIVE": true, "HOMEPATH": true,
	}
	// gateVarGuardedHeads take flags that write or run code, so an unresolved
	// variable among their arguments may be one.
	gateVarGuardedHeads = map[string]bool{
		"sed": true, "find": true, "fd": true, "fdfind": true, "tail": true, "awk": true, "sort": true,
		"uniq": true, "date": true, "printf": true, "file": true,
	}
)

// hasVarFlagOrOperand reports an argument that is a variable, or a flag that
// holds one: the value could be a flag that writes. A variable inside a longer
// word, such as a sed script `s|^|$f: |`, is text.
func hasVarFlagOrOperand(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "$") || (strings.HasPrefix(a, "-") && gateVarRefRE.MatchString(a)) {
			return true
		}
	}
	return false
}

// leadingAssignmentHijacks reports `PATH=x cmd` or a bare `PATH=x`.
func leadingAssignmentHijacks(body string) bool {
	// A wrapper (`env`, `command`, `sudo`, …) in front of an assignment, or
	// between two of them, hides nothing from bash: strip it at every step.
	rest := gateStripCommandWrappers(body)
	for {
		m := gateLeadingAssignmentRE.FindString(rest)
		if m == "" {
			return false
		}
		if name, _, ok := strings.Cut(strings.TrimSpace(m), "="); ok && gateHijackVar(name) {
			return true
		}
		rest = gateStripCommandWrappers(rest[len(m):])
	}
}

// gateDeclareHeads are the builtins that assign the variables they are given.
var gateDeclareHeads = map[string]bool{
	"export": true, "set": true, "declare": true, "typeset": true, "readonly": true, "local": true, "setenv": true,
}

// declareArgsHijack checks every NAME=value argument of an assigning builtin,
// whatever flags stand between them (`declare -x GIT_SSH=…`, `export -n …`).
// csh `setenv NAME value` names the variable in a word of its own.
func declareArgsHijack(head string, args []string) bool {
	for i, a := range args {
		if strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+") {
			continue
		}
		name, _, ok := strings.Cut(a, "=")
		if (ok || (head == "setenv" && i == 0)) && gateHijackVar(strings.Trim(name, `"'`)) {
			return true
		}
	}
	return false
}

// gateGitSafeVars are the GIT_ variables that run no program and name no
// config or repository: every other GIT_ name counts as a hijack (GIT_SSH,
// GIT_PROXY_COMMAND, GIT_EXEC_PATH, GIT_ASKPASS, GIT_DIR, the
// GIT_CONFIG_COUNT/KEY/VALUE triple, …).
var gateGitSafeVars = map[string]bool{"GIT_TERMINAL_PROMPT": true, "GIT_OPTIONAL_LOCKS": true}

// gateHijackVar reports whether assigning the named variable changes which
// program or script a later command runs.
func gateHijackVar(name string) bool {
	n := strings.ToUpper(strings.TrimSpace(name))
	// `NAME+=value` appends and `NAME[0]=value` sets an element: both assign NAME.
	n = strings.TrimSuffix(n, "+")
	if i := strings.IndexByte(n, '['); i > 0 {
		n = n[:i]
	}
	if gateHijackVars[n] || n == "SSH_ASKPASS" {
		return true
	}
	return strings.HasPrefix(n, "GIT_") && !gateGitSafeVars[n]
}

// sedVarOperandOK accepts `sed [flags] <script> "$f"` when the variable is the
// only variable reference and the last word, and sedReadOnly accepts the flags
// and the script.
func sedVarOperandOK(tokens []string, body string) bool {
	if len(tokens) < 3 || len(gateVarRefRE.FindAllString(strings.Join(tokens, " "), -1)) != 1 || !gateVarRefRE.MatchString(tokens[len(tokens)-1]) {
		return false
	}
	return sedReadOnly(body, true)
}

// gateWriteMutatorHeads are programs that change files, processes or services
// with no further argument test.
var gateWriteMutatorHeads = map[string]bool{
	"rm": true, "rmdir": true, "mv": true, "cp": true, "mkdir": true, "touch": true, "ln": true,
	"chmod": true, "chown": true, "dd": true, "truncate": true, "shred": true, "install": true,
	"del": true, "erase": true, "ren": true, "rename": true, "rd": true, "md": true, "move": true, "copy": true,
	"remove-item": true, "move-item": true, "copy-item": true, "new-item": true, "rename-item": true,
	"clear-content": true, "set-itemproperty": true, "set-item": true, "new-itemproperty": true,
	"remove-itemproperty": true, "ri": true, "mi": true, "cpi": true, "ni": true,
	"stop-process": true, "spps": true, "epcsv": true, "kill": true, "pkill": true, "killall": true, "taskkill": true,
	"stop-service": true, "start-service": true, "restart-service": true,
	"restart-computer": true, "stop-computer": true, "shutdown": true,
	"wget": true, "make": true, "eval": true, "source": true, "trap": true, ".": true,
	"export-csv": true, "export-clixml": true, "compress-archive": true, "expand-archive": true, "rni": true,
	"unblock-file": true, "set-executionpolicy": true, "sc": true, "clc": true, "xcopy": true, "robocopy": true,
	"attrib": true, "mklink": true, "icacls": true, "setx": true, "npx": true, "bunx": true, "pnpx": true,
	"iex": true, "invoke-expression": true, "invoke-command": true, "icm": true, "start-job": true,
}

// gateWriteTargetHeads write to the files named as operands; an operand that is
// the null device or the session scratchpad is bookkeeping.
var gateWriteTargetHeads = map[string]bool{
	"tee": true, "out-file": true, "set-content": true, "add-content": true, "ac": true, "tee-object": true,
}

// gateInterpreterHeads run inline or script code. Only a version query passes.
var gateInterpreterHeads = map[string]bool{
	"python": true, "python2": true, "python3": true, "py": true, "pythonw": true, "pypy": true, "pypy3": true,
	"node": true, "nodejs": true, "deno": true, "ruby": true, "perl": true, "php": true, "lua": true,
	"pwsh": true, "powershell": true, "bash": true, "sh": true, "zsh": true, "fish": true, "dash": true,
	"wsl":  true,
	"psql": true, "sqlcmd": true, "mysql": true, "mariadb": true, "sqlite3": true, "mongosh": true,
	"mongo": true, "redis-cli": true, "bcp": true, "invoke-sqlcmd": true,
}

// gateVersionedInterpreterRE spots a numbered interpreter such as python3.12 or
// ruby3.2.
var gateVersionedInterpreterRE = regexp.MustCompile(`^(?:python|pypy|ruby|php|perl|lua|node)\d[\d.]*w?$`)

func isInterpreterHead(head string) bool {
	return gateInterpreterHeads[head] || gateVersionedInterpreterRE.MatchString(head)
}

// gateScriptExtRE spots a program name that is a script file.
var gateScriptExtRE = regexp.MustCompile(`(?i)\.(?:sh|bash|zsh|ps1|bat|cmd|py|rb|pl|js|mjs|cjs)$`)

// gateLocalScriptHead reports a command whose program is a script: a relative
// path (./build.sh, .\x.ps1, ../tool) or a file with a script extension. It
// runs code the gate cannot read.
func gateLocalScriptHead(body string) bool {
	fields := strings.Fields(gateEffectiveSegmentText(body))
	if len(fields) == 0 {
		return false
	}
	first := gateSlashPath(strings.Trim(fields[0], "\"'"))
	relativePath := strings.Contains(first, "/") && !gateAbsPathRE.MatchString(first) && !strings.ContainsAny(first, "~$,@:") && !strings.HasPrefix(strings.TrimSpace(fields[0]), "\"")
	return relativePath || gateScriptExtRE.MatchString(first)
}

var gateOpenHeads = map[string]bool{
	"start-process": true, "start": true, "open": true, "explorer": true, "xdg-open": true,
	"invoke-item": true, "ii": true, "saps": true,
}

var gateVersionOnlyArgs = map[string]bool{"--version": true, "-v": true, "-V": true, "-VV": true, "--help": true, "-h": true}

var (
	gatePkgHeads = map[string]bool{"npm": true, "pnpm": true, "yarn": true, "bun": true}
	gatePkgVerbs = map[string]bool{
		"install": true, "i": true, "add": true, "run": true, "test": true, "t": true, "ci": true,
		"build": true, "exec": true, "dlx": true, "x": true, "remove": true, "rm": true, "uninstall": true,
		"update": true, "up": true, "upgrade": true, "publish": true, "link": true, "start": true, "create": true,
	}
	gateToolVerbs = map[string]map[string]bool{
		"dotnet":  {"build": true, "test": true, "run": true, "ef": true, "publish": true, "restore": true, "new": true, "add": true, "remove": true, "tool": true, "clean": true, "format": true, "watch": true, "pack": true, "nuget": true},
		"cargo":   {"build": true, "test": true, "run": true, "install": true, "bench": true, "clean": true, "fmt": true, "add": true, "remove": true, "update": true, "publish": true, "check": true, "clippy": true},
		"go":      {"build": true, "test": true, "run": true, "install": true, "generate": true, "get": true, "mod": true, "fmt": true, "clean": true, "work": true},
		"pip":     {"install": true, "uninstall": true, "download": true},
		"pip3":    {"install": true, "uninstall": true, "download": true},
		"pipx":    {"install": true, "uninstall": true, "upgrade": true, "run": true},
		"uv":      {"pip": true, "add": true, "remove": true, "sync": true, "run": true, "tool": true},
		"poetry":  {"install": true, "add": true, "remove": true, "update": true, "run": true, "build": true, "publish": true},
		"winget":  {"install": true, "uninstall": true, "upgrade": true},
		"choco":   {"install": true, "uninstall": true, "upgrade": true},
		"scoop":   {"install": true, "uninstall": true, "update": true},
		"apt":     {"install": true, "remove": true, "upgrade": true, "purge": true},
		"apt-get": {"install": true, "remove": true, "upgrade": true, "purge": true},
		"brew":    {"install": true, "uninstall": true, "upgrade": true},
	}
	gateGitWriteSubs = map[string]bool{
		"commit": true, "add": true, "push": true, "merge": true, "rebase": true, "cherry-pick": true,
		"reset": true, "checkout": true, "switch": true, "clean": true, "restore": true, "apply": true,
		"am": true, "revert": true, "pull": true, "rm": true, "mv": true, "init": true, "clone": true,
		"update-ref": true, "gc": true, "prune": true, "repack": true, "maintenance": true, "bisect": true,
		"format-patch": true, "sparse-checkout": true, "fetch": true, "update-index": true,
		"filter-branch": true, "checkout-index": true, "hash-object": true, "symbolic-ref": true,
	}
	gateGitBranchWriteFlags = map[string]bool{
		"-d": true, "-D": true, "-m": true, "-M": true, "-c": true, "-C": true, "-f": true,
		"--delete": true, "--move": true, "--copy": true, "--force": true, "-u": true,
		"--set-upstream-to": true, "--unset-upstream": true, "--edit-description": true,
	}
	gateGitSubSubWrites = map[string]map[string]bool{
		"worktree":  {"add": true, "remove": true, "move": true, "prune": true, "lock": true, "unlock": true, "repair": true},
		"remote":    {"add": true, "remove": true, "rm": true, "rename": true, "set-url": true, "prune": true, "set-head": true, "update": true},
		"submodule": {"update": true, "add": true, "init": true, "deinit": true, "sync": true, "foreach": true},
		"notes":     {"add": true, "append": true, "edit": true, "remove": true, "copy": true},
		"reflog":    {"expire": true, "delete": true},
	}
	gateGitBranchListFlags = map[string]bool{
		"-l": true, "--list": true, "--show-current": true, "-a": true, "--all": true, "-r": true, "--remotes": true,
		"-v": true, "-vv": true, "--verbose": true, "--merged": true, "--no-merged": true, "--contains": true,
		"--no-contains": true, "--points-at": true,
	}
	gateCurlWriteVerbRE   = regexp.MustCompile(`(?i)^(?:POST|PUT|DELETE|PATCH)$`)
	gateBrowserValueFlags = map[string]bool{"--session": true, "--profile": true, "--executable-path": true, "--headers": true, "--args": true, "--config": true, "--proxy": true, "--cdp": true, "--user-agent": true}
	gateBrowserReadVerbs  = map[string]bool{"snapshot": true, "get": true, "eval": true, "screenshot": true}
	gateGhWriteVerbs      = map[string]bool{"create": true, "merge": true, "close": true, "edit": true, "comment": true, "review": true, "reopen": true, "delete": true, "rerun": true, "cancel": true, "fork": true, "clone": true}
	gateBrowserNames      = map[string]bool{"chrome": true, "msedge": true, "firefox": true, "brave": true}
)

// odysseusShellWriteKind classifies a shell command: no known write, a known
// write, or a redirect into a plan, flow or spec-delta file.
func odysseusShellWriteKind(command, root string) shellWriteKind {
	noBodies := stripHeredocBodies(command)
	if gateFakeNullRE.MatchString(maskQuotedNested(noBodies)) {
		return shellWriteFound
	}
	c := strings.TrimSpace(gateInertRedirectRE.ReplaceAllString(noBodies, " "))
	if c == "" {
		return shellNoWrite
	}
	if gatePSMethodWriteRE.MatchString(maskQuotedNested(c)) {
		return shellWriteFound
	}
	// The segment walk cuts at a brace, so `git fetch origin {a:b,c:d}` would
	// reach gitWrites as `git fetch origin`; bash expands the braces into
	// refspecs or flags. The subcommand word is not looked for: it can be
	// quoted or come from a variable (2026-12-28 reviews).
	if gitCommandHasBrace(maskQuotedNested(c)) {
		return shellWriteFound
	}
	if gitFetchSpelled(command) && !gitFetchCommandPlain(command) {
		return shellWriteFound
	}
	segs, flatRaw, flatMasked := flattenShellSegments(c)
	if countAssignmentSegments(segs) > gateMaxAssignments {
		return shellWriteFound
	}
	segs = expandFlagAssignments(flatMasked, segs)
	segs = substituteAssignments(flatRaw, segs)
	kind := shellNoWrite
	afterControl := false
	env := shellEnv{root: root, command: command}
	orig := maskQuotedNested(c)
	for _, seg := range segs {
		// The literal-text brace check above misses a git head that is quoted
		// or comes from a variable; here the head is resolved.
		if gitSegmentCutAtBrace(seg, orig) {
			kind = shellWriteFound
		}
		switch shellSegmentWrite(seg, 0, afterControl, env) {
		case shellDocRedirect:
			return shellDocRedirect
		case shellWriteFound:
			kind = shellWriteFound
		}
		if t := strings.TrimSpace(seg.raw); t != "" {
			afterControl = gateControlHeadRE.MatchString(t)
		}
		env.movedDir = env.movedDir || segmentChangesDir(seg.raw)
	}
	return kind
}

// shellEnv is what a segment needs to know about the command around it: the
// containment root of the call, and whether an earlier segment changed the
// directory, which makes every relative target resolve somewhere else.
type shellEnv struct {
	root     string
	movedDir bool
	// command is the whole call, which a fetch is judged against.
	command string
}

// segmentChangesDir reports a directory verb anywhere in the segment's words.
func segmentChangesDir(raw string) bool {
	for _, f := range strings.Fields(raw) {
		if gateDirVerbs[strings.ToLower(strings.Trim(f, `"'`))] {
			return true
		}
	}
	return false
}

// gateMaxAssignments caps the NAME=value segments in one command. Both
// assignment expansions rescan every later segment for each assignment, so a
// command of thousands of them (a 96 KB `D=-x;` line took 54 s) outlasted the
// hook's time limit. A real planning command holds a handful.
const gateMaxAssignments = 64

func countAssignmentSegments(segs []shellSegment) int {
	n := 0
	for _, seg := range segs {
		if gateAssignmentRE.MatchString(strings.TrimSpace(seg.raw)) {
			n++
		}
	}
	return n
}

// expandFlagAssignments expands a variable that holds a flag (`D=-delete;
// find . "$D"`) into the later segments, unquoted, so the flag guards read it.
// substituteAssignments skips such a value on purpose: quoted, it hides the flag
// from the quote mask.
func expandFlagAssignments(flatMasked string, segs []shellSegment) []shellSegment {
	out := segs
	for i := 0; i < len(out)-1; i++ {
		m := gateAssignmentRE.FindStringSubmatch(strings.TrimSpace(out[i].raw))
		if m == nil || !segmentSeparatorKeepsVar(flatMasked, out[i]) {
			continue
		}
		value := assignmentLiteral(m[2])
		if !strings.HasPrefix(value, "-") || strings.ContainsAny(value, "\"'`$ ") {
			continue
		}
		name := regexp.QuoteMeta(m[1])
		quotedRef := regexp.MustCompile(`"(?:\$\{` + name + `\}|\$` + name + `\b)"`)
		bareRef := regexp.MustCompile(`\$\{` + name + `\}|\$` + name + `\b`)
		next := make([]shellSegment, len(out))
		copy(next, out)
		for j := i + 1; j < len(next); j++ {
			expanded := next[j].raw
			if strings.Contains(expanded, m[1]) {
				expanded = bareRef.ReplaceAllLiteralString(quotedRef.ReplaceAllLiteralString(next[j].raw, value), value)
			}
			if expanded != next[j].raw {
				next[j] = shellSegment{raw: expanded, masked: maskQuoted(expanded), end: next[j].end}
			}
		}
		out = next
	}
	return out
}

// isReadOnlyShellCommand reports whether command holds no known write.
func isReadOnlyShellCommand(command string) bool {
	return odysseusShellWriteKind(command, "") == shellNoWrite
}

// stripHeredocBodies drops here-document bodies: they are text for a program,
// not commands. The opener line stays, so `cat > file <<'EOF'` still shows its
// redirect and `python - <<'EOF'` still shows its interpreter.
func stripHeredocBodies(command string) string {
	stripped, _ := splitHeredocs(command)
	return stripped
}

// heredoc is one here-document: the line that opens it and its body.
type heredoc struct{ opener, body string }

// splitHeredocs is stripHeredocBodies plus the bodies it found, a body the
// shell expands (and the stripped text therefore keeps) included.
func splitHeredocs(command string) (string, []heredoc) {
	var docs []heredoc
	if !strings.Contains(command, "<<") {
		return command, docs
	}
	lines := strings.Split(command, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		out = append(out, line)
		masked := maskQuoted(line)
		at := -1
		for from := 0; from < len(masked); {
			j := strings.Index(masked[from:], "<<")
			if j < 0 {
				break
			}
			j += from
			if j+2 < len(masked) && masked[j+2] == '<' {
				from = j + 3
				continue
			}
			at = j
			break
		}
		if at < 0 {
			continue
		}
		m := gateHeredocRE.FindStringSubmatch(line[at:])
		if m == nil {
			continue
		}
		delim := firstNonEmpty(m[1], m[2], m[3])
		dash := strings.HasPrefix(m[0], "<<-")
		end := -1
		for j := i + 1; j < len(lines); j++ {
			l := strings.TrimRight(lines[j], "\r")
			if dash {
				l = strings.TrimLeft(l, "\t")
			}
			if l == delim {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		docs = append(docs, heredoc{opener: line, body: strings.Join(lines[i+1:end], "\n")})
		if m[3] != "" {
			expands := false
			for _, b := range lines[i+1 : end] {
				if strings.Contains(b, "$(") || strings.Contains(b, "`") {
					expands = true
				}
			}
			if expands {
				continue
			}
		}
		i = end
	}
	return strings.Join(out, "\n"), docs
}

// gateKratosAsksHelp reports whether a kratos command line is a help request:
// `--help` or `-h` is present before any `--` and no other flag appears. A flag
// before it may take the help word as its value, so the command then runs.
func gateKratosAsksHelp(args []string) bool {
	help := false
	for _, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--help" || a == "-h":
			help = true
		case strings.HasPrefix(a, "-"):
			return false
		}
	}
	return help
}

// maskQuotedNested is maskQuoted for a command whose double-quoted spans hold
// substitutions. Text inside a quoted span is blanked, but the code inside a
// `$(…)` or backtick substitution in that span is a command of its own and
// keeps its own quote rules, so a redirect, flag or head in it stays readable.
// The result has the length of s. An unbalanced quote leaves the rest of the
// text unmasked, the stricter reading, as maskQuoted does.
func maskQuotedNested(s string) string {
	m := nestedMasker{s: s, out: []byte(s)}
	m.code(0, 0)
	return string(m.out)
}

type nestedMasker struct {
	s   string
	out []byte
}

// code scans command text from i. closer is 0 at the top, ')' inside `$(` and
// a backtick inside a backtick pair. It returns the index after the closer and
// whether the text was balanced.
func (m *nestedMasker) code(i int, closer byte) (int, bool) {
	depth := 0
	for i < len(m.s) {
		c := m.s[i]
		switch {
		case c == '\\':
			i += 2
		case c == '\'':
			end := strings.IndexByte(m.s[i+1:], '\'')
			if end < 0 {
				return len(m.s), false
			}
			for k := i + 1; k <= i+end; k++ {
				m.out[k] = 'x'
			}
			i += end + 2
		case c == '"':
			var ok bool
			if i, ok = m.quoted(i, closer == '`'); !ok {
				return len(m.s), false
			}
		case c == '$' && i+1 < len(m.s) && m.s[i+1] == '(':
			var ok bool
			if i, ok = m.code(i+2, ')'); !ok {
				return len(m.s), false
			}
		case c == '(' && closer == ')':
			depth++
			i++
		case c == ')' && closer == ')':
			if depth == 0 {
				return i + 1, true
			}
			depth--
			i++
		case c == '`':
			if closer == '`' {
				return i + 1, true
			}
			var ok bool
			if i, ok = m.code(i+1, '`'); !ok {
				return len(m.s), false
			}
		default:
			i++
		}
	}
	return len(m.s), closer == 0
}

// survivesNestedQuotes is survivesDoubleQuotes for the nested mask. A `$(` and
// a backtick open their own scan before this test runs, so a parenthesis that
// reaches it is literal text, as in the pattern "a\.(b|c)". Left readable it
// became a segment boundary in flattenedBytes and cut the quoted text into
// fragments the head check read as commands.
func survivesNestedQuotes(b byte) bool {
	return b == '$' || b == '`'
}

// quoted scans a double-quoted span that opens at i and returns the index after
// its closing quote. Inside a backtick pair (inTick) bash strips the backslash
// of an escaped backtick and runs the inner substitution. The escaped closer is
// not recognized, so the scan ends unbalanced and the rest stays unmasked, the
// stricter reading.
func (m *nestedMasker) quoted(i int, inTick bool) (int, bool) {
	var blank []int
	j := i + 1
	for j < len(m.s) {
		c := m.s[j]
		switch {
		case c == '"':
			for _, k := range blank {
				m.out[k] = 'x'
			}
			return j + 1, true
		case c == '\\' && j+1 < len(m.s) && m.s[j+1] == '$':
			// PowerShell reads a backslash as a literal, so `\$(` still opens a
			// subexpression there. Blank the backslash only; `$(` scans next.
			blank = append(blank, j)
			j++
		case c == '\\' && inTick && j+1 < len(m.s) && m.s[j+1] == '`':
			blank = append(blank, j)
			j++
		case c == '\\':
			for k := j; k < j+2 && k < len(m.s); k++ {
				if !survivesNestedQuotes(m.s[k]) || (k == j+1 && m.s[k] == '`') {
					blank = append(blank, k)
				}
			}
			j += 2
		case c == '$' && j+1 < len(m.s) && m.s[j+1] == '(':
			var ok bool
			if j, ok = m.code(j+2, ')'); !ok {
				return len(m.s), false
			}
		case c == '`':
			var ok bool
			if j, ok = m.code(j+1, '`'); !ok {
				return len(m.s), false
			}
		default:
			if !survivesNestedQuotes(c) {
				blank = append(blank, j)
			}
			j++
		}
	}
	return len(m.s), false
}

// flattenedBytes returns raw and masked copies of command in which every
// construct that opens or closes a nested command — `$(`, `<(`, `>(`, a
// parenthesis, a backtick, a brace — is a `;`, so the nested command is a
// segment of its own. A `${NAME}` reference stays whole. Single-quoted text
// keeps its mask, so a `)` inside it stays inert.
func flattenedBytes(command string) (raw, masked []byte) {
	raw = []byte(command)
	masked = []byte(maskQuotedNested(command))
	noBrace := false
	for i := 0; i < len(masked); i++ {
		switch masked[i] {
		case '`', '}', ')':
			raw[i], masked[i] = ';', ';'
		case '(':
			raw[i], masked[i] = ';', ';'
			if i > 0 && (masked[i-1] == '$' || masked[i-1] == '<' || masked[i-1] == '>') {
				raw[i-1], masked[i-1] = ';', ';'
			}
		case '{':
			raw[i], masked[i] = ';', ';'
		case '$':
			if i+1 < len(masked) && masked[i+1] == '{' && !noBrace {
				end := bytes.IndexByte(masked[i:], '}')
				if end < 0 {
					noBrace = true
				} else if end > 0 && !bytes.Contains(masked[i:i+end], []byte("$(")) && bytes.IndexByte(masked[i:i+end], '`') < 0 {
					i += end
				}
			}
		}
	}
	return raw, masked
}

// flattenShellSegments splits command into the commands a shell would run,
// nested ones included. It also returns the flattened raw and masked text the
// segment offsets refer to.
func flattenShellSegments(command string) (segs []shellSegment, flatRaw, flatMasked string) {
	raw, masked := flattenedBytes(command)
	rs, ms := string(raw), string(masked)
	start := 0
	for _, loc := range gateSegmentSplitRE.FindAllStringIndex(ms, -1) {
		if loc[0] > start {
			segs = append(segs, shellSegment{raw: rs[start:loc[0]], masked: ms[start:loc[0]], end: loc[0]})
		}
		start = loc[1]
	}
	if start < len(rs) {
		segs = append(segs, shellSegment{raw: rs[start:], masked: ms[start:], end: len(rs)})
	}
	return segs, rs, ms
}

// gateWriteTargetAllowed reports a redirect target that creates no project
// file: the null device, a standard stream, or the session scratchpad.
func gateWriteTargetAllowed(t string) bool {
	t = strings.Trim(strings.TrimSpace(t), `"'`)
	if t == "" {
		return false
	}
	switch strings.ToLower(t) {
	case "/dev/null", "nul", "$null", "/dev/stderr", "/dev/stdout":
		return true
	}
	clean := strings.ToLower(path.Clean(gateSlashPath(t)))
	return gateAbsPathRE.MatchString(clean) && gateTempClaudeRE.MatchString(clean)
}

// trimPair trims the whitespace around raw and cuts masked by the same
// offsets. A masked copy is as long as its raw text, so one set of offsets
// serves both; slicing raw with an offset read from a separately trimmed masked
// string was the 2026-11-16 panic. Two strings of different length have no
// shared offsets, so the pair is reported as unusable.
func trimPair(raw, masked string) (string, string, bool) {
	if len(raw) != len(masked) {
		return "", "", false
	}
	lead := len(raw) - len(strings.TrimLeft(raw, " \t\r\n"))
	end := len(strings.TrimRight(raw, " \t\r\n"))
	if end < lead {
		end = lead
	}
	return raw[lead:end], masked[lead:end], true
}

func shellSegmentWrite(seg shellSegment, depth int, afterControl bool, env shellEnv) shellWriteKind {
	raw, masked, ok := trimPair(seg.raw, seg.masked)
	if !ok {
		return shellWriteFound
	}
	if raw == "" {
		return shellNoWrite
	}
	kind := shellNoWrite
	for _, m := range gateRedirectTargetRE.FindAllStringSubmatchIndex(masked, -1) {
		target := ""
		if m[2] >= 0 {
			target = raw[m[2]:m[3]]
		}
		if gateWriteTargetAllowed(target) {
			continue
		}
		if gateDocTargetRE.MatchString(gateSlashPath(target)) {
			return shellDocRedirect
		}
		kind = shellWriteFound
	}
	body, mbody := raw, masked
	for {
		loc := gateLeadingKeywordRE.FindStringIndex(body)
		if loc == nil || loc[1] == 0 {
			break
		}
		timed := strings.EqualFold(strings.TrimSpace(body[:loc[1]]), "time")
		if body, mbody, ok = trimPair(body[loc[1]:], mbody[loc[1]:]); !ok {
			return shellWriteFound
		}
		if timed && strings.HasPrefix(body, "-") {
			return shellWriteFound // `time -p rm x`: the flag hides the program
		}
	}
	if kind == shellNoWrite && segmentCommandWrites(body, mbody, depth, afterControl, env) {
		kind = shellWriteFound
	}
	return kind
}

// segmentCommandWrites reports a known write in the command a segment runs.
func segmentCommandWrites(body, masked string, depth int, afterControl bool, env shellEnv) bool {
	if leadingAssignmentHijacks(body) {
		return true
	}
	head := gateSegmentHead(body)
	// `git-<sub>` is git's own program for a subcommand, and takes none of the
	// subcommand's limits below with it: every such program is denied.
	if fields := strings.Fields(gateEffectiveSegmentText(body)); len(fields) > 0 {
		for _, name := range gateProgramNames(fields[0]) {
			if strings.HasPrefix(name, "git-") {
				return true
			}
		}
	}
	switch head {
	case "", "for", "foreach", "select", "case", "switch", "done", "fi", "esac", "function", "in":
		return false
	}
	if isGodLoaderCommand(body) {
		return false
	}
	// A wrapper's flag (`env -i rm x`) leaves a head that starts with "-": the
	// program behind it is unreadable. A bare `-join` after a parenthesis is a
	// PowerShell operator, not a wrapper flag.
	if (strings.HasPrefix(head, "-") && gateStripCommandWrappers(body) != body) || (head != "kratos" && gateLocalScriptHead(body)) {
		return true
	}
	tokens := gateSegmentTokens(body)
	if len(tokens) == 0 {
		return false
	}
	args := tokens[1:]
	if gateVarHeadRE.MatchString(head) {
		if len(args) == 0 {
			return !afterControl
		}
		return !gatePSOperatorRE.MatchString(args[0])
	}
	if gateVarGuardedHeads[head] && hasVarFlagOrOperand(strings.Fields(strings.ReplaceAll(masked, `"`, ""))) {
		return !(head == "sed" && sedVarOperandOK(tokens, body))
	}
	if gateDeclareHeads[head] && declareArgsHijack(head, args) {
		return true
	}
	if head == "mkdir" {
		return !mkdirPlanningOnly(strings.Fields(gateEffectiveSegmentText(body))[1:], env)
	}
	if gateWriteMutatorHeads[head] {
		return true
	}
	if gateWriteTargetHeads[head] {
		return !allOperandsAllowedTargets(args)
	}
	if isInterpreterHead(head) {
		return !versionQueryOnly(args)
	}
	if gateOpenHeads[head] || head == "cmd" {
		return !(gateOpensPlanPage(body) || opensPlanPageWithBrowser(args))
	}
	switch head {
	case "kratos":
		return !(gateKratosReadOnlySubcommandRE.MatchString(strings.Join(args, " ")) || gateKratosAsksHelp(args) || gateOpensPlanPage(body))
	case "git":
		args = gitSegmentArgs(body)
		g := parseGitArgs(args)
		// A command that contacts a remote runs what the repository's config
		// names (core.sshCommand, a remote helper), so it is allowed only in
		// the directory the call started in: no earlier cd, no option that
		// names another one.
		if gitContactsRemote(g) && (env.movedDir || g.movedRepo) {
			return true
		}
		// The command is checked here too: a variable can spell both words.
		if g.sub == "fetch" && !gitFetchCommandPlain(env.command) {
			return true
		}
		return gitWrites(args, masked)
	case "sed":
		return !sedReadOnly(body, false)
	case "find":
		return gateFindActionRE.MatchString(masked)
	case "fd", "fdfind":
		return gateFdExecRE.MatchString(masked)
	case "tail":
		return gateFollowFlagRE.MatchString(masked)
	case "file":
		return gateFileCompileRE.MatchString(masked)
	case "awk":
		return !gateAwkIsFilter(body)
	case "date":
		return gateDateSetsClock(tokens)
	case "sort":
		return gateSortWritesFile(tokens)
	case "uniq":
		return gateUniqWritesFile(tokens)
	case "printf":
		return gatePrintfAssignsVar(tokens)
	case "curl":
		return curlWrites(args)
	case "invoke-restmethod", "irm", "invoke-webrequest", "iwr":
		return restWrites(args)
	case "agent-browser":
		return browserWrites(args)
	case "gh":
		return ghWrites(args)
	case "xargs", "nohup", "exec", "timeout", "watch", "nice", "ionice", "setsid":
		if rest := peelRunner(head, args); len(rest) > 0 && depth < 4 {
			joined := strings.Join(rest, " ")
			return shellSegmentWrite(shellSegment{raw: joined, masked: maskQuoted(joined)}, depth+1, false, env) != shellNoWrite
		}
		return false
	}
	if gatePkgHeads[head] {
		return pkgWrites(head, args)
	}
	if verbs, ok := gateToolVerbs[head]; ok {
		return toolWrites(head, verbs, args)
	}
	return false
}

// mkdirPlanningOnly reports a mkdir whose every target is a directory the
// plan-mode Write allowlist covers (isPlanningDirPath). The only flags allowed
// are -p, -v and --parents; a variable, glob, brace, tilde or substitution in a
// target, or no target at all, is not. A PowerShell array (`a,b`), a quote that
// does not wrap the whole token, a drive-relative target (`C:x`), and any
// directory change earlier in the command each move a target out of the root.
func mkdirPlanningOnly(args []string, env shellEnv) bool {
	if env.movedDir {
		return false
	}
	targets := 0
	for _, a := range args {
		inner := unwrapQuotes(a)
		switch {
		case a == "":
		case a == "--parents" || a == "-p" || a == "-v" || a == "-pv" || a == "-vp":
		case strings.HasPrefix(a, "-"):
			return false
		case strings.ContainsAny(inner, "$*?[]{}~`;<>&|()!#,=@\"'"):
			return false
		case driveRelative(inner):
			return false
		case !isPlanningDirPath(inner, env.root):
			return false
		default:
			targets++
		}
	}
	return targets > 0
}

// unwrapQuotes cuts one pair of quotes that wraps the whole token.
func unwrapQuotes(a string) string {
	if len(a) >= 2 && (a[0] == '"' || a[0] == '\'') && a[len(a)-1] == a[0] {
		return a[1 : len(a)-1]
	}
	return a
}

// driveRelative reports `X:` not followed by a slash, a path Windows resolves
// against the current directory of drive X.
func driveRelative(p string) bool {
	if len(p) < 2 || p[1] != ':' || !(p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z') {
		return false
	}
	return len(p) == 2 || (p[2] != '/' && p[2] != '\\')
}

func operands(args []string) []string {
	var out []string
	for _, a := range args {
		switch {
		case a == "":
		case strings.HasPrefix(a, "-"):
			if _, v, ok := strings.Cut(a, ":"); ok && v != "" {
				out = append(out, v)
			}
		default:
			out = append(out, a)
		}
	}
	return out
}

func allOperandsAllowedTargets(args []string) bool {
	ops := operands(args)
	if len(ops) == 0 {
		return true
	}
	for _, o := range ops {
		if !gateWriteTargetAllowed(o) {
			return false
		}
	}
	return true
}

func versionQueryOnly(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		if !gateVersionOnlyArgs[a] {
			return false
		}
	}
	return true
}

// gatePlanPageOperand reports an operand that names the plan's page, as a path
// or as a file:// URL.
func gatePlanPageOperand(op string) bool {
	u := gateSlashPath(strings.Trim(op, `"'`))
	u = strings.TrimPrefix(strings.TrimPrefix(u, "file:///"), "file://")
	if strings.Contains(u, "://") {
		return false
	}
	p := path.Clean(u)
	return strings.HasSuffix(p, ".html") && strings.Contains(p, gatePlanRoot()+"/")
}

// opensPlanPageWithBrowser accepts `Start-Process $browser <plan page>`: one
// plan-page operand, every other operand a variable or a browser program.
func opensPlanPageWithBrowser(args []string) bool {
	page := false
	for _, op := range operands(args) {
		switch {
		case gatePlanPageOperand(op):
			if page {
				return false
			}
			page = true
		case strings.HasPrefix(op, "$"):
		default:
			base := strings.ToLower(gateSlashPath(op))
			base = strings.TrimSuffix(base[strings.LastIndex(base, "/")+1:], ".exe")
			if !gateBrowserNames[base] {
				return false
			}
		}
	}
	return page
}

// gitFetchPlainArgRE matches a remote or branch name: no colon (so no refspec
// that writes a local branch and no `ext::` transport) and no leading dash.
var gitFetchPlainArgRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)

// gitCommandRE matches a git head and the rest of its simple command.
var gitCommandRE = regexp.MustCompile(`\bgit\b[^;&|\r\n]*`)

// gitBraceRevRE and gitBraceVarRE match what may follow an allowed brace: a
// revision suffix (`@{0}`, `@{upstream}`, `@{-1}`) and a variable name.
var (
	gitBraceRevRE = regexp.MustCompile(`^[A-Za-z0-9-]*\}`)
	gitBraceVarRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\}`)
)

// gitSegmentCutAtBrace reports a segment whose resolved head is git and which
// flattening ended at an unquoted `{` of the original text: bash would expand
// that brace into more git arguments. orig is the masked text the segment
// offsets refer to, before braces became separators. A revision suffix
// (`HEAD@{1}`) and the `{}` placeholder are not expansions.
func gitSegmentCutAtBrace(seg shellSegment, orig string) bool {
	if seg.end < 0 || seg.end >= len(orig) || orig[seg.end] != '{' {
		return false
	}
	head := strings.ToLower(strings.Trim(gateSegmentHead(seg.raw), `"'\`))
	head = strings.TrimSuffix(head[strings.LastIndexAny(head, `/\`)+1:], ".exe")
	if head != "git" {
		return false
	}
	after := orig[seg.end+1:]
	if strings.HasPrefix(after, "}") {
		return false
	}
	return !(strings.HasSuffix(seg.masked, "@") && gitBraceRevRE.MatchString(after))
}

// gitCommandHasBrace reports an unquoted `{` in a git command that is not a
// revision suffix, a `${NAME}` reference or the `{}` placeholder of find and
// xargs. It does not try to tell an expansion from a literal brace: bash's
// rules (escapes, nesting, quotes inside) are not mirrored here.
func gitCommandHasBrace(masked string) bool {
	for _, cmd := range gitCommandRE.FindAllString(masked, -1) {
		for i := 0; i < len(cmd); i++ {
			if cmd[i] != '{' {
				continue
			}
			after := cmd[i+1:]
			switch {
			case strings.HasPrefix(after, "}"):
			case i > 0 && cmd[i-1] == '@' && gitBraceRevRE.MatchString(after):
			case i > 0 && cmd[i-1] == '$' && gitBraceVarRE.MatchString(after):
			default:
				return true
			}
		}
	}
	return false
}

// gitFetchIsPlain reports whether a `git fetch` only updates remote-tracking
// refs: the planner reads the latest remote state before it plans (3 denials
// in the week of 2026-12-21; the user lifted the 2026-11-09 ban on
// 2026-12-28). Any flag but --all, --tags and --quiet stays a write: --prune
// deletes refs, --upload-pack runs a program, -f and a refspec rewrite local
// branches.
func gitFetchIsPlain(rest []string) bool {
	for _, a := range rest {
		switch a {
		case "--all", "--tags", "-q", "--quiet":
			continue
		}
		// `..` steps out of the repository: git fetches from a path.
		if !gitFetchPlainArgRE.MatchString(a) || strings.Contains(a, "..") {
			return false
		}
	}
	return true
}

// A fetch runs what the environment and the repository's config name, so the
// gate does not look for the ways a command can change them. It asks two
// questions: can any word of the command run a fetch (gitFetchSpelled, read
// widely), and if so, is the whole command in a small grammar of a plain fetch
// beside plain reads (gitFetchCommandPlain, read narrowly).

var (
	gateRedirectOperatorRE = regexp.MustCompile(`^\d?[<>]+&?$`)
	// gateBraceProgramRE matches a brace expansion, the only kind of brace word
	// that bash turns into a program name and its arguments.
	gateBraceProgramRE = regexp.MustCompile(`^g?\{.*(?:,|\.\.).*\}`)
)

// gateCommandWords splits command at unquoted blanks and command separators,
// with each redirect operator as a word of its own. A nil word ends a simple
// command; a comment is dropped.
func gateCommandWords(command string) [][]string {
	command = strings.ReplaceAll(command, "\\\n", "")
	masked := maskQuotedNested(command)
	var cmds [][]string
	var words []string
	start := -1
	flush := func(end int) {
		if start >= 0 {
			words = append(words, command[start:end])
			start = -1
		}
	}
	for i := 0; i < len(masked); i++ {
		switch c := masked[i]; c {
		case ' ', '\t', '\r':
			flush(i)
		case '\n', ';', '&', '|':
			flush(i)
			// The `&` or `|` of `&>`, `>&` and `>|` belongs to a redirect.
			if (c == '&' && i+1 < len(masked) && masked[i+1] == '>') || (c != '\n' && c != ';' && i > 0 && (masked[i-1] == '>' || masked[i-1] == '<')) {
				continue
			}
			cmds, words = append(cmds, words), nil
		case '<', '>':
			// `<(` and `>(` stay in one word with what follows.
			if i+1 < len(masked) && masked[i+1] == '(' {
				if start < 0 {
					start = i
				}
				continue
			}
			// `2>` names a file descriptor: the digit is not a word.
			if start >= 0 && strings.Trim(command[start:i], "0123456789") == "" {
				start = -1
			}
			flush(i)
			words = append(words, string(c))
		case '#':
			if start >= 0 {
				continue
			}
			for i+1 < len(masked) && masked[i+1] != '\n' {
				i++
			}
		default:
			if start < 0 {
				start = i
			}
		}
	}
	flush(len(masked))
	return append(cmds, words)
}

// gateDequote drops the quote and escape characters that do not change which
// program or subcommand a word names.
func gateDequote(w string) string {
	return strings.NewReplacer(`"`, "", `'`, "", "`", "").Replace(w)
}

// gateProgramNames returns what a word may run: its base name read with a
// backslash as a path separator (Windows) and as an escape (bash).
func gateProgramNames(w string) []string {
	w = gateDequote(w)
	if i := strings.LastIndex(w, "("); i >= 0 {
		w = w[i+1:]
	}
	w = strings.TrimRight(w, ")")
	var out []string
	for _, p := range []string{w, strings.ReplaceAll(w, `\`, "")} {
		p = strings.ToLower(p[strings.LastIndexAny(p, `/\`)+1:])
		out = append(out, strings.TrimSuffix(p, ".exe"))
	}
	return out
}

// git's global options the gate knows. Every other one (`-c`, `--config-env`
// and `--exec-path` among them, which all run code) makes the command a write:
// an option the gate cannot place may take the next word as its value.
var (
	gateGitFlags = map[string]bool{
		"-p": true, "--paginate": true, "-P": true, "--no-pager": true, "--no-replace-objects": true, "--no-lazy-fetch": true,
		"--no-optional-locks": true, "--no-advice": true, "--bare": true, "--literal-pathspecs": true, "--glob-pathspecs": true,
		"--noglob-pathspecs": true, "--icase-pathspecs": true, "--version": true, "-v": true, "--help": true, "-h": true,
		"--html-path": true, "--man-path": true, "--info-path": true,
	}
	// The value of these is the next word, or follows `=` in a long form.
	gateGitValueOptions = map[string]bool{"-C": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--attr-source": true, "--super-prefix": true}
	// These point git at another repository.
	gateGitRepoOptions = map[string]bool{"-C": true, "--git-dir": true, "--work-tree": true}
)

// gitArgs is a git command line read past its global options.
type gitArgs struct {
	sub  string   // lower-case subcommand, "" when there is none
	word string   // the subcommand as written
	rest []string // the words after it
	// movedRepo: a global option names another repository. unknown: a global
	// option the gate does not know, where parsing stopped.
	movedRepo, unknown bool
}

// parseGitArgs is the one reading of git's global options.
func parseGitArgs(args []string) gitArgs {
	var g gitArgs
	for i := 0; i < len(args); i++ {
		w := strings.TrimRight(gateDequote(args[i]), ")")
		if gateRedirectOperatorRE.MatchString(w) {
			i++
			continue
		}
		if !strings.HasPrefix(w, "-") {
			g.sub, g.word, g.rest = strings.ToLower(w), args[i], args[i+1:]
			return g
		}
		name, _, joined := strings.Cut(w, "=")
		switch {
		case gateGitFlags[w]:
		case gateGitValueOptions[name] && (!joined || strings.HasPrefix(name, "--")):
			g.movedRepo = g.movedRepo || gateGitRepoOptions[name]
			if !joined {
				i++
			}
		default:
			g.unknown = true
			return g
		}
	}
	return g
}

// gitSegmentArgs returns the words after git in a segment, each quoted value
// one word, so `-C "/a b"` does not turn `b` into the subcommand.
func gitSegmentArgs(body string) []string {
	var words []string
	for _, cmd := range gateCommandWords(gateEffectiveSegmentText(body)) {
		words = append(words, cmd...)
	}
	if len(words) == 0 {
		return nil
	}
	for i, w := range words {
		words[i] = strings.NewReplacer(`"`, "", `'`, "").Replace(w)
	}
	return words[1:]
}

// gitContactsRemote reports a subcommand that talks to a remote and still
// passes gitWrites: fetch, ls-remote, and `remote show <name>` without -n.
func gitContactsRemote(g gitArgs) bool {
	switch g.sub {
	case "fetch", "ls-remote":
		return true
	case "remote":
		ops := operands(g.rest)
		if len(ops) < 2 || !strings.EqualFold(ops[0], "show") {
			return false
		}
		for _, a := range g.rest {
			if a == "-n" {
				return false
			}
		}
		return true
	}
	return false
}

// gateGitTransportSubs are the git subcommands, besides fetch and push, that
// move objects or run a transport command.
var gateGitTransportSubs = map[string]bool{"pull": true, "fetch-pack": true, "send-pack": true, "upload-pack": true, "receive-pack": true, "http-fetch": true, "http-push": true, "shell": true}

func wordsHold(words []string, want string) bool {
	for _, w := range words {
		if strings.EqualFold(gateDequote(w), want) {
			return true
		}
	}
	return false
}

// gitWordReaders are the programs whose arguments are data: a `git` among them
// is not run.
var gitWordReaders = map[string]bool{"echo": true, "cat": true, "grep": true, "rg": true, "ls": true, "head": true, "tail": true, "wc": true, "which": true, "type": true, "man": true, "find": true, "select-string": true, "write-host": true, "write-output": true}

// gitFetchSpelled reports a command in which some word can run a fetch: a git
// program followed by `fetch`, a git program in command position whose
// subcommand the gate cannot read, or a program name that is built at run time
// and followed by `fetch`.
func gitFetchSpelled(command string) bool {
	// A quote the mask misreads (in a comment, or in `$'…'`) blanks the lines
	// after it, so every line is also read alone, with and without its
	// continuations joined. `<<` in a comment makes the heredoc stripper drop
	// lines, so a command with a `#` is not stripped.
	text := stripHeredocBodies(command)
	if strings.Contains(command, "#") {
		text = command
	}
	cmds := gateCommandWords(text)
	for _, joined := range []string{text, strings.ReplaceAll(text, "\\\n", "")} {
		for _, line := range strings.Split(joined, "\n") {
			cmds = append(cmds, gateCommandWords(line)...)
		}
	}
	for _, words := range cmds {
		// A word can run a program unless a reader such as grep or echo came
		// before it in the same command; `(` and a backtick start a new one.
		reader, fed := false, false
		for i, w := range words {
			last := strings.LastIndexAny(w, "(`")
			if last >= 0 {
				reader = false
			}
			head := !reader
			reader = reader || gitWordReaders[strings.ToLower(gateDequote(w[last+1:]))]
			fed = fed || (head && w == "xargs")
			// The whole word, not its base name: a `/` in a later part of an
			// expansion must not hide the program that starts it.
			if whole := strings.ToLower(gateDequote(w)); strings.HasPrefix(whole, "git$") || (head && gateBraceProgramRE.MatchString(whole) && strings.Contains(whole, "git") && strings.Contains(whole, "fetch")) {
				return true
			}
			git, built := false, false
			for _, name := range gateProgramNames(w) {
				// A dashed program behind a runner the walk does not know.
				if rest, ok := strings.CutPrefix(name, "git-"); ok && (rest == "fetch" || rest == "push" || gateGitTransportSubs[rest] || strings.HasPrefix(rest, "remote-")) && !gateFetchReadHeads[words[0]] {
					return true
				}
				git = git || name == "git"
				built = built || (len(name) > 1 && name != "[[" && strings.ContainsAny(name+w, "$*?[{`"))
			}
			if !git && !(built && head) {
				continue
			}
			g := parseGitArgs(words[i+1:])
			if g.unknown {
				if git && (head || wordsHold(words[i+1:], "fetch")) {
					return true
				}
				continue
			}
			if g.word == "" {
				if git && head && fed {
					return true // xargs appends the subcommand
				}
				continue
			}
			sub := strings.TrimRight(g.word, "`)\"'")
			if strings.EqualFold(strings.ReplaceAll(gateDequote(sub), `\`, ""), "fetch") {
				return true
			}
			if head && ((git && strings.ContainsAny(sub, "$`{*?[")) || (built && strings.HasPrefix(sub, "$'"))) {
				return true
			}
		}
	}
	return false
}

var (
	// gateFetchNullRE matches the redirects that may stand in a fetch command.
	gateFetchNullRE     = regexp.MustCompile(`(\s)(?:2>&1|[12]?>/dev/null)([\s;|&]|$)`)
	gateRevisionBraceRE = regexp.MustCompile(`@\{[A-Za-z0-9-]*\}`)
	gateFetchPrefixRE   = regexp.MustCompile(`^(?:GIT_TERMINAL_PROMPT|GIT_OPTIONAL_LOCKS)=[01]$`)
	gateDurationRE      = regexp.MustCompile(`^\d+[smh]?$`)
	// gateFetchReadHeads and gateFetchReadSubs are the programs and git
	// subcommands that may stand beside a fetch.
	gateFetchReadHeads = map[string]bool{"echo": true, "cat": true, "head": true, "tail": true, "grep": true, "wc": true, "ls": true, "pwd": true, "true": true, "cut": true, "select-object": true, "select-string": true, "write-host": true, "write-output": true}
	gateFetchReadSubs  = map[string]bool{
		"status": true, "log": true, "show": true, "diff": true, "rev-parse": true, "rev-list": true, "merge-base": true,
		"describe": true, "shortlog": true, "blame": true, "ls-files": true, "ls-tree": true, "cat-file": true,
		"for-each-ref": true, "name-rev": true, "branch": true, "tag": true, "stash": true, "remote": true,
	}
)

// gitFetchCommandPlain reports a command made only of plain fetches and plain
// reads, joined by `;`, `&&`, `||`, `|` or a newline. It holds no variable,
// substitution, escape, group, comment, redirect (other than to the null device
// or stderr to stdout), directory change or assignment (other than the two
// GIT_ switches that run nothing).
func gitFetchCommandPlain(command string) bool {
	s := gateFetchNullRE.ReplaceAllString(gateFetchNullRE.ReplaceAllString(command, "$1$2"), "$1$2")
	s = gateRevisionBraceRE.ReplaceAllString(s, "@")
	if strings.ContainsAny(s, "`$\\") {
		return false
	}
	masked := maskQuoted(s)
	masked = strings.NewReplacer("&&", " ;", "||", " ;", "|", ";", "\n", ";", "\r", " ").Replace(masked)
	if strings.ContainsAny(masked, "&()<>{}#") {
		return false
	}
	start := 0
	for i := 0; i <= len(masked); i++ {
		if i < len(masked) && masked[i] != ';' {
			continue
		}
		// The replacements above keep every offset.
		if !gitFetchSegmentPlain(strings.Trim(s[start:i], " \t\r\n&|;"), masked[start:i]) {
			return false
		}
		start = i + 1
	}
	return true
}

func gitFetchSegmentPlain(raw, masked string) bool {
	f := strings.Fields(raw)
	for len(f) > 0 && gateFetchPrefixRE.MatchString(f[0]) {
		f = f[1:]
	}
	if len(f) > 0 && f[0] == "rtk" {
		f = f[1:]
		if len(f) > 0 && f[0] == "proxy" {
			f = f[1:]
		}
	}
	if len(f) > 1 && f[0] == "timeout" && gateDurationRE.MatchString(f[1]) {
		f = f[2:]
	}
	switch {
	case len(f) == 0:
		return raw == ""
	case gateFetchReadHeads[strings.ToLower(f[0])]:
		return true
	case f[0] != "git":
		return false
	}
	f = f[1:]
	if len(f) > 0 && f[0] == "--no-pager" {
		f = f[1:]
	}
	if len(f) == 0 {
		return false
	}
	if f[0] == "fetch" {
		return gitFetchIsPlain(f[1:])
	}
	return gateFetchReadSubs[f[0]] && !gitWrites(f, masked)
}

func gitWrites(args []string, masked string) bool {
	g := parseGitArgs(args)
	if g.unknown {
		return true
	}
	sub, rest := g.sub, g.rest
	switch {
	case sub == "":
		return false
	case sub == "fetch":
		// A fetch takes no global option: `len(args)` counts any.
		return len(args) != len(rest)+1 || !gitFetchIsPlain(rest)
	case gateGitTransportSubs[sub] || strings.HasPrefix(sub, "remote-"):
		return true
	case gateGitWriteSubs[sub]:
		return true
	case sub == "stash":
		if len(rest) > 0 && (rest[0] == "show" || rest[0] == "list") {
			return gitWritesOutput(rest)
		}
		return true
	case sub == "tag":
		for _, r := range rest {
			if r == "-l" || r == "--list" || strings.HasPrefix(r, "-n") || r == "--contains" || r == "--points-at" {
				return false
			}
		}
		for _, r := range rest {
			switch r {
			case "-d", "-a", "-f", "-s", "-m", "-F", "--delete", "--force", "--annotate", "--sign":
				return true
			}
		}
		return len(operands(rest)) > 0
	case sub == "branch":
		listing := false
		for _, r := range rest {
			if gitBranchWriteFlag(r) {
				return true
			}
			if gateGitBranchListFlags[r] {
				listing = true
			}
		}
		return !listing && len(operands(rest)) > 0
	case sub == "config":
		for _, r := range rest {
			switch r {
			case "--unset", "--unset-all", "--add", "--replace-all", "--edit", "-e", "--rename-section", "--remove-section":
				return true
			}
		}
		return len(operands(rest)) >= 2
	case sub == "grep":
		return gateGitGrepPagerRE.MatchString(masked)
	case sub == "ls-remote":
		return gitHasArg(rest, gateGitUploadPackRE)
	}
	if subs, ok := gateGitSubSubWrites[sub]; ok && len(operands(rest)) > 0 {
		return subs[strings.ToLower(operands(rest)[0])]
	}
	return gitWritesOutput(rest)
}

// gitHasArg matches re against each argument, read without the quotes and
// backslashes bash removes.
func gitHasArg(args []string, re *regexp.Regexp) bool {
	for _, a := range args {
		if re.MatchString(strings.ReplaceAll(gateDequote(a), `\`, "")) {
			return true
		}
	}
	return false
}

// gitWritesOutput reports `--output=<file>`, `-o <file>` or `-o=<file>`.
func gitWritesOutput(args []string) bool {
	for i, a := range args {
		if w := gateDequote(a); strings.HasPrefix(w, "-o=") || (w == "-o" && i+1 < len(args)) {
			return true
		}
	}
	return gitHasArg(args, gateGitOutputRE)
}

// gitBranchWriteFlag reports a `git branch` flag that changes a branch or the
// config: a long one also cut short or with `=value`, a short one also inside
// a cluster such as `-qd`.
func gitBranchWriteFlag(flag string) bool {
	name, _, _ := strings.Cut(gateDequote(flag), "=")
	if gateGitBranchWriteFlags[name] {
		return true
	}
	if !strings.HasPrefix(name, "--") {
		return strings.HasPrefix(name, "-") && strings.ContainsAny(name, "dDmMcCfu")
	}
	for full := range gateGitBranchWriteFlags {
		if len(name) >= 4 && strings.HasPrefix(full, name) {
			return true
		}
	}
	return false
}

func pkgWrites(head string, args []string) bool {
	ops := operands(args)
	if len(ops) == 0 {
		return head == "yarn"
	}
	if head == "yarn" && !gatePkgVerbs[strings.ToLower(ops[0])] {
		switch strings.ToLower(ops[0]) {
		case "list", "info", "why", "outdated", "config", "workspaces", "version":
			return false
		}
		return true
	}
	return gatePkgVerbs[strings.ToLower(ops[0])]
}

func toolWrites(head string, verbs map[string]bool, args []string) bool {
	ops := operands(args)
	if len(ops) == 0 {
		return false
	}
	verb := strings.ToLower(ops[0])
	if head == "go" && verb == "mod" {
		return len(ops) > 1 && ops[1] != "graph" && ops[1] != "why" && ops[1] != "verify"
	}
	return verbs[verb]
}

// gateCurlWriteLongRE matches the curl long options that send a body or write a
// file: data, form, upload, output, header and cookie dumps, traces, a saved
// libcurl program, and the hsts and alt-svc caches.
var gateCurlWriteLongRE = regexp.MustCompile(`^--(?:data|form|upload-file|output|json|remote-name|dump-header|cookie-jar|trace|stderr|libcurl|hsts|alt-svc)`)

func curlWrites(args []string) bool {
	for i, a := range args {
		switch {
		case a == "-X" || strings.EqualFold(a, "--request"):
			if i+1 < len(args) && gateCurlWriteVerbRE.MatchString(args[i+1]) {
				return true
			}
		case strings.HasPrefix(a, "-X") && len(a) > 2 && gateCurlWriteVerbRE.MatchString(a[2:]):
			return true
		case strings.HasPrefix(a, "--") && gateCurlWriteLongRE.MatchString(a):
			return true
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "dDFToOc"):
			return true
		}
	}
	return false
}

// gateRestWriteParams are the Invoke-RestMethod and Invoke-WebRequest
// parameters that send a body, write a file or name the verb. PowerShell takes
// any unambiguous prefix, so each entry is the shortest prefix to deny.
var gateRestWriteParams = []struct {
	full   string
	minLen int
}{{"body", 1}, {"form", 2}, {"infile", 2}, {"outfile", 3}, {"method", 1}, {"custommethod", 2}}

// restWrites reports a PowerShell web call that sends a body, writes a file or
// uses a write verb. A parameter is matched by prefix (-OutF, -Meth) and its
// value may follow a colon (-Method:Post).
func restWrites(args []string) bool {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			continue
		}
		name, value, hasValue := strings.Cut(strings.ToLower(a[1:]), ":")
		for _, p := range gateRestWriteParams {
			if len(name) < p.minLen || !strings.HasPrefix(p.full, name) {
				continue
			}
			if p.full != "method" && p.full != "custommethod" {
				return true
			}
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
			}
			if gateCurlWriteVerbRE.MatchString(strings.Trim(value, "\"'")) {
				return true
			}
		}
	}
	return false
}

// browserWrites reports an agent-browser verb other than the read verbs. A
// verb that clicks, types or navigates drives the page.
func browserWrites(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if gateBrowserValueFlags[a] {
				i++
			}
			continue
		}
		verb := strings.ToLower(a)
		if gateBrowserReadVerbs[verb] {
			return false
		}
		if verb == "session" {
			return !(i+1 < len(args) && strings.EqualFold(args[i+1], "list"))
		}
		return true
	}
	return false
}

func ghWrites(args []string) bool {
	ops := operands(args)
	if len(ops) == 0 {
		return false
	}
	if ops[0] == "api" {
		for _, a := range args {
			switch strings.ToLower(a) {
			case "-x", "--method", "-f", "--field", "--raw-field", "--input":
				return true
			}
		}
		return false
	}
	if ops[0] == "auth" {
		return len(ops) < 2 || ops[1] != "status"
	}
	if len(ops) >= 2 {
		switch ops[0] {
		case "pr", "issue", "release", "repo", "run", "workflow":
			return gateGhWriteVerbs[ops[1]]
		}
	}
	return false
}

// gateRunnerValueFlags lists, per runner head, the options that take their
// value as the next word.
var gateRunnerValueFlags = map[string]map[string]bool{
	"xargs": {
		"-I": true, "-n": true, "-P": true, "-d": true, "-L": true, "-s": true, "-E": true, "-a": true,
		"--max-args": true, "--max-procs": true, "--delimiter": true, "--max-lines": true, "--max-chars": true,
		"--arg-file": true, "--process-slot-var": true,
	},
	"nice":    {"-n": true, "--adjustment": true},
	"ionice":  {"-c": true, "-n": true, "-p": true, "-P": true, "-u": true, "--class": true, "--classdata": true},
	"timeout": {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"watch":   {"-n": true, "--interval": true},
	"exec":    {"-a": true},
}

// peelRunner returns the command a runner head hands its arguments to.
func peelRunner(head string, args []string) []string {
	valueFlags := gateRunnerValueFlags[head]
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if valueFlags[args[i]] {
			i++
		}
		i++
	}
	if head == "timeout" && i < len(args) {
		i++
	}
	if i > len(args) {
		return nil
	}
	return args[i:]
}
