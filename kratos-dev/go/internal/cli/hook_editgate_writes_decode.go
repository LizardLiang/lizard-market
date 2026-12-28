package cli

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The git rules of the plan-mode gate compare words as bash hands them to git:
// gateLexShell joins line continuations, drops comments and here-document
// bodies, and removes quotes and escapes, once, for every command it finds,
// nested ones included. A comparison on the raw text let each new spelling of a
// word through (2026-12-28 reviews).

// gateWord is one decoded word of a command.
type gateWord struct {
	// text is the word after quote removal; an expansion stays as written.
	text string
	raw  string
	// expands: bash replaces part of the word at run time (a variable, a
	// substitution, a brace expansion). glob: it holds an unquoted `*?[`.
	expands, glob bool
}

// gateSimple is one simple command: its words, its redirects (operator and
// target joined) and the operator that ended it.
type gateSimple struct {
	words  []gateWord
	redirs []string
	sep    string
}

// gateLex is the reading of one command.
type gateLex struct {
	s    string
	cmds []gateSimple
	// comments are the spans a comment covers; joins the offsets of the
	// backslash of each line continuation.
	comments [][2]int
	joins    []int
	// nested: the command holds a group, a substitution, arithmetic or a
	// here-document. overflow: it is too deep to read.
	nested, overflow bool
	// unreadable: an escape the gate cannot decode.
	unreadable      bool
	depth, heredocs int
	pending         []gateHeredocOpen
}

type gateHeredocOpen struct {
	delim        string
	dash, quoted bool
}

const (
	gateMaxLexDepth   = 100
	gateMaxHeredocs   = 64
	gateMaxArithmetic = 4096
)

func gateLexShell(command string) *gateLex {
	l := &gateLex{s: command}
	l.code(0, 0)
	return l
}

// normalized is the command with each comment blanked and each continuation
// joined.
func (l *gateLex) normalized() string {
	b := []byte(l.s)
	for _, c := range l.comments {
		for i := c[0]; i < c[1]; i++ {
			b[i] = ' '
		}
	}
	drop := map[int]bool{}
	for _, j := range l.joins {
		drop[j], drop[j+1] = true, true
	}
	out := make([]byte, 0, len(b))
	for i, c := range b {
		if !drop[i] {
			out = append(out, c)
		}
	}
	return string(out)
}

// code reads commands from i up to closer: 0 for the end of the text, ')' or a
// backtick for a substitution. It returns the offset after the closer.
func (l *gateLex) code(i int, closer byte) int {
	if l.depth++; l.depth > gateMaxLexDepth {
		l.overflow = true
		l.depth--
		return len(l.s)
	}
	defer func() { l.depth-- }()

	var cur gateSimple
	end := func(sep string) {
		if len(cur.words) > 0 || len(cur.redirs) > 0 {
			cur.sep = sep
			l.cmds = append(l.cmds, cur)
		}
		cur = gateSimple{}
	}
	groups := 0
	for i < len(l.s) {
		c := l.s[i]
		next := byte(0)
		if i+1 < len(l.s) {
			next = l.s[i+1]
		}
		switch {
		case c == '\\' && next == '\n':
			l.joins = append(l.joins, i)
			i += 2
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '#':
			j := i
			for j < len(l.s) && l.s[j] != '\n' && !(closer == '`' && l.s[j] == '`') {
				j++
			}
			l.comments = append(l.comments, [2]int{i, j})
			i = j
		case c == '\n':
			end("\n")
			i = l.heredocBodies(i + 1)
		case c == ';':
			end(";")
			i++
		case c == '&' && next != '>':
			if next == '&' {
				end("&&")
				i += 2
			} else {
				end("&")
				i++
			}
		case c == '|':
			switch next {
			case '|':
				end("||")
				i += 2
			case '&':
				end("|")
				i += 2
			default:
				end("|")
				i++
			}
		case c == '(':
			l.nested = true
			if next == '(' && len(cur.words) == 0 {
				if j := l.arithmetic(i + 2); j >= 0 {
					i = j
					continue
				}
			}
			end("(")
			groups++
			i++
		case c == ')':
			end(")")
			i++
			if groups > 0 {
				groups--
			} else if closer == ')' {
				return i
			}
		case c == '`' && closer == '`':
			end("")
			return i + 1
		case (c == '<' || c == '>' || c == '&') && !((c == '<' || c == '>') && next == '('):
			i = l.redirect(i, closer, &cur)
		default:
			w, j := l.word(i, closer)
			if j <= i {
				j = i + 1
			}
			// `2>` names a file descriptor: the digit is not a word.
			if j < len(l.s) && (l.s[j] == '<' || l.s[j] == '>') && w.raw != "" && strings.Trim(w.raw, "0123456789") == "" {
				before := len(cur.redirs)
				j = l.redirect(j, closer, &cur)
				if len(cur.redirs) > before {
					cur.redirs[before] = w.raw + cur.redirs[before]
				}
			} else {
				cur.words = append(cur.words, w)
			}
			i = j
		}
	}
	end("")
	return len(l.s)
}

