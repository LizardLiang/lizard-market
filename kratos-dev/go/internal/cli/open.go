package cli

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

// openLauncher starts a program without waiting for it. Tests replace it so no
// browser starts.
var openLauncher = func(prog string, args ...string) error {
	return exec.Command(prog, args...).Start()
}

// openLookup finds a program by name or install path.
var openLookup = func(name string) (string, bool) {
	if filepath.IsAbs(name) {
		if info, err := os.Stat(name); err == nil && !info.IsDir() {
			return name, true
		}
		return "", false
	}
	p, err := exec.LookPath(name)
	return p, err == nil
}

// openBrowserCandidates lists the browsers to try, in order: Chrome, then Edge.
func openBrowserCandidates(goos string, env func(string) string) [][]string {
	switch goos {
	case "windows":
		var chrome, edge []string
		for _, root := range []string{env("ProgramFiles"), env("ProgramFiles(x86)"), env("LOCALAPPDATA")} {
			if root == "" {
				continue
			}
			chrome = append(chrome, filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"))
			edge = append(edge, filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
		return [][]string{append(chrome, "chrome"), append(edge, "msedge")}
	case "wsl":
		// WSL: the user's browser is the Windows one, reached through the
		// /mnt/c mount or interop on PATH. The Linux browsers stay as a last
		// resort, for a distro with no Windows browser in reach.
		chrome := []string{"/mnt/c/Program Files/Google/Chrome/Application/chrome.exe", "/mnt/c/Program Files (x86)/Google/Chrome/Application/chrome.exe", "chrome.exe"}
		edge := []string{"/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe", "/mnt/c/Program Files/Microsoft/Edge/Application/msedge.exe", "msedge.exe"}
		linux := openBrowserCandidates("linux", env)
		return [][]string{chrome, edge, linux[0], linux[1]}
	case "darwin":
		return [][]string{{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}, {"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"}}
	}
	return [][]string{{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"}, {"microsoft-edge", "microsoft-edge-stable", "msedge"}}
}

// openFileURL turns a path into a file:/// URL. The path is percent-encoded, so
// a "#" or a space in it survives.
func openFileURL(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// openWSLDriveRE matches a path on a Windows drive mounted in WSL.
var openWSLDriveRE = regexp.MustCompile(`^/mnt/([a-zA-Z])(/.*)?$`)

// openWSLFileURL turns a WSL path into a file URL a Windows browser can read:
// a /mnt/<drive> path becomes file:///C:/..., any other path goes through the
// \\wsl.localhost\<distro> share.
func openWSLFileURL(abs, distro string) string {
	if m := openWSLDriveRE.FindStringSubmatch(abs); m != nil {
		return openFileURL(strings.ToUpper(m[1]) + ":" + firstNonEmpty(m[2], "/"))
	}
	return (&url.URL{Scheme: "file", Host: "wsl.localhost", Path: "/" + distro + abs}).String()
}

// openTarget opens path and returns the name of the program it started. An
// .html file goes to Chrome, then Edge, then the OS default handler.
func openTarget(path, goos string, env func(string) string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("open: %w", err)
	}
	distro := env("WSL_DISTRO_NAME")
	if goos == "linux" && distro != "" {
		goos = "wsl"
	}
	if strings.EqualFold(filepath.Ext(abs), ".html") {
		fileURL := openFileURL(abs)
		for _, names := range openBrowserCandidates(goos, env) {
			for _, name := range names {
				if prog, ok := openLookup(name); ok {
					target := fileURL
					if goos == "wsl" && strings.HasSuffix(prog, ".exe") {
						target = openWSLFileURL(abs, distro)
					}
					if err := openLauncher(prog, target); err == nil {
						return prog, nil
					}
				}
			}
		}
	}
	switch goos {
	case "windows":
		return "cmd /c start", openLauncher("cmd", "/c", "start", "", abs)
	case "darwin":
		return "open", openLauncher("open", abs)
	}
	return "xdg-open", openLauncher("xdg-open", abs)
}

// OpenCmd returns `kratos open <path>`: show a file to the user. It exists so
// the plan page opens in a browser, not in the editor that owns .html on the
// user's machine.
func OpenCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "open <path>",
		Short: "Open a file for the user (.html goes to Chrome, then Edge, then the OS default)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			prog, err := openTarget(args[0], runtime.GOOS, os.Getenv)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "opened with %s\n", prog)
			return nil
		},
	}
}
