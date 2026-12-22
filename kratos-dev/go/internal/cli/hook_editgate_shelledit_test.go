package cli

import (
	"encoding/json"
	"testing"
)

const shellEditScratch = "C:/Users/u/AppData/Local/Temp/claude/s/1/scratchpad"

func irisShellDecision(t *testing.T, tool, command string, ledger map[string]any) editGateResult {
	t.Helper()
	var input preToolUseInput
	raw := payloadJSON(map[string]any{
		"session_id": "sess-1", "cwd": "C:/repo", "tool_name": tool,
		"tool_input": map[string]any{"command": command},
	})
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatal(err)
	}
	return editGateDecision(input, ledger)
}

func TestIrisShellEditDenied(t *testing.T) {
	cases := []struct{ tool, command string }{
		// in-place editors
		{"Bash", `sed -i 's/a/b/' src/x.go`},
		{"Bash", `sed -i.bak 's/a/b/' src/x.go`},
		{"Bash", `sed -Ei 's/(a)/b/' src/x.go`},
		{"Bash", `sed --in-place 's/a/b/' src/x.go`},
		{"Bash", `sed 's/a/b/' -i src/x.go`},
		{"Bash", `rtk sed -i 's/a/b/' src/x.go`},
		{"Bash", `perl -i -pe 's/a/b/' src/x.go`},
		{"Bash", `perl -pi -e 's/a/b/' src/x.go`},
		{"Bash", `perl -pi.bak -e 's/a/b/' src/x.go`},
		{"Bash", `gawk -i inplace '{gsub(/a/,"b")}1' src/x.go`},
		{"Bash", `for f in *.go; do sed -i 's/a/b/' "$f"; done`},
		{"Bash", `cd src && sed -i 's/a/b/' x.go`},
		{"Bash", `grep -rl a src | xargs sed -i 's/a/b/'`},
		{"Bash", `find . -name '*.go' -exec sed -i 's/a/b/' {} \;`},
		{"Bash", `find . -name '*.go' -exec sed -i 's/a/b/' {} +`},
		{"Bash", `F=src/x.go; sed -i 's/a/b/' $F`},
		{"Bash", `sed -i 's/a/b/' ` + shellEditScratch + `/a.txt src/x.go`},
		// redirects
		{"Bash", "cat > src/x.go <<'EOF'\npackage x\nEOF"},
		{"Bash", "cat <<EOF >> src/x.go\nmore\nEOF"},
		{"Bash", `echo 'a' >> notes.md`},
		{"Bash", `echo x > .claude/feature/a/status.json`},
		{"Bash", `printf '%s\n' a > src/x.go`},
		{"Bash", `sed 's/a/b/' src/x.go > src/y.go`},
		{"Bash", `awk '{print $1}' a.txt > b.txt`},
		{"Bash", `perl -pe 's/a/b/' a > b`},
		{"Bash", `echo a &> src/x.go`},
		{"Bash", `F=src/x.go; echo a > "$F"`},
		{"PowerShell", `echo hi > src\x.go`},
		// tee
		{"Bash", "tee src/x.go <<'EOF'\nx\nEOF"},
		{"Bash", `echo x | tee src/x.go`},
		{"Bash", `cat a.go | sudo tee -a src/x.go`},
		{"Bash", `printf x | tee src/x.go >/dev/null`},
		// PowerShell writers
		{"PowerShell", `Set-Content -Path src\x.go -Value 'x'`},
		{"PowerShell", `(Get-Content x.go) -replace 'a','b' | Set-Content x.go`},
		{"PowerShell", `Add-Content notes.md 'line'`},
		{"PowerShell", `$text | Out-File -FilePath src/x.go -Encoding utf8`},
		{"PowerShell", `sc src\x.go 'x'`},
		{"PowerShell", `ac src\x.go 'x'`},
		{"PowerShell", `Set-Content $path $content`},
		{"PowerShell", `[IO.File]::WriteAllText('src/x.go', $t)`},
		{"PowerShell", `[System.IO.File]::WriteAllLines($p, $lines)`},
		{"PowerShell", `[IO.File]::AppendAllText("x.md", "y")`},
		// inline scripts
		{"Bash", "python3 - <<'EOF'\np='x.go'\ns=open(p).read().replace('a','b')\nopen(p,'w').write(s)\nEOF"},
		{"Bash", "python <<EOF\nimport re,pathlib\np=pathlib.Path('x')\np.write_text(re.sub('a','b',p.read_text()))\nEOF"},
		{"Bash", `python -c "p='x';s=open(p).read();open(p,'w').write(s.replace('a','b'))"`},
		{"Bash", `node -e "const fs=require('fs');fs.writeFileSync('x',fs.readFileSync('x','utf8').replace('a','b'))"`},
		{"Bash", "node <<'EOF'\nconst fs=require('fs')\nfs.writeFileSync('x', `${fs.readFileSync('x')}`.replace('a','b'))\nEOF"},
		{"Bash", "cat <<'EOF' | python3\nopen('x','a').write(s.replace('a','b'))\nEOF"},
		{"PowerShell", "@'\nq.write_text(q.read_text().replace('a','b'))\n'@ | python -"},
		{"Bash", "node -e \"fs.writeFileSync('x', `${s}`.replace('a','b'))\""},
		{"Bash", `echo x > $(pwd)/x.go; sed -i 's/a/b/' src/x.go`},
	}
	for _, tc := range cases {
		res := irisShellDecision(t, tc.tool, tc.command, irisLedger())
		if res.Decision != "deny" || res.Reason != irisShellEditDenyReason {
			t.Errorf("%s %q: decision %q, want deny with the shell-edit reason", tc.tool, tc.command, res.Decision)
		}
		if res.Files != nil {
			t.Errorf("%q: a denied shell edit must not touch the file list", tc.command)
		}
	}
}