// redirect reads a redirect operator at i and its target.
func (l *gateLex) redirect(i int, closer byte, cur *gateSimple) int {
	op := ""
	for _, o := range []string{"&>>", "<<<", "<<-", "&>", "<<", "<>", "<&", ">>", ">&", ">|", "<", ">"} {
		if strings.HasPrefix(l.s[i:], o) {
			op = o
			break
		}
	}
	i += len(op)
	for i < len(l.s) && (l.s[i] == ' ' || l.s[i] == '\t') {
		i++
	}
	var target gateWord
	if i < len(l.s) && (!strings.ContainsRune(";&|<>()\n\r#", rune(l.s[i])) || strings.HasPrefix(l.s[i:], "<(") || strings.HasPrefix(l.s[i:], ">(")) && !(closer == '`' && l.s[i] == '`') {
		var j int
		target, j = l.word(i, closer)
		i = max(j, i+1)
	}
	cur.redirs = append(cur.redirs, op+target.text)
	if op == "<<" || op == "<<-" {
		l.nested = true
		if l.heredocs++; l.heredocs > gateMaxHeredocs {
			l.overflow = true
		} else if target.text != "" {
			l.pending = append(l.pending, gateHeredocOpen{delim: target.text, dash: op == "<<-", quoted: target.text != target.raw})
		}
	}
	return i
}

// heredocBodies skips the bodies of the pending here-documents. A body with an
// unquoted delimiter still runs its substitutions. A delimiter that never
// appears leaves the lines to be read as commands, the stricter reading.
func (l *gateLex) heredocBodies(i int) int {
	pending := l.pending
	l.pending = nil
	for _, h := range pending {
		start := i
		for j := i; j < len(l.s); {
			eol := strings.IndexByte(l.s[j:], '\n')
			if eol < 0 {
				eol = len(l.s) - j
			}
			line := strings.TrimRight(l.s[j:j+eol], "\r")
			if h.dash {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				if !h.quoted {
					l.substitutions(start, j)
				}
				i = min(j+eol+1, len(l.s))
				break
			}
			j += eol + 1
		}
	}
	return i
}

// substitutions reads the commands that a text bash expands would run.
func (l *gateLex) substitutions(i, end int) {
	for i < end {
		switch {
		case l.s[i] == '\\':
			i += 2
		case l.s[i] == '`':
			i = l.code(i+1, '`')
		case strings.HasPrefix(l.s[i:], "$(("):
			if j := l.arithmetic(i + 3); j >= 0 {
				i = j
				continue
			}
			i = l.code(i+2, ')')
		case strings.HasPrefix(l.s[i:], "$("):
			i = l.code(i+2, ')')
		default:
			i++
		}
	}
}

// arithmetic reads `((…))` from just inside the parentheses, where `<<` is a
// shift and not a here-document. It returns -1 when the text is not arithmetic.
func (l *gateLex) arithmetic(i int) int {
	depth := 0
	for j := i; j < len(l.s) && j < i+gateMaxArithmetic; j++ {
		switch l.s[j] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
				continue
			}
			if j+1 >= len(l.s) || l.s[j+1] != ')' {
				return -1
			}
			l.nested = true
			for k := i; k < j; k++ {
				if l.s[k] == '`' {
					k = l.code(k+1, '`') - 1
				} else if strings.HasPrefix(l.s[k:], "$(") && !strings.HasPrefix(l.s[k:], "$((") {
					k = l.code(k+2, ')') - 1
				}
			}
			return j + 2
		}
	}
	return -1
}

