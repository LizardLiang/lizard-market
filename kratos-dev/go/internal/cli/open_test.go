package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenTargetPicksChromeThenEdgeThenDefault(t *testing.T) {
	dir := t.TempDir()
	page := filepath.Join(dir, "plan.html")
	if err := os.WriteFile(page, []byte("<p>x</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	var started []string
	oldLaunch, oldLookup := openLauncher, openLookup
	defer func() { openLauncher, openLookup = oldLaunch, oldLookup }()
	openLauncher = func(prog string, args ...string) error {
		started = append([]string{prog}, args...)
		return nil
	}
	env := func(k string) string {
		if k == "ProgramFiles" {
			return `C:\Program Files`
		}
		return ""
	}
	cases := []struct {
		name   string
		have   string
		wantIn string
	}{
		{"chrome first", "chrome.exe", "chrome.exe"},
		{"edge when no chrome", "msedge.exe", "msedge.exe"},
		{"os default when neither", "", "cmd /c start"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			started = nil
			openLookup = func(name string) (string, bool) {
				if tc.have != "" && strings.HasSuffix(name, tc.have) {
					return name, true
				}
				return "", false
			}
			prog, err := openTarget(page, "windows", env)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(prog, tc.wantIn) {
				t.Errorf("program = %q, want it to contain %q", prog, tc.wantIn)
			}
			if tc.have != "" && (len(started) != 2 || !strings.HasPrefix(started[1], "file://")) {
				t.Errorf("launch args = %v, want a file:// URL", started)
			}
		})
	}
}

func TestOpenTargetMissingFile(t *testing.T) {
	if _, err := openTarget(filepath.Join(t.TempDir(), "none.html"), "linux", os.Getenv); err == nil {
		t.Error("missing file opened without error")
	}
}

func TestOpenFileURLEncodesPath(t *testing.T) {
	for in, want := range map[string]string{
		"C:/a b/#x.html":    "file:///C:/a%20b/%23x.html",
		"/tmp/a b/#x.html":  "file:///tmp/a%20b/%23x.html",
		"/tmp/plain/x.html": "file:///tmp/plain/x.html",
	} {
		if got := openFileURL(in); got != want {
			t.Errorf("openFileURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenTargetTriesNextBrowserWhenStartFails(t *testing.T) {
	page := filepath.Join(t.TempDir(), "plan.html")
	if err := os.WriteFile(page, []byte("<p>x</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldLaunch, oldLookup := openLauncher, openLookup
	defer func() { openLauncher, openLookup = oldLaunch, oldLookup }()
	openLookup = func(name string) (string, bool) {
		if strings.HasSuffix(name, "chrome.exe") || strings.HasSuffix(name, "msedge.exe") {
			return name, true
		}
		return "", false
	}
	var tried []string
	openLauncher = func(prog string, args ...string) error {
		tried = append(tried, prog)
		if strings.HasSuffix(prog, "chrome.exe") {
			return os.ErrPermission
		}
		return nil
	}
	env := func(k string) string {
		if k == "ProgramFiles" {
			return `C:\Program Files`
		}
		return ""
	}
	prog, err := openTarget(page, "windows", env)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(prog, "msedge.exe") {
		t.Errorf("program = %q, want Edge after Chrome failed to start (tried %v)", prog, tried)
	}
}

func TestOpenTargetOnWSLUsesWindowsBrowser(t *testing.T) {
	page := filepath.Join(t.TempDir(), "plan.html")
	if err := os.WriteFile(page, []byte("<p>x</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldLaunch, oldLookup := openLauncher, openLookup
	defer func() { openLauncher, openLookup = oldLaunch, oldLookup }()
	var started []string
	openLauncher = func(prog string, args ...string) error {
		started = append([]string{prog}, args...)
		return nil
	}
	env := func(k string) string {
		if k == "WSL_DISTRO_NAME" {
			return "Ubuntu"
		}
		return ""
	}
	// Both the Windows and the Linux Chrome exist: Windows wins.
	openLookup = func(name string) (string, bool) {
		return name, strings.HasSuffix(name, "chrome.exe") || name == "google-chrome"
	}
	prog, err := openTarget(page, "linux", env)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(prog, "chrome.exe") {
		t.Errorf("program = %q, want the Windows chrome.exe", prog)
	}
	if len(started) != 2 || !strings.HasPrefix(started[1], "file://wsl.localhost/Ubuntu/") {
		t.Errorf("launch args = %v, want a file://wsl.localhost/Ubuntu/ URL", started)
	}
	// No Windows browser in reach: the Linux one still opens, with a plain URL.
	openLookup = func(name string) (string, bool) { return name, name == "google-chrome" }
	if prog, err = openTarget(page, "linux", env); err != nil || prog != "google-chrome" {
		t.Errorf("program = %q, err = %v, want google-chrome", prog, err)
	}
	if len(started) != 2 || !strings.HasPrefix(started[1], "file:///") {
		t.Errorf("launch args = %v, want a file:/// URL", started)
	}
}

func TestOpenWSLFileURL(t *testing.T) {
	for in, want := range map[string]string{
		"/home/u/a b.html":      "file://wsl.localhost/Ubuntu/home/u/a%20b.html",
		"/mnt/c/Users/u/x.html": "file:///C:/Users/u/x.html",
	} {
		if got := openWSLFileURL(in, "Ubuntu"); got != want {
			t.Errorf("openWSLFileURL(%q) = %q, want %q", in, got, want)
		}
	}
}
