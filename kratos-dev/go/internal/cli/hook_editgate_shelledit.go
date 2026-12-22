package cli

import (
	"path"
	"regexp"
	"strings"
)

// Iris shell-edit rule: an inline Iris creates and changes files with Write and
// Edit. A shell command that authors or edits a file is denied, which also
// closes the way around her two-file budget. The list is deliberately narrow —
// builds, tests, git, file moves and reads are her everyday shell — so this
// does not reuse odysseusShellWriteKind, which denies far more.

// No line of this text may open with a stand-down phrase (gateBypassRE).
const irisShellEditDenyReason = "Iris never creates or changes a file through the shell. Use the Edit tool to change an existing file and the Write tool to create a new one. The shell stays fine for reading and running. Do not retry through another shell form. A mechanical change over many files goes to kratos:ares."

var (
	// gateShellAuthorHeads author file content when their output is redirected.
	gateShellAuthorHeads = map[string]bool{"cat": true, "echo": true, "printf": true, "sed": true, "awk": true, "gawk": true, "perl": true}
	// gatePSFileWriters write the file they name.
	gatePSFileWriters = map[string]bool{"set-content": true, "add-content": true, "out-file": true}
	// gatePSWriterValueParams are their parameters that take the next word.
	gatePSWriterValueParams = map[string]bool{
		"-encoding": true, "-value": true, "-width": true, "-inputobject": true, "-stream": true, "-delimiter": true,
		"-erroraction": true, "-ea": true, "-warningaction": true, "-wa": true, "-informationaction": true,
		"-errorvariable": true, "-ev": true, "-warningvariable": true, "-outvariable": true, "-ov": true,
		"-outbuffer": true, "-pipelinevariable": true, "-filter": true, "-include": true, "-exclude": true, "-credential": true,
	}
	// gateServiceVerbs mark `sc` as the Windows service tool, not Set-Content.
	gateServiceVerbs = map[string]bool{
		"query": true, "queryex": true, "qc": true, "start": true, "stop": true, "pause": true, "continue": true,
		"interrogate": true, "control": true, "config": true, "create": true, "delete": true, "description": true,
		"qdescription": true, "failure": true, "qfailure": true, "failureflag": true, "qfailureflag": true,
		"sdshow": true, "sdset": true, "sidtype": true, "qsidtype": true, "privs": true, "qprivs": true,
		"triggerinfo": true, "qtriggerinfo": true, "enumdepend": true, "getdisplayname": true, "getkeyname": true,
		"showsid": true, "lock": true, "querylock": true, "boot": true,
	}
	// gateSubstTargetRE finds a redirect target that runs into a substitution.
	// Flattening would cut it there and leave only the literal prefix.
	gateSubstTargetRE = regexp.MustCompile("(>>?[ \t]*\"?[^\\s;&|<>()\"'`$]+)(\\$\\(|`)")
	// gateCommentRE is the start of a shell comment in quote-masked text.
	gateCommentRE = regexp.MustCompile(`(?:^|\s)#`)
	// gateScriptPipeRE is what follows a here-string that a script reads.
	gateScriptPipeRE = regexp.MustCompile(`(?i)^\s*\|\s*(?:python[\d.]*|py|node|nodejs)\b`)

	gatePSFileCallRE   = regexp.MustCompile(`(?i)\[(?:System\.)?IO\.File\]::(?:WriteAllText|WriteAllLines|AppendAllText)\(`)
	gatePSLiteralArgRE = regexp.MustCompile(`^\s*(?:'([^'$]*)'|"([^"$]*)")`)
	gatePSHereStringRE = regexp.MustCompile(`(?ms)@'[ \t]*\r?\n.*?^'@|@"[ \t]*\r?\n.*?^"@`)
	gateScriptHeadRE   = regexp.MustCompile(`^(?:python[\d.]*w?|py|node|nodejs)$`)
	gateTextReplaceRE  = regexp.MustCompile(`\.replace(?:All)?\(|\bre\.sub\(`)
	gateScriptWriteRE  = regexp.MustCompile(`write_text\(|writeFile(?:Sync)?\(|appendFile(?:Sync)?\(|open\([^\n]*?,\s*(?:mode\s*=\s*)?['"][wa][bt+]*['"]`)
	gateRedirectWordRE = regexp.MustCompile(`^\d*(?:>>?|<<?<?)\|?`)
)