// closes reports whether a quote q has a partner at or after i. An unmatched
// quote is read as a literal, so the text after it stays readable.
func (l *gateLex) closes(i int, q byte, escapes bool) bool {
	for ; i < len(l.s); i++ {
		if escapes && l.s[i] == '\\' {
			i++
		} else if l.s[i] == q {
			return true
		}
	}
	return false
}

// word reads one word at i.
func (l *gateLex) word(i int, closer byte) (gateWord, int) {
	var w gateWord
	var b strings.Builder
	start := i
	braceOpen, braceList := false, false
	for i < len(l.s) {
		c := l.s[i]
		next := byte(0)
		if i+1 < len(l.s) {
			next = l.s[i+1]
		}
		if c == '(' && next != 0 && i == start+1 && (l.s[start] == '<' || l.s[start] == '>') {
			// Process substitution.
			i = l.code(i+1, ')')
			b.WriteString(l.s[start+1 : i])
			w.expands, l.nested = true, true
			continue
		}
		if (c == '<' || c == '>') && i == start && next == '(' {
			b.WriteByte(c)
			i++
			continue
		}
		if strings.IndexByte(" \t\r\n;&|<>()", c) >= 0 || (c == '`' && closer == '`') {
			break
		}
		switch c {
		case '\\':
			switch {
			case next == '\n':
				l.joins = append(l.joins, i)
				i += 2
			case next == 0:
				i++
			default:
				b.WriteByte(next)
				i += 2
			}
		case '\'':
			end := strings.IndexByte(l.s[i+1:], '\'')
			if end < 0 {
				b.WriteByte(c)
				i++
				continue
			}
			b.WriteString(l.s[i+1 : i+1+end])
			i += end + 2
		case '"':
			if !l.closes(i+1, '"', true) {
				b.WriteByte(c)
				i++
				continue
			}
			i = l.double(i+1, &w, &b)
		case '$':
			i = l.dollar(i, &w, &b)
		case '`':
			end := l.code(i+1, '`')
			b.WriteString(l.s[i:end])
			i = end
			w.expands, l.nested = true, true
		default:
			switch c {
			case '*', '?', '[':
				w.glob = true
			case '{':
				braceOpen = true
			case ',':
				braceList = braceList || braceOpen
			case '.':
				braceList = braceList || (braceOpen && next == '.')
			case '}':
				w.expands = w.expands || braceList
			}
			b.WriteByte(c)
			i++
		}
	}
	w.text, w.raw = b.String(), l.s[start:min(i, len(l.s))]
	return w, i
}

// double reads a double-quoted span from just after its opening quote.
func (l *gateLex) double(i int, w *gateWord, b *strings.Builder) int {
	for i < len(l.s) {
		c := l.s[i]
		next := byte(0)
		if i+1 < len(l.s) {
			next = l.s[i+1]
		}
		switch {
		case c == '"':
			return i + 1
		case c == '\\' && next == '\n':
			l.joins = append(l.joins, i)
			i += 2
		case c == '\\' && next != 0 && strings.IndexByte("$`\"\\", next) >= 0:
			b.WriteByte(next)
			i += 2
		case c == '$' && next != '\'' && next != '"':
			i = l.dollar(i, w, b)
		case c == '`':
			end := l.code(i+1, '`')
			b.WriteString(l.s[i:end])
			i = end
			w.expands, l.nested = true, true
		default:
			b.WriteByte(c)
			i++
		}
	}
	return i
}

