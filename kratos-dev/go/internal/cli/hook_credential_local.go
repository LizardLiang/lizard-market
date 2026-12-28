package cli

import (
	"regexp"
	"strings"
)

// credentialGuardLocalOnly reports whether a spawned agent's command, which the
// credential guard fired on, is provably a psql call against this machine.
//
// The whole command must fit a short grammar; anything else is refused:
//
//	segment  = "cd" path | reader | psql
//	reader   = head | tail | wc | grep | cat   (reads the psql output)
//	psql     = [VAR=value …] "psql" flags… [dbname [user]] [redirects at the end]
//
// Every psql segment names at least one host, and every host is a loopback
// name. Two looser readings were bypassed in review (2026-12-28): a search for
// a local-looking token passed `ssh prod "mysql -h localhost …"`, a quoted
// remote host next to `root@localhost` in the SQL, `hostaddr=` and host lists;
// a per-segment grammar passed `export PGHOSTADDR=…;` in an earlier segment, a
// redirect swallowed as a flag value, and `\c <remote>` inside -c. So no
// segment is skipped, redirects are read before flags, and -c is checked.
//
// What no command reader can see, and this function accepts: an SSH tunnel or
// port-forward that listens on localhost, PGHOSTADDR or PGSERVICE already
// exported in the environment the tool call starts with, the content of a
// file given to -f or to standard input, and SQL that makes the local server
// itself reach out (dblink, a foreign server, COPY … PROGRAM built from parts).
func credentialGuardLocalOnly(command string) bool {
	// The shared inert-redirect strip is not used here: it reads `>&2word`
	// and a redirect after a newline differently from bash (2026-12-28, third
	// review). Instead: no line break at all, and `&` only as `&&` or in the
	// exact word `2>&1`, which is cut out before the segment split.
	if strings.ContainsAny(command, "\r\n") {
		return false
	}
	trimmed := strings.TrimSpace(localDupStderrRE.ReplaceAllString(command, "$1 $2"))
	if strings.Contains(strings.ReplaceAll(maskQuoted(trimmed), "&&", ""), "&") {
		return false
	}
	psqlSeen := false
	for _, seg := range splitShellSegments(trimmed) {
		raw := strings.TrimSpace(seg.raw)
		if raw == "" {
			continue
		}
		if credentialExtractionHeads[gateSegmentHead(raw)] && credentialSecretKeywordRE.MatchString(raw) {
			return false
		}
		tokens, ok := localPsqlTokens(raw)
		if !ok || len(tokens) == 0 {
			return false
		}
		switch head := tokens[0].text; {
		case head == "cd" && !tokens[0].quoted:
			if len(tokens) != 2 || tokens[1].redirect || strings.HasPrefix(tokens[1].text, "-") {
				return false
			}
		case localReaderHeads[head] && !tokens[0].quoted:
			for _, t := range tokens[1:] {
				if t.redirect {
					return false
				}
			}
		default:
			if !localPsqlSegment(tokens) {
				return false
			}
			psqlSeen = true
		}
	}
	return psqlSeen
}

// localReaderHeads only read their input or the files they are given.
// sort is not one of them: -o writes a file and --compress-program runs one.
var localReaderHeads = map[string]bool{"head": true, "tail": true, "wc": true, "grep": true, "cat": true}

// localDupStderrRE matches the word `2>&1` standing alone: after a blank and
// before a blank, a pipe, a semicolon or the end.
var localDupStderrRE = regexp.MustCompile(`([ \t])2>&1([ \t;|]|$)`)

// localPsqlEnvNames are the only assignments allowed before psql. PGHOST,
// PGHOSTADDR, PGSERVICE, PGOPTIONS and every other name refuse the segment.
var localPsqlEnvNames = map[string]bool{"PGPASSWORD": true, "PGUSER": true, "PGDATABASE": true, "PGPORT": true, "PGCONNECT_TIMEOUT": true, "PGCLIENTENCODING": true}

const (
	localPsqlBoolShort  = "aAbeEHlnqsStwxXz01"
	localPsqlValueShort = "cfdUpvoFRTPL"
)

