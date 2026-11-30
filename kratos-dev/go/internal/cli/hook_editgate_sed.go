package cli

import (
	"regexp"
	"strings"
)

// sedWord is one shell word of a sed command line with its quotes removed.
// expands is true when the shell would substitute a variable, command or
// backtick inside it.
type sedWord struct {
	text    string
	expands bool
}

// sedPlainVarRE is a variable reference with no command substitution in it.
var sedPlainVarRE = regexp.MustCompile(`\$(?:[A-Za-z_]\w*|\{[A-Za-z_]\w*\})`)

// sedExpandsAt reports a shell expansion that starts at text[i].
func sedExpandsAt(text string, i int) bool {
	if text[i] == '`' {
		return true
	}
	return text[i] == '$' && i+1 < len(text) && (text[i+1] == '(' || gateVarRefRE.MatchString(text[i:i+2]))
}

// sedShellWords splits text into shell words the way a shell does for single
// quotes, double quotes and backslashes. ok is false for an unterminated quote.
func sedShellWords(text string) (words []sedWord, ok bool) {
	var cur strings.Builder
	var w sedWord
	inWord := false
	flush := func() {
		if inWord {
			w.text = cur.String()
			words = append(words, w)
		}
		cur.Reset()
		w = sedWord{}
		inWord = false
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			flush()
		case c == '\'':
			end := strings.IndexByte(text[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			cur.WriteString(text[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case c == '"':
			inWord = true
			i++
			for ; i < len(text) && text[i] != '"'; i++ {
				if text[i] == '\\' && i+1 < len(text) && strings.IndexByte("$`\"\\\n", text[i+1]) >= 0 {
					i++
				} else if sedExpandsAt(text, i) {
					w.expands = true
				}
				cur.WriteByte(text[i])
			}
			if i >= len(text) {
				return nil, false
			}
		case c == '\\' && i+1 < len(text):
			i++
			cur.WriteByte(text[i])
			inWord = true
		default:
			if sedExpandsAt(text, i) {
				w.expands = true
			}
			cur.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return words, true
}

// gateSedLongFlags are the long sed options that read and print only.
var gateSedLongFlags = map[string]bool{
	"--quiet": true, "--silent": true, "--regexp-extended": true, "--null-data": true,
	"--separate": true, "--unbuffered": true, "--posix": true, "--debug": true,
	"--binary": true, "--sandbox": true, "--version": true, "--help": true,
}

// sedReadOnly reports whether the sed command in body only reads and prints.
// It reads the words with their quotes removed, so `-'i'` and `-\i` are the
// flag -i. Two tests run, each on a different part of the command line:
//   - the option test accepts the long options in gateSedLongFlags and the short
//     letters n E r s u z b. It rejects -i and --in-place in any spelling, -f and
//     --file (the script comes from a file), and every other option, including
//     an abbreviated long option;
//   - the script test (sedScriptReadOnly) rejects a script word that holds a
//     command substitution, and any command beyond p d n q = l and s///. A plain
//     variable inside a script is read as the text VAR; its value at run time
//     is not checked.
//
// With varOperand the command must be `sed [flags] <script> "$f"`: one literal
// script word, the variable as the only file, and no -e, so the variable cannot
// become the script.
func sedReadOnly(body string, varOperand bool) bool {
	words, ok := sedShellWords(gateEffectiveSegmentText(body))
	if !ok || len(words) == 0 {
		return false
	}
	var scripts, operands []sedWord
	endOfFlags := false
	for k := 1; k < len(words); k++ {
		w := words[k]
		if endOfFlags || !strings.HasPrefix(w.text, "-") || w.text == "-" {
			operands = append(operands, w)
			continue
		}
		if w.text == "--" {
			endOfFlags = true
			continue
		}
		if strings.HasPrefix(w.text, "--") {
			name, val, hasVal := strings.Cut(w.text, "=")
			switch {
			case name == "--expression" && !varOperand:
				if hasVal {
					scripts = append(scripts, sedWord{val, w.expands})
				} else if k++; k < len(words) {
					scripts = append(scripts, words[k])
				} else {
					return false
				}
			case gateSedLongFlags[w.text]:
			default:
				return false
			}
			continue
		}
		for idx := 1; idx < len(w.text); idx++ {
			c := w.text[idx]
			if c == 'e' && !varOperand {
				if rest := w.text[idx+1:]; rest != "" {
					scripts = append(scripts, sedWord{rest, w.expands})
				} else if k++; k < len(words) {
					scripts = append(scripts, words[k])
				} else {
					return false
				}
				break
			}
			if strings.IndexByte("nErsuzb", c) < 0 {
				return false
			}
		}
	}
	if len(scripts) == 0 {
		if len(operands) == 0 {
			return sedOnlyInfoFlags(words[1:])
		}
		scripts, operands = operands[:1], operands[1:]
	}
	for _, s := range scripts {
		text := s.text
		if s.expands {
			// A plain variable inside a script, `s|^|$f: |`, reads as text; a
			// command substitution, or a variable that is the whole script,
			// does not.
			if text = sedPlainVarRE.ReplaceAllString(text, "VAR"); strings.Contains(text, "`") || strings.Contains(text, "$(") {
				return false
			}
		}
		if !sedScriptReadOnly(text) {
			return false
		}
	}
	return !varOperand || (len(operands) == 1 && operands[0].expands)
}

// sedOnlyInfoFlags reports a command line that holds --version or --help.
func sedOnlyInfoFlags(words []sedWord) bool {
	for _, w := range words {
		if w.text == "--version" || w.text == "--help" {
			return true
		}
	}
	return false
}

// sedScriptReadOnly reports a sed script made only of addresses and the
// commands p d n q = l and s/// whose flags are g p I i or digits.
func sedScriptReadOnly(s string) bool {
	i := 0
	for {
		for i < len(s) && strings.IndexByte(" \t\n;{}", s[i]) >= 0 {
			i++
		}
		if i >= len(s) {
			return true
		}
		start := i
		var ok bool
		if i, ok = sedAddr(s, i); !ok {
			return false
		}
		if i > start && i < len(s) && s[i] == ',' {
			i++
			if i < len(s) && (s[i] == '+' || s[i] == '~') {
				n := sedDigits(s, i+1)
				if n == i+1 {
					return false
				}
				i = n
			} else {
				j, ok := sedAddr(s, i)
				if !ok || j == i {
					return false
				}
				i = j
			}
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '!') {
			i++
		}
		if i >= len(s) {
			return false
		}
		c := s[i]
		i++
		switch c {
		case 'p', 'd', 'n', '=':
		case '{':
			continue
		case 'q', 'l':
			i = sedDigits(s, i)
		case 's':
			if i, ok = sedSubst(s, i); !ok {
				return false
			}
		default:
			return false
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) && strings.IndexByte(";\n}", s[i]) < 0 {
			return false
		}
	}
}

func sedDigits(s string, i int) int {
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

// sedAddr skips one address at s[i:]. It returns i unchanged when none is
// there, and ok false for an unterminated regex or a dangling step.
func sedAddr(s string, i int) (int, bool) {
	if i >= len(s) {
		return i, true
	}
	switch c := s[i]; {
	case c >= '0' && c <= '9':
		j := sedDigits(s, i)
		if j < len(s) && s[j] == '~' {
			k := sedDigits(s, j+1)
			return k, k > j+1
		}
		return j, true
	case c == '$':
		return i + 1, true
	case c == '/' || c == '\\':
		delim := c
		i++
		if c == '\\' {
			if i >= len(s) {
				return i, false
			}
			delim = s[i]
			i++
		}
		for i < len(s) && s[i] != delim {
			if s[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(s) {
			return i, false
		}
		i++
		for i < len(s) && (s[i] == 'I' || s[i] == 'M') {
			i++
		}
		return i, true
	}
	return i, true
}

// sedSubst skips the arguments of an s command at s[i:], the text after the s:
// delimiter, pattern, delimiter, replacement, delimiter, then the flags g p I i
// and digits. A `w` or `e` flag stays unread, so the caller sees a stray
// character and rejects the script.
func sedSubst(s string, i int) (int, bool) {
	if i >= len(s) || s[i] == '\\' || s[i] == '\n' {
		return i, false
	}
	delim := s[i]
	i++
	for part := 0; part < 2; part++ {
		for i < len(s) && s[i] != delim {
			if s[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(s) {
			return i, false
		}
		i++
	}
	for i < len(s) && strings.IndexByte("gpIi0123456789", s[i]) >= 0 {
		i++
	}
	return i, true
}
