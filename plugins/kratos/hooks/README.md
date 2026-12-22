# Kratos Hooks

Claude Code plugin hooks: quality gates for god-agents, session ledger recording, and the transcript memory sweep.

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                    Kratos Plugin                             │
├─────────────────────────────────────────────────────────────┤
│  hooks.json (uses ${CLAUDE_PLUGIN_ROOT})                    │
│       ↓                                                      │
│  Hook Scripts (.cjs files) — some call launch.cjs → kratos   │
│       ↓                                                      │
│  Go binary (kratos)                                          │
│       ↓                                                      │
│  SQLite (global: ~/.kratos/memory.db)                       │
└─────────────────────────────────────────────────────────────┘
```

## How It Works

The plugin registers hooks via `hooks.json`. Claude Code loads them automatically when the Kratos plugin is enabled. Go-implemented hooks run through `launch.cjs`, which resolves the binary and forwards the subcommand.

| Event | Matcher | Command | Action |
|-------|---------|---------|--------|
| `UserPromptSubmit` | all | `launch.cjs hook prompt-submit` | Detects Kratos god keywords (skill activation) and resume phrases (on-demand session-handoff injection, once per session — see below) |
| `SessionStart` | all | `session-start.cjs` | Registers the session in the ledger, injects the output constraint, `KRATOS_BIN`, stored user preferences, and one-line pointers (fresh handoff, pending spec deltas, draft plans, legacy-hook warning). Preserves the edit gate's ledger keys across compaction/resume. The main command fits its output to 9,500 characters: when over, it cuts environment facts first, then the handoff lines, then spec-delta and plan-draft reminders, and prints one line naming the file to read. Three more `SessionStart` commands run in their own hooks, each with its own 10,000-character output cap: `session-start.cjs --part extras` prints the inline god's lessons and protocol after a compaction. `session-start.cjs --part rules` prints the global standing rules and `session-start.cjs --part rules-project` prints this project's rules, both on startup, resume, clear and compact. A rule belongs to this project when its stored path is the git root of the session directory (a linked worktree maps to its main checkout) or lies under it. Each command lists newest first, cuts whole lines at 9,500 characters, and ends with a line saying how many it left out. Scoped facts in the main command use the same root match. `kratos memory add --project <path>` stores the git root of an existing directory. The main command prints no rule. |
| `SessionEnd` | all | `session-end.cjs` | Closes the session's ledger row with a one-line summary and removes its state file |
| `PermissionRequest` | `Read` | `permission-read.cjs` | Auto-allows Read requests scoped under `CLAUDE_PLUGIN_ROOT` or `~/.kratos/`; every other path falls through to the normal prompt |
| `PreToolUse` | `Write\|Edit\|MultiEdit\|NotebookEdit\|Bash\|PowerShell\|Agent\|Task\|Skill` | `launch.cjs hook edit-gate` | Inline edit gate: denies source edits the inline god should dispatch — Odysseus to plans and spec deltas, Iris to two source files per turn. An inline Iris is also denied a Bash or PowerShell command that creates or edits a file (`sed -i`, a `cat`/`echo` redirect, `Set-Content`, an inline replace-and-write script); spawned agents are not covered. A `Skill(kratos:<god>)` load records the inline god in the session ledger. A Bash or PowerShell command that reads or uses a stored credential gets `ask` in every context, and a `deny` wins over an `ask`. The gate never allows: a permitted call gets no decision and keeps Claude Code's normal permission prompt, so a classifier miss costs a prompt rather than an unattended `rm -rf`. Spawned agents (v2.122): an Ares payload is denied `git stash/checkout/switch/restore/clean`, a hard reset and any hook bypass (`SKIP_LOCAL_CI=`, `HUSKY=0`, `--no-verify`). `reset --hard|--keep`, `checkout -- <file>` and `restore` pass only when the payload's cwd is inside its own `.claude/worktrees/agent-<id>/` checkout and every `cd`, `pushd`, `Set-Location` and `git -C` target in the command is a literal path inside that same checkout, with no `GIT_DIR`, `GIT_WORK_TREE`, `--git-dir` or `--work-tree` anywhere; a target the gate cannot resolve denies. `stash` and `clean` never pass; any other spawned agent whose own transcript opens with Hermes's `WORKING TREE IS READ-ONLY` block is denied mutating git forms. The Iris review cap counts per `WORKTREE:`/`WORKDIR:`/`BRANCH:` line when the spawn prompt carries one, and a short control `SendMessage` (stop, hand back, status) is exempt from the 60-turn resume cap. Odysseus (v2.125): may also write the plan's page `<slug>.html` beside an existing `<slug>.md` and open it with `kratos open <plan>.html`, may write the plan, flow shard and spec delta into the main checkout when the session runs in a linked worktree (`main_root` cached in the ledger beside `containment_root`), and denies only known writes (file redirects, `rm`/`mv`/`cp`, git mutators, package or build runners, inline code, `curl` POST, browser-driver verbs, script heads such as `./build.sh` or `python3.12`, wrappers with flags such as `env -i`, `git -c`): every other shell command runs, and a write inside a `for` body, `$(…)`, backticks or a chain still denies. A redirect or heredoc into a plan, flow or spec-delta file is denied with a note to use the Write or Edit tool; `kratos open <plan>.html` opens the plan page in Chrome or Edge. v2.127: the god loader (`node …/hooks/launch.cjs agent load|protocol …`), `git ls-tree|ls-remote|grep|blame|merge-base|cat-file|worktree list` and a `Where-Object { $_.Prop -op literal }` block pass. `git grep -O`, `ls-remote --upload-pack` and every other script block stay denied. The deny text names the two exits from plan mode: spawn `kratos:ares`, or load Iris. v2.129: in every context, the gate denies a Bash or PowerShell command that opens a local `.html` or `.htm` file, or a `file:` URL, with the system default. The forms are `Start-Process`, `start`, `Invoke-Item`, `cmd /c start`, `explorer` and `xdg-open`, also inside `powershell -Command "…"`. The deny text reads "HTML opens in VS Code on this machine. Run '<kratos-bin>' open <path>." Naming a browser (`msedge`, `chrome`, `firefox`, `brave`) as the program passes. The gate skips heredoc and here-string bodies. |
| `PreToolUse` | `SubagentHandback` | `launch.cjs hook handback-gate` | Hand-back content gate. Ares: denies a hand-back missing a `Task list:` recap, a `Files created/modified:` line naming the files with extensions, a completion statement, a `Landed:` line (or its `LANDED-NOT-APPLICABLE:` waiver), or test evidence; Hephaestus: denies a hand-back naming fewer than two recognized spec sections — both capped at 3 denied attempts per spawn, then let through. A report opening with `ARES NEEDS PLAN MODE`, `ARES NEEDS CLARIFICATION`, or `HEPHAESTUS NEEDS DECISIONS` skips these content checks entirely — the agent asked for a plan or a decision instead of reporting completed work. Hermes: denies Hermes's one-shot hand-back while a review child it launched has not finished, reading Hermes's own subagent transcript and keeping no state; after 30 minutes without a launch or a finish it releases the hand-back and names the missing children. Size caps (added in v2.122 at 8,000 chars, now 10,000): an Ares hand-back or a Hermes hand-back above 10,000 chars is denied with "write the full report to a file" — the report body belongs in implementation-notes.md / code-review.md, the hand-back carries the summary and the path; capped at 3 denials like the content checks. v2.127: the test-evidence scan credits a test command run by a child the agent spawned (one level, the sibling `agent-<id>.jsonl`) and ignores an edit whose tool_result is an error. v2.129: a child counts as lost in a session restart when it has no report, was launched before the latest `SessionStart:resume` or `startup` in the main transcript, and its own transcript ends before that event. The gate then releases the hand-back at once. The text says "lost when the session restarted at HH:MM UTC". A child with no transcript, or one that wrote after the restart, stays outstanding. The same rule applies to Ares. |
| `PostToolUse` | `Agent\|Task\|Write\|Edit\|MultiEdit` | `tool-use.cjs` (async) | Records agent spawns and project file changes (`.claude/feature/` and `.claude/.Arena/` count; `.claude/tmp/`, `.kratos/`, `.git/` and the scratchpad do not) |
| `PostToolUse` | `Write\|Edit` | `launch.cjs hook spec-delta-check` | Validates a just-written spec delta and blocks on a malformed one; resolves the project root like `spec validate` (the main checkout from a linked worktree, v2.125) |
| `PostToolUse` | `AskUserQuestion` | `launch.cjs hook turn-reset` | An answered question is a user turn: refills the inline file budget and the review/fix round counters (`turn_spawns`) in the session ledger. Only the main context's questions count; a spawned agent's payload (agent_type/agent_id) is ignored |
| `SubagentStart` | `kratos:.*` | `path-inject.cjs` | Injects the resolved `<KRATOS_ROOT>` / `<kratos-bin>`, the agent's composed protocol block, and its stored feedback lessons |
| `SubagentStart` | `kratos:ares`, `kratos:hephaestus`, `kratos:hermes` | `launch.cjs hook subagent-start` | Ares: markdown task-list gate, plus a snapshot of the repository's dirty paths to `~/.kratos/dirty-baseline/<root-hash>.json` so `verify --landed` skips the user's pre-existing files for 48 h; Hephaestus: TODO gate + Arena reminder; Hermes: creates `hermes-checklist.json` and injects tier instructions |
| `SubagentStart` | `kratos:athena`, `apollo`, `artemis`, `hera`, `cassandra`, `daedalus` | `launch.cjs check --init --stage <key>` | Announces the stage's expected deliverables |
| `SubagentStop` | `kratos:ares`, `hephaestus`, `hermes`, `nemesis`, `athena` | `launch.cjs hook subagent-stop` | Content gates. Ares (`Task list:` recap, `Files created/modified:` line with extensions, completion statement, `Landed:` line or its `LANDED-NOT-APPLICABLE:` waiver) and Hephaestus (spec sections + file on disk) read the report delivered through `SubagentHandback` when the agent's own transcript carries one, else `last_assistant_message` — except a report opening with `ARES NEEDS PLAN MODE`, `ARES NEEDS CLARIFICATION`, or `HEPHAESTUS NEEDS DECISIONS`, which these checks skip entirely. Hermes (8-tier checklist) allows the stop while a review child it launched is still outstanding — the async wait the fan-out depends on — and blocks only once every launched child has finished with a tier still unmarked. Nemesis `prd-challenge.md`, Athena spec-delta validation unchanged |
| `SubagentStop` | `kratos:athena`, `apollo`, `artemis`, `hera`, `cassandra`, `daedalus` | `launch.cjs check --verify --stage <key>` | Tier 1 deliverable check (file exists, verdict present) with a retry counter |
| `Stop` | all | `memory-sweep.cjs` | Periodic transcript memory sweep (see below) |

### Hook time limits

The gates (`PreToolUse`, `UserPromptSubmit`, and the `SubagentStart` and `SubagentStop` content gates) have 30 s. The `PostToolUse` recorders have 15 s. `SessionStart`, `PermissionRequest` and `Stop` have 10 s. The stage-check hooks have 3 s or 5 s, and `SessionEnd` has 2 s.

### SubagentStop response shape

Claude Code honors exactly one shape for a SubagentStop/Stop block:

```json
{"decision": "block", "reason": "Ares quality gate failed: ..."}
```

An allow is an empty object (`{}`) with exit 0. Every Go gate (`hook subagent-stop`, `check --verify`, `hook spec-delta-check`) emits this shape. The former `{"ok": true|false, "reason": ...}` output was ignored by the harness, which made every gate advisory.

## Files

| File | Purpose |
|------|---------|
| `hooks.json` | Hook registration (loaded by Claude Code) |
| `launch.cjs` | Shim that finds the kratos binary (plugin `bin/`, then `~/.kratos/bin/`) and forwards any subcommand — hooks call it for `hook prompt-submit` and `hook edit-gate` (the inline edit gate: reads `inline_god` from the session ledger and denies the edits that belong to a dispatched god, Go source `kratos-dev/go/internal/cli/hook_editgate.go`, replaced `plan-mode-guard.cjs` in v2.109), launchers for `agent load <god> --resolve --part body\|extras`. With no binary it serves `agent load` from `agents/<god>.md` on disk. A stale binary is handled twice: a pre-2.108 binary that rejects `--part` retries the body line without the flag, and one that answers an unknown subcommand with cobra's help text prints nothing instead of dumping that help into the hook's stdout |
| `kratos-bin.cjs` | Shared binary resolver (`resolveBinary`, `platformBinaryName`) used by every other script, plus `replaceBinary`: a running `kratos.exe` can be renamed but not overwritten or deleted on Windows (Linux: ETXTBSY), so every update moves the live file into `~/.kratos/bin/stale/`, places the new file, then deletes the stale one — now, or at a later SessionStart sweep (`sweepStaleBinaries`) when a hook still runs it; a file another process holds is skipped without error until the next start |
| `ensure-binary.cjs` | Downloads the platform binary from GitHub Release assets into `~/.kratos/bin/` when no plugin-local binary exists; spawned detached by `session-start.cjs`. A failed download (GitHub's `releases/download` returned 504 for ~1 h on 2026-11-09) sets a 6 h retry throttle in `~/.kratos/bin/.last-download-attempt` |
| `session-start.cjs` | SessionStart: ledger registration, output constraint, memories, pointers. Every spawn carries a timeout; the serial sum stays under ~4 s of the 5 s budget and the plugin-bin copy runs last. Writes `~/.kratos/sessions/<id>.json` while keeping keys other hooks store there |
| `session-end.cjs` | SessionEnd: closes the ledger row (two 600 ms calls; the SessionEnd budget stays 1.5 s because plugin hook timeouts don't raise it) |
| `tool-use.cjs` | PostToolUse: records agent spawns and project file changes |
| `permission-read.cjs` | PermissionRequest: scoped Read auto-allow via `hookSpecificOutput.decision.behavior` |
| `path-inject.cjs` | SubagentStart: `<KRATOS_ROOT>` / `<kratos-bin>` resolution, protocol block, feedback lessons |
| `memory-sweep.cjs` | Stop: periodic transcript sweep for durable user facts and per-agent lessons (see below) |

All scripts that call the binary use `spawnSync` with an argv array — hook payload text (descriptions, paths, summaries) never passes through a shell.

## On-Demand Session Handoff (`hook prompt-submit`)

`/kratos:wrap` writes `.claude/.Arena/handoff.md`. Rather than auto-injecting its content into every fresh session, the content is injected on demand by the Go `UserPromptSubmit` hook (`kratos-dev/go/internal/cli/hook.go`, `handoffInjectionContext`):

- **Trigger**: the prompt matches a resume phrase (`continue`, `resume`, `keep going`, `where were we`, `where did we stop`, `pick up` — word-boundary, case-insensitive, checked against the same sanitized text used for god-keyword matching).
- **Freshness**: same 7-day mtime gate as the `session-start.cjs` notice and `/kratos:wrap`.
- **Once per session**: a marker file at `~/.kratos/handoff-injections/<session_id>` suppresses repeat injections; markers older than 7 days are pruned on write (mirrors `memory-sweep.cjs`'s `pruneOldMarkers`). No `session_id` in the payload → the guard is skipped (always injects) rather than silently dropping the handoff.
- **Byte cap**: content is capped at 8KB without splitting a multi-byte UTF-8 rune (`capUTF8Bytes`).
- **Merged with keyword injection**: a god-keyword match and a resume-phrase match are independent — either, both, or neither may fire; the hook merges both contexts into one `additionalContext` and only passes the prompt through untouched when both are empty. (A bare "continue" with no god keyword still injects the handoff.)
- **Fails open** on every error — a missing/stale/unreadable handoff or unresolvable `cwd` degrades to "no injection." A marker I/O failure does *not* suppress this run's injection; it only means the once-per-session guard may not take effect next time. No error path ever blocks the prompt.

Keyword matching strips fenced and inline code, URLs, absolute and relative paths (`plugins/kratos`, `kratos-dev/go`) and hyphenated compounds (`kratos-dev`, `kratos-bin`) before looking for a god name, so file references never trigger the skill; "Kratos, build X" and "ask Athena to …" still do.

`/kratos:recall` is the explicit manual path to the same handoff file — it reads `handoff.md` directly (with or without the binary) and works regardless of resume-phrase detection. Note recall presents the file uncapped, whereas the on-demand hook caps injected content at 8KB (`capUTF8Bytes`), so the two paths can differ for an unusually large handoff.

## Global Storage

Memory is stored globally at `~/.kratos/`:

```
~/.kratos/
├── memory.db            # SQLite database
├── sessions/<id>.json   # One state file per Claude Code session (keyed by its session_id)
└── sweeps/<id>.json     # Memory-sweep cadence marker per session
```

This allows memory to persist across all projects. Session state is per Claude Code session
(`session_id` from the hook payload), so concurrent windows never share or end each other's
session — the previous single `active-session.json` did exactly that.

## No Manual Setup Required

Since the plugin uses `hooks.json` with `${CLAUDE_PLUGIN_ROOT}`:
- Hooks are registered automatically when plugin is enabled
- No need to edit `~/.claude/settings.json`
- Works in any directory

## Manual Commands

You can still use the CLI directly:

```bash
# Set database path (or it uses global default)
export KRATOS_MEMORY_DB=~/.kratos/memory.db