var (
	localPsqlBoolLong = map[string]bool{
		"--no-psqlrc": true, "--quiet": true, "--tuples-only": true, "--no-align": true, "--echo-all": true,
		"--echo-errors": true, "--echo-queries": true, "--single-transaction": true, "--no-password": true,
		"--expanded": true, "--csv": true, "--html": true, "--list": true, "--no-readline": true,
	}
	localPsqlValueLong = map[string]bool{
		"--command": true, "--file": true, "--username": true, "--port": true, "--set": true, "--variable": true,
		"--output": true, "--field-separator": true, "--record-separator": true, "--table-attr": true,
		"--pset": true, "--log-file": true,
	}
	localPsqlAssignRE = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=`)
	localPsqlPlainRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	// The scheme is lowercase only: libpq reads `POSTGRESQL://…` as a database
	// name and takes the host from the environment.
	localPsqlURIRE = regexp.MustCompile(`^postgres(?:ql)?://(?:[^@/?#,\s]+@)?(?:localhost|127\.0\.0\.1|\[::1\])(?::\d+)?(?:/[^?#\s]*)?$`)
	// localPsqlRedirRE matches an unquoted redirect word; group 1 is the
	// target when it is attached. Here-documents, here-strings, descriptor
	// duplication and process substitution do not match and are refused.
	localPsqlRedirRE = regexp.MustCompile(`^\d?(?:>>?|<)([^<>&(]*)$`)
	// localPsqlMetaRE is the backslash text -c may hold: a describe or list
	// command. `\c` reconnects with this command's password, `\!` runs a
	// program, `\i` and `\o` read and write files.
	localPsqlMetaRE    = regexp.MustCompile(`^\\(?:d[a-zA-Z]*\+?|l\+?|x|conninfo)(?:\s+[A-Za-z0-9_.*"]+)?\s*;?$`)
	localPsqlProgramRE = regexp.MustCompile(`(?i)\bprogram\b`)
)