func TestIrisShellEditPasses(t *testing.T) {
	cases := []struct{ tool, command string }{
		// builds, tests, git, file moves, reads
		{"Bash", `go test ./... 2>&1 | tail -20`},
		{"Bash", `go test ./... | tee x.log`},
		{"Bash", `go test ./... | tee results.txt`},
		{"Bash", `npm run build > build.log 2>&1`},
		{"Bash", `git add a.go && git commit -m "x"`},
		{"Bash", `rm -rf build && mv a b && cp c d`},
		{"Bash", `cat src/x.go`},
		{"Bash", `sed -n '1,20p' src/x.go`},
		{"Bash", `sed -n -e 's/i/x/p' src/x.go`},
		{"Bash", `sed -e 's/a -i b/c/' src/x.go`},
		{"Bash", `grep -i foo src/x.go`},
		{"Bash", `perl -Ilib t/a.t`},
		{"Bash", `perl -ne 'print if /i/' x`},
		{"Bash", `perl script.pl -i`},
		{"Bash", `gawk -F, '$1 > 2' a.csv`},
		// quoted text never triggers
		{"Bash", `git commit -m "stop using sed -i"`},
		{"Bash", `grep -rn "sed -i" .`},
		{"Bash", `echo "a > b"`},
		{"Bash", `grep -rn "[IO.File]::WriteAllText(" .`},
		{"Bash", `grep -rn 'python -c' docs`},
		// commit-message heredocs
		{"Bash", "git commit -F - <<'EOF'\nsed -i x\necho a > b\nit's Set-Content\nEOF"},
		{"Bash", "git commit -m \"$(cat <<'EOF'\nfix: don't use sed -i or cat > file\nEOF\n)\""},
		{"PowerShell", "git commit -m @'\ndon't use Set-Content x\nsed -i s/a/b/ f\n'@"},
		// allowed targets
		{"Bash", `echo x > /dev/null`},
		{"Bash", `echo x >&2`},
		{"Bash", `cat missing 2>errors.txt`},
		{"Bash", "cat > " + shellEditScratch + "/a.py <<'EOF'\nx\nEOF"},
		{"Bash", `S="` + shellEditScratch + `"; echo x > "$S/a.txt"`},
		{"Bash", `echo $! > server.pid`},
		{"Bash", `echo x >> run.out`},
		{"Bash", `echo x > "$OUT"`},
		{"Bash", `sed -i 's/a/b/' ` + shellEditScratch + `/a.txt`},
		{"Bash", `perl -pi -e 's/a/b/' ` + shellEditScratch + `/a.txt`},
		{"Bash", `echo x | tee ` + shellEditScratch + `/a.txt`},
		{"PowerShell", `Set-Content -Path ` + shellEditScratch + `/a.txt -Value x`},
		{"PowerShell", `Get-Process | Out-File run.log`},
		{"PowerShell", `[IO.File]::WriteAllText('` + shellEditScratch + `/a.txt', 'x')`},
		{"PowerShell", `sc query Spooler`},
		{"PowerShell", `sc.exe stop Spooler`},
		// a later command's -c or -e is not the script
		{"Bash", `python build.py; grep -c "s.replace(x).write_text(" a.py`},
		{"Bash", `node --test && grep -rn -e 'writeFileSync(p, s.replace(' src`},
		// a substitution inside a redirect target
		{"Bash", `echo x >> build-$(date +%F).log`},
		{"Bash", "echo x > run-`date +%s`.log"},
		// comments, service verbs, common parameters
		{"Bash", `echo done # next: a > b`},
		{"PowerShell", `sc qfailure Spooler`},
		{"PowerShell", `sc sdshow Spooler`},
		{"PowerShell", `sc pause Spooler`},
		{"PowerShell", `Get-Process | Out-File -ErrorAction Stop run.log`},
		{"PowerShell", "@'\nprint('a'.replace('a','b'))\n'@ | python -"},
		// scripts that only generate or only read
		{"Bash", `python -c "open('data.json','w').write('{}')"`},
		{"Bash", `python -c "print(open('x').read().replace('a','b'))"`},
		{"Bash", "python3 - <<'EOF'\nprint(open('x').read().replace('a','b'))\nEOF"},
		{"Bash", `node -e "console.log(require('fs').readFileSync('x','utf8').replace('a','b'))"`},
	}
	for _, tc := range cases {
		if res := irisShellDecision(t, tc.tool, tc.command, irisLedger()); res.Decision != "" {
			t.Errorf("%s %q: decision %q, want none", tc.tool, tc.command, res.Decision)
		}
	}
}

func TestIrisShellEditScope(t *testing.T) {
	const edit = `sed -i 's/a/b/' src/x.go`

	stoodDown := irisLedger()
	stoodDown["gate_bypass"] = true
	noGod := irisLedger()
	delete(noGod, "inline_god")
	for name, ledger := range map[string]map[string]any{"user stand-down": stoodDown, "no inline god": noGod, "no ledger": nil} {
		if res := irisShellDecision(t, "Bash", edit, ledger); res.Decision != "" {
			t.Errorf("%s: decision %q, want none", name, res.Decision)
		}
	}
	if gateBypassRE.MatchString(irisShellEditDenyReason) {
		t.Error("the deny text must not stand the gate down when pasted back")
	}
}

func TestIrisShellEditPanicFailsOpen(t *testing.T) {
	old := irisShellEditDetector
	defer func() { irisShellEditDetector = old }()
	irisShellEditDetector = func(string, string) bool { panic("boom") }

	if res := irisShellDecision(t, "Bash", `sed -i 's/a/b/' x`, irisLedger()); res.Decision != "" {
		t.Errorf("decision %q, want none", res.Decision)
	}
}