// irisShellEditDetector is the detector; tests replace it to reach the recover.
var irisShellEditDetector = shellEditsFile

// irisShellEdit reports a command that authors or edits a file. A panic fails
// open: a missed edit costs less than an Iris who cannot run anything.
func irisShellEdit(tool, command string) (found bool) {
	defer func() {
		if r := recover(); r != nil {
			debugLog("edit-gate: shell edit detector panic: %v", r)
			found = false
		}
	}()
	return irisShellEditDetector(tool, command)
}

func shellEditsFile(tool, command string) bool {
	if tool == "PowerShell" {
		for _, loc := range gatePSHereStringRE.FindAllStringIndex(command, -1) {
			if gateScriptPipeRE.MatchString(command[loc[1]:]) && scriptRewrites(command[loc[0]:loc[1]]) {
				return true
			}
		}
		command = gatePSHereStringRE.ReplaceAllString(command, "''")
	}
	stripped, docs := splitHeredocs(command)
	for _, d := range docs {
		if scriptRewrites(d.body) && opensScript(d.opener) {
			return true
		}
	}
	if psFileCallWrites(stripped) {
		return true
	}

	// `&>` is one redirect, not a background `&` followed by `>`.
	text := strings.ReplaceAll(stripped, "&>", " >")
	text = gateSubstTargetRE.ReplaceAllString(text, "${1}$${SUB}${2}")
	segs, flatRaw, flatMasked := flattenShellSegments(text)
	// Where each segment starts in text, read before substitution changes it.
	starts := make(map[int]int, len(segs))
	for _, seg := range segs {
		starts[seg.end] = seg.end - len(seg.raw)
	}
	if countAssignmentSegments(segs) <= gateMaxAssignments {
		segs = substituteAssignments(flatRaw, segs)
	}
	prevHead, prevEnd := "", 0
	for _, seg := range segs {
		raw, masked, ok := trimPair(seg.raw, seg.masked)
		if !ok || raw == "" {
			continue
		}
		for {
			loc := gateLeadingKeywordRE.FindStringIndex(raw)
			if loc == nil || loc[1] == 0 {
				break
			}
			raw, masked = raw[loc[1]:], masked[loc[1]:]
		}
		head := gateSegmentHead(raw)
		words := shellEditWords(raw)

		if inPlaceEdit(words, 0) {
			return true
		}
		if gateShellAuthorHeads[head] && redirectsToFile(raw, masked) {
			return true
		}
		if head == "tee" {
			piped := (prevHead == "cat" || prevHead == "echo" || prevHead == "printf") && pipesInto(flatMasked, prevEnd)
			if (piped || strings.Contains(masked, "<<")) && writesDisallowed(operands(words[min(1, len(words)):])) {
				return true
			}
		}
		if psWriterWrites(tool, raw) {
			return true
		}
		if start, known := starts[seg.end]; known && gateScriptHeadRE.MatchString(head) {
			// The segment alone, so a later command's -c is not read as the
			// script. A substitution inside double quotes cuts the segment
			// mid-quote; then the rest of the command is all there is.
			code := text[start:seg.end]
			if _, closed := gateShellWords(code); !closed {
				code = text[start:]
			}
			if script, ok := inlineScript(head, code); ok && scriptRewrites(script) {
				return true
			}
		}
		prevHead, prevEnd = head, seg.end
	}
	return false
}

// shellEditWords splits a segment into the words the program receives, without
// wrappers and redirections.
func shellEditWords(raw string) []string {
	text := gateEffectiveSegmentText(raw)
	words, ok := gateShellWords(text)
	if !ok {
		words = gateSegmentTokens(raw)
	}
	out := words[:0]
	for i := 0; i < len(words); i++ {
		if op := gateRedirectWordRE.FindString(words[i]); op != "" {
			if op == words[i] {
				i++
			}
			continue
		}
		out = append(out, words[i])
	}
	return out
}

// shellEditTargetAllowed reports a write target that is not project content:
// the null device, the scratchpad, or a log, output or pid file.
func shellEditTargetAllowed(t string) bool {
	t = strings.Trim(strings.TrimSpace(t), `"'`)
	if strings.Contains(t, "$") {
		return false
	}
	if gateWriteTargetAllowed(t) {
		return true
	}
	switch strings.ToLower(path.Ext(gateSlashPath(t))) {
	case ".log", ".out", ".pid":
		return true
	}
	return false
}

