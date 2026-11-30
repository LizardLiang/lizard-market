package cli

import "testing"

// A quoted sed script is one word however many spaces it holds. The first case
// is a real denied command (paths neutral).
func TestOdysseusSedVarOperandQuotedScript(t *testing.T) {
	allow := []string{
		`cd /repo/proto && ls | grep 299-gov; f=$(ls 299-gov*add*default*.txt 2>/dev/null | head -1); echo "== $f"; sed -n '/=== TEXT ===/,/=== CONTROLS/p' "$f" | head -90`,
		`f=$(ls x*.txt | head -1); sed -n '/a b c/p' "$f"`,
		`f=$(ls x*.txt | head -1); sed -n "/a b c/p" "$f"`,
		`f=$(ls x*.txt | head -1); sed -n 1,5p "$f"`,
	}
	for _, c := range allow {
		if got := odysseusBashDecision(c); got.Decision != "" {
			t.Errorf("want allow for %q, got %q", c, got.Decision)
		}
	}
	deny := []string{
		`f=$(ls x*.txt | head -1); sed -n '/a b/p' other.txt "$f"`,
		`f=$(ls x*.txt | head -1); sed "$f" other.txt`,
		`f=$(ls x*.txt | head -1); sed -n -e '/a b/p' "$f"`,
		`f=$(ls x*.txt | head -1); sed -i '/a b/d' "$f"`,
		`f=$(ls x*.txt | head -1); sed -n '/a b/p' '/c d/' "$f"`,
		`f=$(ls x*.txt | head -1); sed -n "$f" '/a b/p'`,
		`f=$(ls x*.txt | head -1); sed -n '/a b/p' "$f" "$f"`,
	}
	for _, c := range deny {
		if got := odysseusBashDecision(c); got.Decision != "deny" {
			t.Errorf("want deny for %q, got %q", c, got.Decision)
		}
	}
}

// Odysseus plan mode: a sed script counts as read-only only when it holds
// addresses plus p d n q = l and s/// with the flags g p I i or digits. The
// variable operand and the literal file operand share the check.
func TestOdysseusSedScriptReadOnly(t *testing.T) {
	const pre = `f=$(ls x*.txt | head -1); `
	deny := []string{
		pre + `sed -n 'w out' "$f"`,
		pre + `sed 's/a/b/w out' "$f"`,
		pre + `sed 'e touch pwned' "$f"`,
		pre + `sed -n '1W out' "$f"`,
		pre + `sed -n "1w out" "$f"`,
		pre + `sed -z -n 'w out' "$f"`,
		pre + `sed -'i' 's/a b/c/' "$f"`,
		pre + `sed -\i 's/a b/c/' "$f"`,
		pre + `sed -n '1wout' "$f"`,
		pre + `sed -n 's/x/y/e' "$f"`,
		`sed -n 'w out' a.txt`,
		`sed 'e touch pwned' a.txt`,
		`sed -'i' 's/a/b/' a.txt`,
		`sed -\i 's/a/b/' a.txt`,
		`sed -n '1wout' a.txt`,
		`sed -n 's/x/y/e' a.txt`,
		`sed -n -e 'w out' a.txt`,
		`sed --expression='w out' a.txt`,
		`sed -f script.sed a.txt`,
		`sed --in-pl 's/a/b/' a.txt`,
		`sed p a.txt -i`,
		`sed -n "$(echo w out)" a.txt`,
	}
	for _, c := range deny {
		if got := odysseusBashDecision(c); got.Decision != "deny" {
			t.Errorf("want deny for %q, got %q", c, got.Decision)
		}
	}
	allow := []string{
		pre + `sed -n '/=== TEXT ===/,/=== CONTROLS/p' "$f" | head -90`,
		pre + `sed -n 1,40p "$f"`,
		pre + `sed 's/a b/c d/g' "$f"`,
		`sed -n '5,10p' file`,
		`sed 's/x/y/' file`,
		`sed '/^#/d' file`,
		`sed -E 's/(a)/\1/' file`,
		`sed -n -e '1,3p' file`,
		`sed -n '2{p;q}' file`,
		`sed -n '$p' file`,
		`sed 's|a|b|gI' file`,
		`cat file | sed -n '/a/,+2p'`,
		`sed --quiet '1,20p' main.go`,
	}
	for _, c := range allow {
		if got := odysseusBashDecision(c); got.Decision != "" {
			t.Errorf("want allow for %q, got %q", c, got.Decision)
		}
	}
}