// dollar reads what starts with `$` at i.
func (l *gateLex) dollar(i int, w *gateWord, b *strings.Builder) int {
	rest := l.s[i+1:]
	keep := func(end int) int {
		end = min(end, len(l.s))
		b.WriteString(l.s[i:end])
		w.expands = true
		return end
	}
	switch {
	case strings.HasPrefix(rest, "'"):
		if l.closes(i+2, '\'', true) {
			return l.ansi(i+2, b)
		}
	case strings.HasPrefix(rest, `"`):
		if l.closes(i+2, '"', true) {
			return l.double(i+2, w, b)
		}
	case strings.HasPrefix(rest, "(("):
		if j := l.arithmetic(i + 3); j >= 0 {
			return keep(j)
		}
		l.nested = true
		return keep(l.code(i+2, ')'))
	case strings.HasPrefix(rest, "("):
		l.nested = true
		return keep(l.code(i+2, ')'))
	case strings.HasPrefix(rest, "{"):
		depth := 0
		for j := i + 1; j < len(l.s); j++ {
			switch {
			case l.s[j] == '\\':
				j++
			case l.s[j] == '{':
				depth++
			case l.s[j] == '}':
				if depth--; depth == 0 {
					return keep(j + 1)
				}
			case l.s[j] == '`':
				l.nested = true
				j = l.code(j+1, '`') - 1
			case strings.HasPrefix(l.s[j:], "$("):
				l.nested = true
				j = l.code(j+2, ')') - 1
			}
		}
		return keep(len(l.s))
	case strings.HasPrefix(rest, "?"):
		// The exit status is a number: it cannot spell a flag or a program.
		b.WriteString("$?")
		return i + 2
	case rest != "" && (rest[0] == '_' || isASCIILetter(rest[0])):
		j := i + 2
		for j < len(l.s) && (l.s[j] == '_' || isASCIILetter(l.s[j]) || (l.s[j] >= '0' && l.s[j] <= '9')) {
			j++
		}
		return keep(j)
	case rest != "" && strings.IndexByte("@*#!$-0123456789", rest[0]) >= 0:
		return keep(i + 2)
	}
	b.WriteByte('$')
	return i + 1
}

func isASCIILetter(c byte) bool { return (c|0x20) >= 'a' && (c|0x20) <= 'z' }

var gateANSIEscapes = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', 'a': 7, 'b': 8, 'e': 27, 'E': 27, 'f': 12, 'v': 11, '\\': '\\', '\'': '\'', '"': '"', '?': '?'}

var gateANSINumberRE = regexp.MustCompile(`^(?:x[0-9A-Fa-f]{1,2}|u[0-9A-Fa-f]{1,4}|U[0-9A-Fa-f]{1,8}|[0-7]{1,3})`)

// ansi reads a `$'…'` span from just after its opening quote. A NUL ends the
// string in bash, so the rest of the span is dropped. `\c…` and `\x{…}` are not
// decoded here and make the command unreadable.
func (l *gateLex) ansi(i int, b *strings.Builder) int {
	ended := false
	write := func(s string) {
		if !ended {
			b.WriteString(s)
		}
	}
	for i < len(l.s) {
		c := l.s[i]
		if c == '\'' {
			return i + 1
		}
		if c != '\\' || i+1 >= len(l.s) {
			write(l.s[i : i+1])
			i++
			continue
		}
		if l.s[i+1] == 'c' || strings.HasPrefix(l.s[i+1:], "x{") {
			l.unreadable = true
		}
		if m := gateANSINumberRE.FindString(l.s[i+1 : min(i+10, len(l.s))]); m != "" {
			digits, base := m, 8
			if m[0] == 'x' || m[0] == 'u' || m[0] == 'U' {
				digits, base = m[1:], 16
			}
			n, _ := strconv.ParseUint(digits, base, 32)
			wide := m[0] == 'u' || m[0] == 'U'
			switch {
			case (wide && n == 0) || (!wide && byte(n) == 0):
				ended = true
			case wide:
				write(string(utf8.AppendRune(nil, rune(n))))
			default:
				write(string([]byte{byte(n)}))
			}
			i += 1 + len(m)
			continue
		}
		if e, ok := gateANSIEscapes[l.s[i+1]]; ok {
			write(string([]byte{e}))
		} else {
			write(l.s[i : i+2])
		}
		i += 2
	}
	return i
}

// gatePSReading rewrites PowerShell's escape, the backtick: before a line break
// it continues the line, elsewhere it is dropped. The gate does not know which
// shell runs a command, so a command with a backtick is judged both ways.
var gatePSReading = strings.NewReplacer("`\r\n", " ", "`\n", " ", "`\"", "", "`'", "", "`", "")