// writesDisallowed reports a target list with a file that is not allowed.
func writesDisallowed(targets []string) bool {
	for _, t := range targets {
		if !shellEditTargetAllowed(t) {
			return true
		}
	}
	return false
}

// redirectsToFile reports a stdout redirect into a file. stderr plumbing, a
// variable target and a substitution the gate cannot read pass.
func redirectsToFile(raw, masked string) bool {
	if loc := gateCommentRE.FindStringIndex(masked); loc != nil {
		masked = masked[:loc[0]]
	}
	for _, m := range gateRedirectTargetRE.FindAllStringSubmatchIndex(masked, -1) {
		if m[2] < 0 {
			continue
		}
		gt := strings.IndexByte(masked[m[0]:m[1]], '>') + m[0]
		if gt > 0 && masked[gt-1] == '2' && (gt == 1 || masked[gt-2] == ' ' || masked[gt-2] == '\t') {
			continue
		}
		target := strings.Trim(raw[m[2]:m[3]], `"'`)
		if target == "" || strings.Contains(target, "$") || shellEditTargetAllowed(target) {
			continue
		}
		return true
	}
	return false
}

// pipesInto reports a single `|` after the segment that ends at end.
func pipesInto(masked string, end int) bool {
	if end <= 0 || end >= len(masked) {
		return false
	}
	rest := strings.TrimLeft(masked[end:], " \t")
	return strings.HasPrefix(rest, "|") && !strings.HasPrefix(rest, "||")
}

// inPlaceEdit reports sed, perl or gawk editing files where they are, directly
// or behind a runner such as xargs or `find -exec`.
func inPlaceEdit(words []string, depth int) bool {
	if len(words) == 0 || depth > 4 {
		return false
	}
	head := gateSlashPath(strings.ToLower(words[0]))
	head = strings.TrimSuffix(head[strings.LastIndex(head, "/")+1:], ".exe")
	args := words[1:]
	var inPlace bool
	var files []string
	switch head {
	case "sed", "gsed":
		inPlace, files = sedInPlace(args)
	case "perl":
		inPlace, files = perlInPlace(args)
	case "gawk", "awk":
		inPlace, files = awkInPlace(args)
	case "xargs", "nohup", "exec", "timeout", "nice", "ionice", "setsid":
		return inPlaceEdit(peelRunner(head, args), depth+1)
	case "find":
		for i, a := range args {
			if a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir" {
				if inPlaceEdit(args[i+1:], depth+1) {
					return true
				}
			}
		}
		return false
	}
	// No file operand means the names arrive from somewhere the gate cannot see.
	return inPlace && (len(files) == 0 || writesDisallowed(files))
}

func sedInPlace(args []string) (inPlace bool, files []string) {
	hasScript := false
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "" || a == ";" || a == "+":
		case a == "--in-place" || strings.HasPrefix(a, "--in-place="):
			inPlace = true
		case a == "--expression" || a == "--file":
			hasScript = true
			i++
		case strings.HasPrefix(a, "--expression=") || strings.HasPrefix(a, "--file="):
			hasScript = true
		case strings.HasPrefix(a, "--"):
		case len(a) > 1 && a[0] == '-':
		cluster:
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'i':
					inPlace = true
					break cluster
				case 'e', 'f':
					hasScript = true
					if j == len(a)-1 {
						i++
					}
					break cluster
				case 'l':
					if j == len(a)-1 {
						i++
					}
					break cluster
				}
			}
		default:
			rest = append(rest, a)
		}
	}
	if !hasScript && len(rest) > 0 {
		rest = rest[1:]
	}
	return inPlace, rest
}

