package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/LizardLiang/lizard-market/plugins/kratos/internal/db"
	"github.com/LizardLiang/lizard-market/plugins/kratos/internal/models"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// normalizeProjectPath canonicalizes a project path so that storage and lookups
// always match regardless of trailing slashes, slash direction, or Windows path-case.
func normalizeProjectPath(path string) string {
	path = filepath.ToSlash(path)       // C:\foo\bar → C:/foo/bar (no-op on Unix)
	path = strings.TrimRight(path, "/") // strip trailing slashes
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path) // case-insensitive filesystem
	}
	return path
}

// projectRootOrEmpty is the value `memory add --project` stores: an existing
// directory inside a git repository resolves to its main checkout root (a
// linked worktree maps to the checkout that owns it); any other path is stored
// as given. "" stays "" (a global fact).
func projectRootOrEmpty(project string) string {
	root, _ := projectRootInfo(project)
	return root
}

// projectRootInfo is projectRootOrEmpty plus whether the root came from git. A
// root that did not come from git is the given path itself, so a reader must
// match it exactly: a prefix match on a home folder would claim every project
// stored below it.
func projectRootInfo(project string) (string, bool) {
	if project == "" {
		return "", false
	}
	root, fromGit := resolveGitRoot(project)
	return normalizeProjectPath(root), fromGit
}

// gitProbeTimeout bounds one git call of resolveGitRoot. Two calls run in the
// worst case, and a cold start of git on Windows is slow.
const gitProbeTimeout = 2 * time.Second

// gitPathOutput accepts one absolute path from git output. A git older than
// 2.31 echoes the unknown `--path-format=absolute` option and still exits 0, so
// output that starts with `--`, spans lines, or is not absolute is no answer.
func gitPathOutput(out []byte) (string, bool) {
	s := strings.TrimSpace(string(out))
	if s == "" || strings.HasPrefix(s, "--") || strings.ContainsAny(s, "\r\n") {
		return "", false
	}
	// landedAbsPathRE also takes a drive-letter path on a non-Windows host:
	// filepath.IsAbs refuses it there, and a Windows git run from WSL prints one.
	if !filepath.IsAbs(filepath.FromSlash(s)) && !landedAbsPathRE.MatchString(s) {
		return "", false
	}
	return s, true
}

// resolveGitRoot returns the main checkout root of the repository holding dir
// and true, or dir unchanged and false when dir is not an existing directory,
// git is missing or fails, or dir is outside a repository.
func resolveGitRoot(dir string) (string, bool) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return dir, false
	}
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), gitProbeTimeout)
		defer cancel()
		return exec.CommandContext(ctx, "git", append([]string{"-C", dir, "rev-parse"}, args...)...).Output()
	}
	// The git common dir of a main checkout and of its linked worktrees is the
	// main checkout's .git; its parent is the root. A submodule's common dir is
	// not named .git, so it falls through to the toplevel.
	if out, err := run("--path-format=absolute", "--git-common-dir"); err == nil {
		if p, ok := gitPathOutput(out); ok {
			common := filepath.Clean(filepath.FromSlash(p))
			if filepath.Base(common) == ".git" {
				return filepath.Dir(common), true
			}
		}
	}
	if out, err := run("--show-toplevel"); err == nil {
		if top, ok := gitPathOutput(out); ok {
			return filepath.FromSlash(top), true
		}
	}
	return dir, false
}