// gateGitDenies judges every git command in the text on its decoded words. A
// command that contacts a remote runs what the repository's config and the
// environment name, so it also has to fit gitRemoteCommandPlain.
func gateGitDenies(command string) bool {
	readings := []string{command}
	if strings.Contains(command, "`") {
		readings = append(readings, gatePSReading.Replace(command))
	}
	contacts := false
	for _, r := range readings {
		l := gateLexShell(r)
		if l.overflow || l.unreadable {
			return true
		}
		vars := gateLoopVars(l.cmds)
		// Each name is one scan of the text, so many loops leave all unresolved.
		if len(vars) > gateMaxLoopVars {
			vars = nil
		}
		for name := range vars {
			if gateAssignsInPlace(r, name) {
				delete(vars, name)
			}
		}
		for _, c := range l.cmds {
			write, remote := gitJudgeCommand(c.words, vars)
			if write {
				return true
			}
			contacts = contacts || remote
		}
	}
	return contacts && !gitRemoteCommandPlain(command)
}

// gateLoopVars returns the values of each loop variable that only one `for`
// over literal words binds.
func gateLoopVars(cmds []gateSimple) map[string][]string {
	vars := map[string][]string{}
	loops := map[string]int{}
	for _, c := range cmds {
		w := c.words
		for len(w) > 0 && w[0].text == "do" {
			w = w[1:]
		}
		if len(w) < 3 || w[0].text != "for" || w[2].text != "in" {
			continue
		}
		name := w[1].text
		loops[name]++
		var values []string
		for _, v := range w[3:] {
			// bash splits and globs an unquoted reference, so only a plain
			// word stands for itself.
			if v.expands || !gateLoopValueRE.MatchString(v.text) {
				values = nil
				break
			}
			values = append(values, v.text)
		}
		vars[name] = values
	}
	for _, c := range cmds {
		if gateMayRebind(c.words) {
			return nil
		}
	}
	// A name that also stands as a word of its own (`read s`, `s=x`) may be
	// bound again.
	mentions := map[string]int{}
	for _, c := range cmds {
		for _, w := range c.words {
			name, _, _ := strings.Cut(w.text, "=")
			name, _, _ = strings.Cut(name, "[")
			mentions[strings.TrimSuffix(name, "+")]++
		}
	}
	for name := range vars {
		if loops[name] != 1 || mentions[name] != 1 || len(vars[name]) == 0 {
			delete(vars, name)
		}
	}
	return vars
}

var (
	gateLoopValueRE = regexp.MustCompile(`^[A-Za-z0-9_./=-]+$`)
	// gateRebinders are the builtins that can assign a variable.
	gateRebinders = map[string]bool{
		"read": true, "declare": true, "typeset": true, "local": true, "export": true, "readonly": true, "mapfile": true,
		"readarray": true, "getopts": true, "let": true, "eval": true, "source": true, ".": true, "unset": true,
	}
)

// gateAssignsInPlace reports an expansion that can assign name: `${name=…}`,
// `${name:=…}` or arithmetic that mentions it.
func gateAssignsInPlace(command, name string) bool {
	n := regexp.QuoteMeta(name)
	return regexp.MustCompile(`\$\{` + n + `(?:\[[^\]]*\])?:?=|\(\((?:[^)\n]|\)[^)\n])*\b` + n + `\b`).MatchString(command)
}

// gateMayRebind reports a command that can bind a variable the gate cannot
// name: an assigning builtin, `printf -v`, or a program that is itself built at
// run time.
func gateMayRebind(words []gateWord) bool {
	pos := gateCommandPosition(words)
	if pos >= len(words) {
		return false
	}
	w := words[pos]
	if w.expands && !strings.HasPrefix(w.text, "$(") {
		return true
	}
	if w.text == "printf" {
		return slices.ContainsFunc(words[pos+1:], func(a gateWord) bool { return strings.HasPrefix(a.text, "-v") })
	}
	return gateRebinders[w.text]
}

// gateMaxExpansions and gateMaxExpandedWords cap the readings of one command's
// loop variables.
const (
	gateMaxExpansions    = 64
	gateMaxExpandedWords = 256
	gateMaxLoopVars      = 8
)