// perlInPlace reads perl's own switches, which end at the first other word.
func perlInPlace(args []string) (inPlace bool, files []string) {
	hasScript := false
	i := 0
	for ; i < len(args) && len(args[i]) > 1 && args[i][0] == '-' && args[i] != "--"; i++ {
		a := args[i]
		if a[1] == '-' {
			continue
		}
	cluster:
		for j := 1; j < len(a); j++ {
			switch a[j] {
			case 'i':
				inPlace = true
				break cluster
			case 'e', 'E', 'I', 'M', 'm':
				hasScript = hasScript || a[j] == 'e' || a[j] == 'E'
				if j == len(a)-1 {
					i++
				}
				break cluster
			case 'x', 'F', 'C', 'D', 'V', 'd':
				break cluster
			}
		}
	}
	if i < len(args) && args[i] == "--" {
		i++
	}
	if !hasScript {
		i++
	}
	for ; i < len(args); i++ {
		if args[i] != "" && args[i] != ";" && args[i] != "+" {
			files = append(files, args[i])
		}
	}
	return inPlace, files
}

func awkInPlace(args []string) (inPlace bool, files []string) {
	hasProgram := false
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case a == "-iinplace" || a == "--include=inplace":
			inPlace = true
		case (a == "-i" || a == "--include") && next == "inplace":
			inPlace = true
			i++
		case a == "-v" || a == "-F" || a == "-i":
			i++
		case a == "-f" || a == "-e":
			hasProgram = true
			i++
		case strings.HasPrefix(a, "-") || a == "" || a == ";" || a == "+":
		default:
			rest = append(rest, a)
		}
	}
	if !hasProgram && len(rest) > 0 {
		rest = rest[1:]
	}
	return inPlace, rest
}

// psWriterWrites reports Set-Content, Add-Content, Out-File or their aliases
// writing a file that is not allowed. The aliases count in PowerShell only.
func psWriterWrites(tool, raw string) bool {
	words := shellEditWords(strings.ReplaceAll(raw, `\`, "/"))
	if len(words) == 0 {
		return false
	}
	head := strings.ToLower(words[0])
	alias := tool == "PowerShell" && (head == "ac" || (head == "sc" && !(len(words) > 1 && gateServiceVerbs[strings.ToLower(words[1])])))
	if !gatePSFileWriters[head] && !alias {
		return false
	}
	positional := ""
	for i := 1; i < len(words); i++ {
		w := words[i]
		if !strings.HasPrefix(w, "-") {
			if positional == "" {
				positional = w
			}
			continue
		}
		name, value, hasValue := strings.Cut(strings.ToLower(w), ":")
		switch {
		case name == "-path" || name == "-filepath" || name == "-literalpath":
			if !hasValue && i+1 < len(words) {
				value = words[i+1]
			}
			return !shellEditTargetAllowed(value)
		case gatePSWriterValueParams[name] && !hasValue:
			i++
		}
	}
	return !shellEditTargetAllowed(positional)
}

// psFileCallWrites reports a [IO.File] write outside quoted text.
func psFileCallWrites(command string) bool {
	masked := maskQuotedNested(command)
	for _, loc := range gatePSFileCallRE.FindAllStringIndex(masked, -1) {
		m := gatePSLiteralArgRE.FindStringSubmatch(command[loc[1]:])
		if m == nil || !shellEditTargetAllowed(firstNonEmpty(m[1], m[2])) {
			return true
		}
	}
	return false
}

// scriptRewrites reports a script that holds both a text replacement and a file
// write, whatever file it writes. A script with only one of the two passes.
func scriptRewrites(script string) bool {
	return gateTextReplaceRE.MatchString(script) && gateScriptWriteRE.MatchString(script)
}

// opensScript reports a here-document whose opener line runs python or node.
func opensScript(opener string) bool {
	segs, _, _ := flattenShellSegments(opener)
	for _, seg := range segs {
		if gateScriptHeadRE.MatchString(gateSegmentHead(seg.raw)) {
			return true
		}
	}
	return false
}

// inlineScript returns the code a `-c` or `-e` flag carries. command starts at
// the interpreter's own segment.
func inlineScript(head, command string) (string, bool) {
	words, ok := gateShellWords(command)
	if !ok {
		words = strings.Fields(command)
	}
	node := strings.HasPrefix(head, "node")
	for i := 0; i+1 < len(words); i++ {
		w := words[i]
		if len(w) < 2 || w[0] != '-' {
			continue
		}
		last := w[len(w)-1]
		if w == "--eval" || w == "--print" || (w[1] != '-' && ((node && (last == 'e' || last == 'p')) || (!node && last == 'c'))) {
			return words[i+1], true
		}
	}
	return "", false
}