func isLoopbackHost(h string) bool {
	switch strings.ToLower(h) {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return false
}

// localToken is one shell word. quoted is true when any part of it came from
// quotes; redirect is true when an unquoted part holds a redirect operator.
type localToken struct {
	text     string
	quoted   bool
	redirect bool
	// quoteAt is the length of text when the first quote opened, -1 for none.
	quoteAt int
}

// localPsqlTokens splits one segment into words. ok is false for anything the
// reader cannot take literally: an unbalanced quote; outside single quotes a
// `$`, backtick or backslash; outside any quote a comment, a group, a brace, a
// glob (`*`, `?`, `[`), `~` or `!`.
func localPsqlTokens(s string) (tokens []localToken, ok bool) {
	var cur, bare strings.Builder
	inToken, quoted, quoteAt := false, false, -1
	flush := func() {
		if inToken {
			tokens = append(tokens, localToken{text: cur.String(), quoted: quoted, redirect: strings.ContainsAny(bare.String(), "<>"), quoteAt: quoteAt})
			cur.Reset()
			bare.Reset()
			inToken, quoted, quoteAt = false, false, -1
		}
	}
	open := func() {
		if quoteAt < 0 {
			quoteAt = cur.Len()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			open()
			cur.WriteString(s[i+1 : i+1+end])
			inToken, quoted = true, true
			i += end + 1
		case c == '"':
			end := strings.IndexByte(s[i+1:], '"')
			if end < 0 {
				return nil, false
			}
			body := s[i+1 : i+1+end]
			if strings.ContainsAny(body, "$`\\!") {
				return nil, false
			}
			open()
			cur.WriteString(body)
			inToken, quoted = true, true
			i += end + 1
		case c == ' ' || c == '\t':
			flush()
		case strings.IndexByte("$`\\(){}*?[]~!\r\n", c) >= 0:
			return nil, false
		case c == '#' && !inToken:
			return nil, false
		default:
			cur.WriteByte(c)
			bare.WriteByte(c)
			inToken = true
		}
	}
	flush()
	return tokens, true
}

// localPsqlArgs removes the redirects from a psql word list. They may only
// stand at the end, so a redirect can never be read as a flag's value and
// shift the words after it. ok is false for a redirect anywhere else, a
// redirect word with a quoted part, or a form localPsqlRedirRE refuses.
func localPsqlArgs(tokens []localToken) (args []string, ok bool) {
	end := len(tokens)
	for i, t := range tokens {
		if t.redirect {
			end = i
			break
		}
	}
	for i := end; i < len(tokens); i++ {
		t := tokens[i]
		if !t.redirect || t.quoted {
			return nil, false
		}
		m := localPsqlRedirRE.FindStringSubmatch(t.text)
		if m == nil {
			return nil, false
		}
		target := m[1]
		if target == "" {
			i++
			if i >= len(tokens) || tokens[i].redirect || tokens[i].text == "" {
				return nil, false
			}
			target = tokens[i].text
		}
		// bash opens /dev/tcp/<host>/<port> and /dev/udp/… as sockets.
		if strings.HasPrefix(target, "/dev/") && target != "/dev/null" {
			return nil, false
		}
	}
	for _, t := range tokens[:end] {
		args = append(args, t.text)
	}
	return args, true
}

// localPsqlSegment reports whether one segment is `[VAR=value …] psql …` with
// known flags only, at least one host, and every host a loopback name.
func localPsqlSegment(tokens []localToken) bool {
	i := 0
	for ; i < len(tokens); i++ {
		m := localPsqlAssignRE.FindStringSubmatch(tokens[i].text)
		if m == nil || tokens[i].redirect {
			break
		}
		// A quote in the name part makes the word a command, not an
		// assignment: bash would run a file called `PGPASSWORD=…`.
		if q := tokens[i].quoteAt; q >= 0 && q <= len(m[1]) {
			return false
		}
		if !localPsqlEnvNames[m[1]] {
			return false
		}
	}
	if i >= len(tokens) || tokens[i].text != "psql" || tokens[i].quoted {
		return false
	}
	args, ok := localPsqlArgs(tokens[i+1:])
	if !ok {
		return false
	}
	hosts, positionals, dbnames := 0, 0, 0
	// dbname reads a database name; it may be a URI, which names a host too.
	// One source only (-d, --dbname or the first positional): psql uses the
	// last one, so a loopback URI followed by a plain name would count a host
	// that psql never uses.
	dbname := func(v string) bool {
		if dbnames++; dbnames > 1 {
			return false
		}
		if localPsqlPlainRE.MatchString(v) {
			return true
		}
		if localPsqlURIRE.MatchString(v) {
			hosts++
			return true
		}
		return false
	}
	// value checks the argument of one flag, by its short or long name.
	value := func(flag, v string) bool {
		switch flag {
		case "h", "--host":
			hosts++
			return isLoopbackHost(v)
		case "d", "--dbname":
			return dbname(v)
		case "c", "--command":
			if localPsqlProgramRE.MatchString(v) {
				return false
			}
			return !strings.Contains(v, `\`) || localPsqlMetaRE.MatchString(strings.TrimSpace(v))
		case "o", "--output", "L", "--log-file":
			return !strings.HasPrefix(strings.TrimSpace(v), "|")
		}
		return true
	}
	for k := 0; k < len(args); k++ {
		a := args[k]
		next := func() (string, bool) {
			if k+1 >= len(args) {
				return "", false
			}
			k++
			return args[k], true
		}
		switch {
		case a == "--" || a == "-" || a == "":
			return false
		case strings.HasPrefix(a, "--"):
			name, v, hasValue := strings.Cut(a, "=")
			switch {
			case localPsqlBoolLong[name]:
				if hasValue {
					return false
				}
			case name == "--host" || name == "--dbname" || localPsqlValueLong[name]:
				if !hasValue {
					if v, ok = next(); !ok {
						return false
					}
				}
				if !value(name, v) {
					return false
				}
			default:
				return false
			}
		case strings.HasPrefix(a, "-"):
			cluster := a[1:]
			for n := 0; n < len(cluster); n++ {
				f := cluster[n]
				if strings.IndexByte(localPsqlBoolShort, f) >= 0 {
					continue
				}
				if f != 'h' && strings.IndexByte(localPsqlValueShort, f) < 0 {
					return false
				}
				v := cluster[n+1:]
				if v == "" {
					if v, ok = next(); !ok {
						return false
					}
				}
				if !value(string(f), v) {
					return false
				}
				break
			}
		default:
			positionals++
			if positionals == 1 && !dbname(a) {
				return false
			}
			if positionals == 2 && !localPsqlPlainRE.MatchString(a) {
				return false
			}
			if positionals > 2 {
				return false
			}
		}
	}
	return hosts >= 1
}