// gateExpandWords returns each reading of words with the loop variables put in.
func gateExpandWords(words []gateWord, vars map[string][]string) [][]gateWord {
	out := [][]gateWord{words}
	if len(vars) == 0 || len(words) > gateMaxExpandedWords {
		return out
	}
	for i, w := range words {
		name, ok := strings.CutPrefix(w.text, "$")
		if !ok || !w.expands {
			continue
		}
		values := vars[strings.TrimSuffix(strings.TrimPrefix(name, "{"), "}")]
		if len(values) == 0 || len(out)*len(values) > gateMaxExpansions {
			continue
		}
		var next [][]gateWord
		for _, reading := range out {
			for _, v := range values {
				r := slices.Clone(reading)
				r[i] = gateWord{text: v, raw: v}
				next = append(next, r)
			}
		}
		out = next
	}
	return out
}

func gateTexts(words []gateWord) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w.text
	}
	return out
}

// gateWordNames returns what a word may run, read decoded and as written (a
// backslash is a path separator on Windows).
func gateWordNames(w gateWord) []string {
	return append(gateProgramNames(w.text), gateProgramNames(w.raw)...)
}

var (
	gateCommandKeywords = map[string]bool{"do": true, "then": true, "else": true, "elif": true, "if": true, "while": true, "until": true, "!": true, "time": true, "{": true, "}": true, "coproc": true}
	// gateCommandRunners run the command that follows their own options.
	gateCommandRunners = map[string]bool{
		"rtk": true, "proxy": true, "command": true, "builtin": true, "exec": true, "env": true, "sudo": true, "doas": true,
		"winpty": true, "nohup": true, "nice": true, "ionice": true, "timeout": true, "stdbuf": true, "setsid": true,
		"xargs": true, "watch": true, "flock": true, "chronic": true, "unbuffer": true, "parallel": true,
	}
	gateMoreRunnerValueFlags = map[string]map[string]bool{"sudo": {"-u": true, "-g": true, "-D": true, "-p": true, "-h": true, "-r": true, "-t": true, "-C": true}, "env": {"-u": true, "-C": true, "--chdir": true, "--unset": true}}
	gateAssignWordRE         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])?\+?=`)
)

// gateCommandPosition returns the index of the word that names the program.
func gateCommandPosition(words []gateWord) int {
	i := 0
	for i < len(words) {
		w := words[i]
		names := gateProgramNames(w.text)
		name := names[0]
		switch {
		case gateAssignWordRE.MatchString(w.raw) || gateCommandKeywords[w.text]:
			i++
		case gateCommandRunners[name]:
			i++
			for i < len(words) && strings.HasPrefix(words[i].text, "-") {
				flag := words[i].text
				if name == "command" && (flag == "-v" || flag == "-V") {
					return len(words)
				}
				if gateRunnerValueFlags[name][flag] || gateMoreRunnerValueFlags[name][flag] {
					i++
				}
				i++
			}
			if name == "timeout" || name == "flock" {
				i++
			}
		default:
			return i
		}
	}
	return len(words)
}

// gateIsLookup reports `command -v` or `-V`, which names programs and runs
// none.
func gateIsLookup(words []gateWord) bool {
	for i := 0; i+1 < len(words); i++ {
		switch words[i].text {
		case "command":
			return words[i+1].text == "-v" || words[i+1].text == "-V"
		case "rtk", "proxy":
		default:
			return false
		}
	}
	return false
}

// gateDashedSubs are the `git-<sub>` programs the gate judges like `git <sub>`:
// git's transport and write subcommands, and the reads with a limit of their
// own. Any other `git-<name>` is a third-party program.
func gateDashedSub(name string) (string, bool) {
	sub, ok := strings.CutPrefix(name, "git-")
	if !ok {
		return "", false
	}
	switch sub {
	case "fetch", "push", "ls-remote", "archive", "remote", "config", "branch", "tag", "stash", "worktree", "submodule", "notes", "reflog", "grep", "difftool", "log", "diff", "show":
		return sub, true
	}
	return sub, gateGitTransportSubs[sub] || gateGitWriteSubs[sub] || strings.HasPrefix(sub, "remote-")
}

// gitWordReaders are the programs whose arguments are data: a `git` among them
// is not run.
var gitWordReaders = map[string]bool{
	"echo": true, "cat": true, "grep": true, "rg": true, "ls": true, "head": true, "tail": true, "wc": true, "which": true,
	"type": true, "man": true, "find": true, "select-string": true, "write-host": true, "write-output": true, "file": true,
	"sed": true, "stat": true, "less": true, "more": true, "bat": true, "sort": true, "uniq": true, "diff": true, "test": true,
	"cd": true, "pushd": true, "tree": true, "du": true, "nl": true, "od": true, "md5sum": true, "sha256sum": true,
	"get-content": true, "gc": true, "get-childitem": true, "gci": true, "dir": true, "test-path": true, "sls": true,
	"[": true, "[[": true, "readlink": true, "realpath": true, "dirname": true, "basename": true, "awk": true, "jq": true,
}

// gateSkipPrefix drops the keywords and the `for NAME do` header (no `in` list,
// no separator) that stand in front of a command.
func gateSkipPrefix(words []gateWord) []gateWord {
	for {
		switch {
		case len(words) > 0 && gateCommandKeywords[words[0].text]:
			words = words[1:]
		case len(words) > 2 && (words[0].text == "for" || words[0].text == "select") && words[2].raw == "do":
			words = words[3:]
		default:
			return words
		}
	}
}

// gitJudgeCommand reports whether one simple command is a git write, and
// whether it can contact a remote.
func gitJudgeCommand(words []gateWord, vars map[string][]string) (write, remote bool) {
	words = gateSkipPrefix(words)
	if len(words) == 0 || words[0].text == "for" || words[0].text == "select" || words[0].text == "case" {
		return false, false // a header holds words, not a command
	}
	pos := gateCommandPosition(words)
	if gateIsLookup(words) {
		return false, false
	}
	texts := gateTexts(words)
	reader, fed := false, false
	for i, w := range words {
		head := !reader
		names := gateWordNames(w)
		// Only the program makes the words after it data: a reader's name can
		// also be a lock file, a host or an option value.
		reader = reader || (i == pos && gitWordReaders[names[0]])
		fed = fed || (head && slices.Contains(names, "xargs"))
		whole := strings.ToLower(w.text)
		// The whole word, not its base name: a `/` in a later part of an
		// expansion must not hide the program that starts it.
		if (w.expands && strings.HasPrefix(whole, "git$")) ||
			(head && w.expands && gateBraceProgramRE.MatchString(whole) && strings.Contains(whole, "git") && (strings.Contains(whole, "fetch") || strings.Contains(whole, "ls-remote"))) {
			remote = true
		}
		git, built, dashed := false, false, ""
		for _, name := range names {
			if sub, ok := gateDashedSub(name); ok && head {
				dashed = sub
			}
			git = git || name == "git"
			built = built || ((w.expands || w.glob) && len(name) > 1 && strings.ContainsAny(name+w.raw, "$*?[{`"))
		}
		if dashed != "" {
			args := append([]string{dashed}, gateTexts(words[i+1:])...)
			g := parseGitArgs(args)
			if dashed == "fetch" || dashed == "push" || gitWrites(args) || gitContactsRemote(g) {
				return true, remote
			}
			return false, remote
		}
		if !git && !(built && head) {
			continue
		}
		for _, rest := range gateExpandWords(words[i+1:], vars) {
			args := texts[i+1:]
			if len(vars) > 0 && len(rest) <= gateMaxExpandedWords {
				args = gateTexts(rest)
			}
			g := parseGitArgs(args)
			if g.unknown {
				if git && (i == pos || wordsHold(args, "fetch")) {
					return true, remote
				}
				remote = remote || (git && head)
				continue
			}
			if g.sub == "" {
				remote = remote || (git && head && fed) // xargs appends the subcommand
				continue
			}
			at := len(rest) - len(g.rest) - 1
			subBuilt := rest[at].expands || rest[at].glob
			contact := gitContactsRemote(g)
			switch {
			case g.sub == "fetch":
				remote = true
			case head && subBuilt && git, built && contact:
				remote = true
			}
			if !git || !head {
				continue
			}
			if contact {
				remote = true
				// xargs appends arguments the gate cannot read, and an option
				// that names another repository runs that repository's config.
				if fed || g.movedRepo {
					return true, remote
				}
			}
			if fed && g.sub == "remote" {
				return true, remote
			}
			if i == pos && g.sub != "fetch" && !subBuilt && gitWrites(args) {
				return true, remote
			}
		}
		if git {
			break // the words after git are its arguments
		}
	}
	return false, remote
}