# Get summary
kratos status

# Recall recent sessions
kratos recall

# View active session
ls ~/.kratos/sessions/
```

## Transcript Memory Sweep (`memory-sweep.cjs`)

Registered on `Stop` (`session-end.cjs` moved to `SessionEnd`, which fires once when the session
actually ends). Where Iris's inline memory capture only catches facts flagged during an Iris
mission, this hook is a session-wide safety net that fires periodically: `Stop` runs after every
assistant turn, and the hook keeps a per-session marker (`~/.kratos/sweeps/<session_id>.json`)
with the transcript byte offset already scanned plus human/assistant message counters. Once at
least 10 new human messages AND 25 new assistant turns have accumulated since the previous sweep,
it emits a sweep, resets the counters, and re-arms — up to 8 sweeps per session. It quietly injects
a one-sentence instruction for Claude via `hookSpecificOutput.additionalContext` (no `decision`
field, so no Stop-hook-error styling — see below) pointing at `references/memory-sweep.md`, the
full two-target protocol: (1) review the whole conversation for durable user facts (preferences,
habits, weak spots, corrections, working style — never project/task facts, never secrets), dedupe
against `kratos memory list`, and save at most 3 via `kratos memory add`; (2) identify corrections
the user made to a specific god-agent's finished work and save at most 2 as per-agent lessons via
`kratos feedback add --agent <god>`. Lessons are re-injected at that agent's next spawn by
`path-inject.cjs` (≤5, current-project first via `feedback list --prefer-project`; fail-open —
any error just drops the lessons block).

This hook used to emit `{"decision":"block","reason":<instruction>}`. Every Stop-hook block —
regardless of wording — renders as a red "Stop hook error: <reason>" in the transcript, so the
sweep now uses the quiet-continuation channel instead. That makes it advisory: Claude is expected
to follow the injected instruction, but nothing forces another turn the way `block` did.

`additionalContext` still renders as a visible "Stop hook feedback" line — there is no fully
invisible Stop channel. That's why the injected instruction is a single sentence (the wall of
protocol text lives in `references/memory-sweep.md`) and why the protocol tells Claude to run
the sweep with zero user-visible output: no narration, no closing 📝 note.

**Guards** — the hook allows the stop silently (no output, no injection) whenever any of these trip:

| Guard | Behavior |
|-------|----------|
| `stop_hook_active === true` | Already re-invoked because of this hook — never re-emit on a hook-blocked continuation |
| `KRATOS_MEMORY_SWEEP=off` | Opt-out (see below) |
| Fewer than 10 new human messages or 25 new assistant turns since the last sweep | Not armed yet — the marker is updated and nothing is emitted |
| 8 sweeps already emitted this session | Per-session cap reached |
| New transcript tail contains `IRIS COMPLETE` or `KRATOS WRAP COMPLETE` | An inline sweep already ran (Iris mission, `/kratos:wrap`) — counters reset, no double-sweep |
| Transcript file missing or unreadable | Fail open — never block blind |
| `kratos` binary unresolvable | No CLI, no sweep |
| `references/memory-sweep.md` missing | Partial install — no protocol, no sweep |

On a qualifying turn the hook writes the marker first (so a hung or interrupted sweep never
causes a repeat emission), prunes markers older than 7 days, then emits
`{"hookSpecificOutput":{"hookEventName":"Stop","additionalContext":"<sweep instruction>"}}`.

**Opt-out**: set `KRATOS_MEMORY_SWEEP=off` in your environment to disable the sweep entirely.
`session-end.cjs` and the other hooks are unaffected.

## Troubleshooting

**Hooks not running?**
- Ensure Kratos plugin is enabled: `kratos@kratos` in settings.json
- Check `~/.kratos/` directory was created
- Restart Claude Code after enabling plugin

**No data recorded?**
- Run: `kratos init` (binary at `${CLAUDE_PLUGIN_ROOT}/bin/kratos` or `~/.kratos/bin/kratos`)
- Rebuild if missing: `cd kratos-dev/go && make build`

**A gate never blocks?**
- Check the hook's stdout: a block must be `{"decision":"block","reason":"..."}` at the top level; anything else is treated as allow

**View hook errors:**
- Check Claude Code logs for hook execution errors