// SessionStartCmd returns the 'session start' command
func SessionStartCmd() *cobra.Command {
	var sessionID string

	cmd := &cobra.Command{
		Use:   "start <project> [feature]",
		Short: "Start a new Kratos session",
		Long: `Start a new Kratos development session for a project.

Optionally specify a feature name to track feature-specific work.

With --session-id (the Claude Code session id every hook receives) the command
is idempotent: an existing row is returned, re-activated if it had ended, so one
Claude Code session maps to exactly one Kratos session and concurrent sessions
in different windows never share or clobber state. Without the flag only one
active session per project is allowed (legacy behavior).`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			project := normalizeProjectPath(args[0])
			var featureName *string
			if len(args) == 2 {
				featureName = &args[1]
			}

			conn, err := db.GetConnection()
			if err != nil {
				return err
			}
			defer conn.Close()

			// Close ghost rows first: zero-step 'active' sessions older than a
			// day are throwaway SessionStart ids (see session_gc.go). Failing
			// open — a cleanup error never blocks a start.
			_, _ = db.AbandonStaleSessions(conn, sessionIdleAbandonAfter, 0)

			if sessionID != "" {
				return startKeyedSession(cmd, conn, sessionID, project, featureName)
			}

			// Legacy path: one active session per project.
			existing, err := db.GetActiveSession(conn, project)
			if err != nil {
				return fmt.Errorf("failed to check active session: %w", err)
			}
			if existing != nil {
				return fmt.Errorf("active session already exists: %s", existing.SessionID)
			}

			session := &models.Session{
				SessionID:          uuid.New().String(),
				Project:            project,
				FeatureName:        featureName,
				StartedAt:          time.Now().UnixMilli(),
				Status:             "active",
				TotalSteps:         0,
				TotalAgentsSpawned: 0,
			}

			if err := db.CreateSession(conn, session); err != nil {
				return fmt.Errorf("failed to create session: %w", err)
			}

			return json.NewEncoder(cmd.OutOrStdout()).Encode(session)
		},
	}

	cmd.Flags().StringVar(&sessionID, "session-id", "", "Use this id (the Claude Code session id) instead of minting one; idempotent")
	return cmd
}

// startKeyedSession implements `session start --session-id`: create the row if
// missing, otherwise return the existing one, re-activating it when it had
// ended (a resumed Claude Code session keeps its id). The JSON output is the
// session plus "created" and "resumed" flags so hooks can tell the cases apart.
func startKeyedSession(cmd *cobra.Command, conn *sql.DB, sessionID, project string, featureName *string) error {
	if existing, err := db.GetSession(conn, sessionID); err == nil {
		resumed := false
		if existing.Status != "active" || existing.EndedAt != nil {
			if err := db.ReactivateSession(conn, sessionID); err != nil {
				return err
			}
			existing.Status = "active"
			existing.EndedAt = nil
			resumed = true
		}
		return encodeSessionWith(cmd, existing, map[string]interface{}{"created": false, "resumed": resumed})
	}

	session := &models.Session{
		SessionID:   sessionID,
		Project:     project,
		FeatureName: featureName,
		StartedAt:   time.Now().UnixMilli(),
		Status:      "active",
	}
	if err := db.CreateSession(conn, session); err != nil {
		return fmt.Errorf("failed to create session: %w", err)
	}
	return encodeSessionWith(cmd, session, map[string]interface{}{"created": true, "resumed": false})
}

// encodeSessionWith writes the session as JSON with extra top-level fields.
func encodeSessionWith(cmd *cobra.Command, session *models.Session, extra map[string]interface{}) error {
	raw, err := json.Marshal(session)
	if err != nil {
		return err
	}
	out := map[string]interface{}{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	for k, v := range extra {
		out[k] = v
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
}

// SessionActiveCmd returns the 'session active' command
func SessionActiveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "active <project>",
		Short: "Show active session for project",
		Long: `Display the currently active session for a project.

Returns the session details if one is active, otherwise returns null.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			project := normalizeProjectPath(args[0])

			conn, err := db.GetConnection()
			if err != nil {
				return err
			}
			defer conn.Close()

			session, err := db.GetActiveSession(conn, project)
			if err != nil {
				return fmt.Errorf("failed to get active session: %w", err)
			}

			result := map[string]interface{}{
				"session": session,
			}
			if session == nil {
				result["message"] = "no active session"
			}

			return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
		},
	}
}

// SessionEndCmd returns the 'session end' command
func SessionEndCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "end <session_id> [summary]",
		Short: "End a session",
		Long: `End a Kratos session and mark it as completed.

Optionally provide a summary of the work accomplished.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			sessionID := args[0]
			summary := ""
			if len(args) == 2 {
				summary = args[1]
			}

			conn, err := db.GetConnection()
			if err != nil {
				return err
			}
			defer conn.Close()

			if err := db.EndSession(conn, sessionID, summary); err != nil {
				return fmt.Errorf("failed to end session: %w", err)
			}

			// Return updated session
			session, err := db.GetSession(conn, sessionID)
			if err != nil {
				return fmt.Errorf("failed to get session: %w", err)
			}

			return json.NewEncoder(cmd.OutOrStdout()).Encode(session)
		},
	}
}