var (
	gateFetchPrefixRE = regexp.MustCompile(`^(?:GIT_TERMINAL_PROMPT|GIT_OPTIONAL_LOCKS)=[01]$`)
	gateDurationRE    = regexp.MustCompile(`^\d+[smh]?$`)
	gatePlainRedirRE  = regexp.MustCompile(`^(?:2>&1|[12]?>/dev/null)$`)
	// gateFetchReadHeads and gateFetchReadSubs are the programs and git
	// subcommands that may stand beside a command that contacts a remote. The
	// segment walk judges each of them too. sed is left out: its `w` command
	// passes the walk and can write the config the next command runs.
	gateFetchReadHeads = map[string]bool{
		"echo": true, "cat": true, "head": true, "tail": true, "grep": true, "rg": true, "wc": true, "ls": true, "pwd": true,
		"true": true, "cut": true, "tr": true, "sort": true, "uniq": true, "date": true, "stat": true, "jq": true, "awk": true,
		"select-object": true, "select-string": true, "write-host": true, "write-output": true,
	}
	gateFetchReadSubs = map[string]bool{
		"status": true, "log": true, "show": true, "diff": true, "rev-parse": true, "rev-list": true, "merge-base": true,
		"describe": true, "shortlog": true, "blame": true, "ls-files": true, "ls-tree": true, "cat-file": true,
		"for-each-ref": true, "name-rev": true, "branch": true, "tag": true, "stash": true, "remote": true,
		"worktree": true, "grep": true, "config": true, "ls-remote": true,
	}
)

