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