// gitRemoteCommandPlain reports a command made only of plain contacts with a
// remote and plain reads, joined by `;`, `&&`, `||`, `|` or a newline. It holds
// no expansion but `$?`, no substitution, group, here-document, redirect (other than to the
// null device or stderr to stdout), directory change or assignment (other than
// the two GIT_ switches that run nothing).
func gitRemoteCommandPlain(command string) bool {
	l := gateLexShell(command)
	if l.nested || l.overflow {
		return false
	}
	for _, c := range l.cmds {
		if c.sep == "&" || !gitRemoteSegmentPlain(c) {
			return false
		}
	}
	return true
}

func gitRemoteSegmentPlain(c gateSimple) bool {
	for _, r := range c.redirs {
		if !gatePlainRedirRE.MatchString(r) {
			return false
		}
	}
	for _, w := range c.words {
		if w.expands {
			return false
		}
	}
	words := c.words
	for len(words) > 0 && gateFetchPrefixRE.MatchString(words[0].raw) {
		words = words[1:]
	}
	f := gateTexts(words)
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
		return false
	case gateFetchReadHeads[strings.ToLower(f[0])]:
		return true
	case f[0] != "git":
		return false
	}
	args := f[1:]
	g := parseGitArgs(args)
	if g.unknown || !(g.sub == "fetch" || gateFetchReadSubs[g.word]) {
		return false
	}
	// The global options that may stand in front.
	globals := args[:len(args)-len(g.rest)-1]
	for i := 0; i < len(globals); i++ {
		switch globals[i] {
		case "--no-pager", "-P":
		case "-C":
			if g.sub == "fetch" || gitContactsRemote(g) {
				return false
			}
			i++
		default:
			return false
		}
	}
	if g.sub == "fetch" {
		return gitFetchIsPlain(g.rest)
	}
	if gitContactsRemote(g) {
		// A glob that can only expand to a name, never to a flag, is a ref
		// pattern.
		for _, w := range words[len(words)-len(g.rest):] {
			if w.glob && strings.IndexByte("-*?[", w.raw[0]) >= 0 {
				return false
			}
		}
	}
	return !gitWrites(args)
}
