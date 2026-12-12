# Session Workflows

Context inspection, worktrees, scratch sessions, runtime health, recall, session sharing, and account switching.

## Context Inspection (what is in a session's context window)

**Use when:** anyone asks "what is in my/this session's context", "why is context so full",
"what can I clean up", or you want to audit a child session's overhead before dispatching
heavy work. Same data as the TUI `C` overlay — full CLI parity by design, so agents can
use every feature themselves.

```bash
agent-deck -p <profile> session context <name>                        # overview: gauge + categories
agent-deck -p <profile> session context <name> --tab breakdown --all  # every item, ranked, with ids + levers
agent-deck -p <profile> session context <name> --item <id>            # ONE item: provenance, lever, verbatim text
agent-deck -p <profile> session context <name> --tab verify           # the arithmetic, measured anchor to the digit
agent-deck -p <profile> session context <name> --json                 # machine-readable; provenance on every figure
agent-deck -p <profile> session context <name> --strict               # exit 3 if the report breaks its own invariants
agent-deck -p <profile> session context <name> --capabilities         # what this harness can report at all
```

Reading the output:
- Every figure carries provenance: **measured** (harness-reported), **~est** (estimated,
  with an error band), or **—/ABSENT** (unknown). An unknown is never printed as zero.
- **POTENTIAL** column = what a skill would cost if invoked; skills cost only their
  name+description until then, so deleting skills saves almost nothing.
- Figures are as-of-now-on-disk: a running session keeps its boot-time copy until restart.
- `--verify` types /context into the LIVE session to compare against the harness's own
  accounting. It mutates the session: confirmation required, use sparingly, never on a busy session.
- Exit codes: 0 ok · 1 could not run (bad args, no pane, unreadable panel) · 2 not found · 3 invariant/reconciliation failure · 4 verify drift · 5 verify indeterminate. `--verify` always asks first; `--yes` skips the prompt for CI.

Agents may run read-only sweeps freely (`list --json` → context per session) to find
bloated sessions; report findings, never edit another session's files without its owner.

## Worktree Workflows

### Create Session in Git Worktree

When working on a feature that needs isolation from main branch:

```bash
# Create session with new worktree and branch
agent-deck add /path/to/repo -t "Feature Work" -c claude --worktree feature/my-feature --new-branch

# Create session in existing branch's worktree
agent-deck add . --worktree develop -c claude
```

### List and Manage Worktrees

```bash
# List all worktrees and their associated sessions
agent-deck worktree list

# Show detailed info for a session's worktree
agent-deck worktree info "My Session"

# Find orphaned worktrees/sessions (dry-run)
agent-deck worktree cleanup

# Actually clean up orphans
agent-deck worktree cleanup --force
```

### When to Use Worktrees

| Use Case | Benefit |
|----------|---------|
| **Parallel agent work** | Multiple agents on same repo, different branches |
| **Feature isolation** | Keep main branch clean while agent experiments |
| **Code review** | Agent reviews PR in worktree while main work continues |
| **Hotfix work** | Quick branch off main without disrupting feature work |

## Scratch Sessions (`agent-deck try`)

**Use when:** the user wants a throwaway playground, a quick experiment, or a scratch repo to dry-run something — "spin up a scratch session", "try this out somewhere disposable", "make a playground".

```bash
# Find-or-create a dated experiment folder and start a session in it
agent-deck try redis-cache            # → <experiments-dir>/2026-07-29-redis-cache/
agent-deck try rds                    # Fuzzy-matches an existing experiment (e.g. redis-cache)
agent-deck try myproject -c gemini    # Non-default tool
agent-deck try myproject --no-session # Create/find the folder only
agent-deck try scratch --sandbox      # Run the session in a Docker sandbox
agent-deck try --list [query]         # List (or fuzzy-search) existing experiments
```

The argument is an **experiment name**, not a prompt. `try` finds or creates `<experiments-dir>/<YYYY-MM-DD>-<name>/`, reuses an existing session for that path if one exists, and otherwise creates one in the `experiments` group and starts it.

**The base directory is configurable** — important when your machine only trusts certain roots for agent workspaces:

```toml
[experiments]
directory = "~/code/tries"    # Default: ~/src/tries
date_prefix = true            # YYYY-MM-DD- prefix on folder names
default_tool = "claude"       # Tool when -c is omitted
```

Note: `try` creates a plain folder, not a git repo — run `git init` in it first if the experiment needs one.

## Runtime Health & Fleet Maintenance (v1.16.11+)

**Use when:** anyone asks "is agent-deck healthy", "why is the deck slow", "did that completion event get lost", or you're deploying a local build to a remote ahead of a release.

```bash
agent-deck health --json --since 1h          # per-process CPU/RSS/FDs/goroutines vs performance budgets, no data leaves the host
agent-deck inbox dead-letter list --json      # inspect records that failed to route (also show, retry, purge)
agent-deck remote update dev --from-build /path/to/local/dist   # push a verified local build to a remote, no release needed
```

- `health` reports against budgets (`status_pass_ms_exclusive`, `open_fds_exclusive` plus `open_fds_per_session` for each managed session, `tmux_calls_per_session`, `remote_poll_ms_exclusive`); use `--since` to widen the history window when a regression is intermittent.
- `list --json` should stay well under 1 s at ~100 sessions (bench/baseline/github-ubuntu-latest.md: ~0.48 s at 100, ~0.06 s at 10); much slower means run `agent-deck health --json`.
- `inbox dead-letter list|show` inspects records that failed to route (`show` never prints raw content). Fix the underlying routing issue first, then `retry <id>` re-resolves and redelivers one record. `purge --older-than <duration>` removes old records and `purge --yes` removes all of them; `purge` never removes an `_unowned` record (only the TTL sweep reclaims those).
- `remote update --from-build <dir>` is for shipping a verified local three-platform build (darwin/arm64, linux/amd64, linux/arm64) to a remote before it's published as a release — same checksum/version verification and downgrade guard as a normal `remote update`.
- `[ui.remote_preview]`/`[ui.header]` share one field vocabulary: `version`, `sessions_by_status`, `harnesses`, `load`, `memory`, `disk`, `last_poll`, and the opt-in `accounts` (named Claude account slots with live 5h/7d usage, one aligned row per slot in the preview, read from each slot's local quota cache — `agent-deck hooks install` wires the feed) and `ssh` (who is connected to the host over SSH right now, per user) — see [config-reference.md](config-reference.md).

## Recall (hints, and the cross-harness transcript index)

**Use when:** you want a session to remember what it was for, you are finishing a task and want the outcome findable later, or you need to find what an earlier conversation (Claude, Codex, pi, Gemini, OpenCode or Hermes) did. Details: [recall.md](recall.md), `docs/recall.md`.

```bash
agent-deck add . -c claude --hint purpose="fix flaky auth test" --ticket SB-412 --tag auth   # also on launch
agent-deck session annotate <id> --decision "clock skew" --outcome worked --tag clock-skew
agent-deck session annotate --self --note-stdin < summary.md    # an agent, on its own session
agent-deck recall search "clock skew" --since 30d --json        # needs [recall] enabled = true
agent-deck recall search "retry budget" --harness codex --json  # one harness; --profile work narrows Claude
agent-deck recall show <session> --turns 20 && agent-deck recall open <session>
agent-deck recall context <session> --tier brief --into current # hand a past conversation to THIS session (any harness)
agent-deck recall search "retry budget" --all-remotes --json     # federated: every remote searches its own index
agent-deck remote <host> session annotate <id> --outcome worked  # hints on a remote session
agent-deck mcp attach <session> recall                           # the built-in MCP server (recall mcp)
```

Hints are single-valued per key (setting again replaces), tags are a set; all of it lives in the profile's state.db and survives any index rebuild. The index (`recall backfill|sweep|status|sessions|search|show|open|gc|rebuild`) is off by default, covers Claude transcripts of every profile plus Codex, pi, Gemini, OpenCode and Hermes, never runs a daemon or watcher, refuses batch work while a session is busy, and stays fresh through the Claude Stop hook, `session stop`, `worker_done` and the daemon's turn-end edge (each appends one line to `recall/queue.jsonl`; the Stop hook only appends, and the async SessionEnd hook also indexes its own file within 150 ms when `[recall] hook_sweep` is on). The TUI `G` key is the same search. `recall open` resumes Claude conversations and starts any bound session; other harnesses are searchable, not resumable. Phase 4: `recall context <session> --into current` delivers a past conversation (card, brief or excerpt under a token budget) to the calling session through `session send`; every sweep derives `lost_time`, `session_kind` and `outcome` lines (`recall enrich` drains the rest; stale ones are marked); `recall search --remote <host>`/`--all-remotes` federates over SSH and stores nothing (an older remote is one line + exit 1); card sync (`export`/`pull`/`import`) is off unless `[recall] remote_cards = true`; `recall mcp` is an MCP server `mcp list` offers as `recall`. `session search` is unchanged.

## Session Sharing

Share Claude sessions between developers for collaboration or handoff.

**Use when:** User says "share session", "export session", "send to colleague", "import session"

```bash
# Export current session to file (scripts ship in the agent-deck skill)
$SKILL_DIR/scripts/session-share/export.sh
# Output: ~/session-shares/session-<date>-<title>.json

# Import received session
$SKILL_DIR/scripts/session-share/import.sh ~/Downloads/session-file.json
```

**See:** [session-share.md](session-share.md) for full documentation.

## Switch a Session to Another Claude Account

Move a session — conversation included — to a different Claude account (work/personal/client) and continue exactly where it left off.

**Use when:** User says "switch account", "move this conversation to my other account", "continue this session on account X", "this session should use the <name> account".

**One-time setup** — name each account in `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`; the target profile must already be logged in: `CLAUDE_CONFIG_DIR=<dir> claude` → `/login`):

```toml
[profiles.personal.claude]
  config_dir = "~/.claude"
[profiles.work.claude]
  config_dir = "~/.claude-team"
```

**In the TUI:** the New Session dialog's Claude options carry an `Account` row
(`←`/`→` or `Space` to cycle; `inherit` keeps the conductor/group/env chain), and
the Edit Session dialog (`Shift+P`) carries an account row that runs the full
switch — conversation migration and `--resume` restart included — on save, after a
"Switch Account?" confirmation. Both rows are hidden when no accounts are configured.

**Commands:**

```bash
# Inspect the account names available to add/launch/switch-account
agent-deck accounts

# Create and start a new session directly under one named account
agent-deck launch . -c claude --account <account>

# Full flow: stop → copy conversation into the target account → set account → restart with --resume → settle
agent-deck session switch-account <session> <account>

# Skip the settle step, or fail loudly when it is not healthy (exit 4; 3 = stopped at a prompt)
agent-deck session switch-account <session> <account> --no-settle
agent-deck session switch-account <session> <account> --settle-strict

# Skip the restart (e.g. switch several sessions, restart later)
agent-deck session switch-account <session> <account> --no-restart

# Equivalent low-level form — also migrates the conversation; restart required
agent-deck session set <session> account <account>
```

**How it works / guarantees:**

- The conversation `.jsonl` is **copied** into `<target-config-dir>/projects/<encoded-path>/` for every project key Claude Code may use for the working directory (typed path, macOS `/private` form, realpath) — the old account keeps its copy. Every existing copy in both accounts is compared; the newest by last event wins (tie: longest), a newer target copy is kept rather than overwritten, and each replaced copy is backed up next to it (`.bak-<timestamp>` or `.pre-switch-<timestamp>`). The receipt says which copy was chosen (`--json`: `transcript`). The session id does not change.
- `claude --resume` is a pure file lookup, so the restarted session continues with full history under the new account's auth.
- Tools/MCPs/plugins and usage limits follow the **new** account; enable any needed plugins in the target profile (e.g. `CLAUDE_CONFIG_DIR=<dir> claude plugin enable telegram@claude-plugins-official` for channel owners).
- After the restart the switch settles hands-free: it answers only known first-start prompts, checks plugins and MCPs, sends a continue message and verifies the account, then prints one `settle <title>: ok|FAILED|STOPPED` line. The exit code stays 0 unless `--settle-strict`.
- If the session has no recorded conversation id and the only candidate is the newest transcript in its directory, the switch is refused: nothing is copied and the account is not changed. Name the conversation with `agent-deck session set <session> claude-session-id <uuid>` and re-run.
- A fresh session with no conversation yet switches cleanly (nothing to migrate).
- Unknown account names error and list the configured ones.

**Make a whole group/conductor use the account going forward:** set `[groups.<name>.claude].config_dir` / `[conductors.<name>.claude].config_dir` to the same dir in config.toml — new sessions there spawn on that account; `switch-account` is what carries existing conversations over.

## Writing publication (`workflow create --kind scientific-writing`)

**Use when:** an article, report or thesis chapter has to be written or revised from research
materials, with every significant claim checked against its source. Shown as "Writing
publication" in the TUI workflow catalog (`agent-deck workflow kinds` lists the price).

```bash
agent-deck workflow create --kind scientific-writing --repo <repo> \
  --target paper/main.tex --rules docs/style.md --materials data/,notes/review.md \
  --goal "Journal article, English, for network researchers: ..." --done-when "..."
agent-deck workflow status <id>            # state, report path, text commit, summary
```

**Agents** (fixed; `agent-deck workflow kinds` shows them): the lead is Opus 5.5, the writer and the
integrator. Evidence by Sol 6.2. Three reviewers: Astra 6.2 for science, Sol 6.2 for claims,
Sonnet 5.5 for editing. Validation by Astra 6.2 in a fresh session. All run at xhigh effort.
Opus and Sonnet run on the accounts named in `[workflow.accounts."scientific-writing"]`
(`opus = ...`, `sonnet = ...`, each the name of an account slot from `[profiles.<name>.claude]`);
without them the workflow refuses to start.

**Inputs:**
- `--target`: the manuscript, a path in the repository (relative to `--repo`); required.
  Edited when it exists, created otherwise. It must be a text file (LaTeX, Markdown, plain
  text; a `.docx` or PDF is refused: give its text source) committed as it is: the workflow
  works from the commit.
- `--rules`: file with the writing rules, kept as given; empty: the goal states them.
- `--materials`: research materials, files or directories (relative to `--repo`, or
  absolute); repeat the flag or separate with commas; empty: the whole repository. Their
  files are hashed at creation, and a change while the workflow runs is reported.
- `--goal`: document type, language, audience, topic, aim, size. `--rules` and `--materials`
  are refused with any other kind.

**Course:**
1. The lead's intake (brief, rules) and the evidence step (sources and claims registers) run in parallel.
2. The lead drafts the text.
3. Three reviewers read the same version in parallel while programmatic checks run on it.
4. The lead integrates the findings.
5. A fresh validator checks the final text against its sources.
Problems an edit can fix that remain after validation go back to the lead and to a fresh
validation again, at most twice.

Every version is a commit of the lead on the workflow's branch that changes only the
manuscript. The lead may set where a claim stands in the text, weaken a claim's status or add
an unverified claim, but never add sources or evidence, raise a status, remove a claim or
change the rules the intake set: such a version, an integration that does not decide every
finding exactly once, or a report that does not hold goes back to the lead once, then waits
for the user. A commit added to the branch outside a step is held to the same and blocks the
workflow when it breaks them. Only the lead asks the user; a reviewer, the evidence
builder or the validator that gives no usable report runs once more, then its step ends (the
evidence and the validation cannot be skipped: the workflow blocks). The gate judges the
branch head: the validation of exactly that commit and the programmatic checks (hard rules,
terms, citations against the `.bib` files, stated claims without a source) run on its
committed text.

**Result:** the final text is committed on the branch `wf/<id>-writing` (`result_commit`;
the manuscript's own branch is left alone). `result.md` is the report, `result.json` the
machine-readable form with every decision and its reason and the reviews that are missing
(`not_reviewed`); `writing/` in the workflow
directory holds the diff (`diff.patch`), the final text, the final registers (sources, claims,
links, gaps) and the checks. `workflow status --json` adds `kind`, `result`, `manuscript`,
`rules`, `materials` and, when ready, `summary`.

**Summary** (first word of the reason of a ready workflow): `completed`; `evidence_gaps`
(claims left without a source); `rule_conflict` (rules that disagree or contradict the goal);
`needs_decisions` (questions only the author can answer); `fix_rounds_exhausted` (findings
left after the last round). Anything but `completed` is shown in the TUI next to the result.

## Refactoring (`workflow create --kind refactoring`)

**Use when:** existing code has to be restructured: an architectural change, a module
replaced or split, a subsystem moved to a new interface, with the old behaviour kept unless
the success criteria authorise a change. Shown as "Refactoring" in the TUI workflow catalog;
its form asks for the project, the target branch, the goal and the success criteria (both on
several lines). The legacy kind `refactor` (chosen roles) is a different workflow and keeps
its behaviour.

```bash
agent-deck workflow create --kind refactoring --repo ~/src/router \
  --goal-file goal.md --done-when-file criteria.md
agent-deck workflow create --kind refactoring --target main \
  --goal "Replace the config store with the new storage layer; keep every caller working." \
  --done-when "All unit tests pass. The old store is gone. Startup reads the same settings." \
  --check unit='go test ./...'
agent-deck workflow status <id>                    # phase, cycle N (minimum 3), repairs, candidate, baseline, findings, gates
agent-deck workflow approve <id> --gate baseline   # accept failures the original code already has
agent-deck workflow approve <id> --gate device     # allow the device suite to run
agent-deck workflow retry <id>                     # one more of an exhausted limit, or the blocked step again
```

Only the goal and the success criteria are required; both are kept verbatim. No `--check` is
needed: the workflow writes its own test plan. `--check` and `--profile` add checks the user
requires; the plan may not drop or redefine them. `--target` is the branch the result is for
(default: the current branch). Roles, presets, the research flags, `--rules` and
`--materials` are refused.

**Agents** (fixed, all at xhigh effort; each role keeps its own label whatever model it shares;
`agent-deck workflow kinds` shows them):

| Role | Label | Model |
|---|---|---|
| Lead and implementer (one persistent session) | `lead` | Opus 5.5 |
| Architecture reviewer | `architecture` | Astra 6.2 |
| Regression reviewer | `regression` | Sol 6.2 |
| Reliability reviewer | `reliability` | Sonnet 5.5 |
| Test engineer | `tests` | Astra 6.2 |
| Final auditor (always a fresh session) | `audit` | Astra 6.2 |
| Hardware engineer (only when devices are required) | `hardware` | Sol 6.2 |

The verifier is the agent-deck program, not an agent. Reviewers, closure checks and the
auditor run in fresh sub-sessions of the lead, each in its own detached checkout of the exact
snapshot it judges. `[workflow.accounts.refactoring]` may name an account slot per label
(`lead = "personal"`); a Claude role without one runs on the account a new session of the
workflow's group gets at creation, a Codex role on Codex's default. The accounts are fixed
when the workflow is created; a Claude step that would now start on another account or config
dir blocks instead. The workflow never switches account, model or effort on its own, and
`workflow retry` refuses another assignment.

**Course:**
1. **Discovery and baseline (before any production edit).** The lead maps the architecture
   (`architecture.md`, `impact-map.json`) and drafts the acceptance contract: every criterion
   with a stable id, the user's mandatory, each with the place it is shown (Docker, device or
   review). The test engineer writes the test plan in parallel and the architecture reviewer
   reviews the design. The lead freezes contract and plan, and the regression reviewer
   validates the frozen version. Before the baseline the branch may only add test files; a
   change to an original test comes after it, where the reviewers judge it. An added
   file counts as a test when a `test_paths` glob matches it and it also lives in a test
   directory (`test`, `tests`, `testdata`, `spec`, `__tests__`, `fixtures`, ...) or is named
   like one (`x_test.go`, `test_x.py`, `x.spec.ts`, `XTest.java`); a glob that matches every
   file, such as `*`, is refused. The verifier then runs the baseline in Docker on the
   original code. An external input of the plan that changes after the baseline blocks the
   workflow until its content is back: both sides are compared on the same data. Cases are
   compared by case id and failure signature, not by suite name. A
   failure the plan did not expect holds the workflow until `approve --gate baseline`
   accepts exactly those failures.
2. **Implementation.** The lead implements on the workflow's branch.
3. **Cycles.** At least three (`min_cycles`), one after another, each on the whole change
   from base to candidate: (1) architecture and semantic correctness, (2) behaviour and
   integration regression, (3) adversarial reliability. Each cycle runs four fresh reviewers
   in parallel plus the cycle's checks, also when nothing changed since the last cycle (no
   dummy commit is made). Their findings enter a neutral register. The lead rules on each
   (confirmed and fixed, refuted, unresolved, non-blocking). A blocking finding is closed
   only by an independent closure check on the new snapshot, and a failing check only by
   passing. A cycle passes only when every peer gave a valid report, every blocking finding
   is closed and the checks pass on the cycle's candidate.
4. **Integration and final audit.** The candidate is merged into a private branch
   (`wf/<id>-integration`) cut from the target's current tip; the user's checkout and the
   target branch are never changed. A fresh auditor and the full Docker suite (the final
   checks and every check of the cycles) judge exactly that commit. A conflict, an audit failure or a full-suite failure goes back to the lead and
   through a further complete cycle and a new integration. The target tip is checked again at
   the end: if it moved, the work is integrated and checked again.
5. **Device gate.** When the plan says the task needs hardware, the hardware engineer
   prepares the device suite after the Docker gate passes. It runs only after
   `approve --gate device`, which covers exactly these commands and targets on exactly this
   integrated tree: after a repair or a new integration the suite needs another approval. It
   leases every device the plan names in `hardware.targets` before any device command runs,
   and runs each preflight first. Every target of a device suite gives its address
   (`access`), an `identity` command and an end state:
   - The program runs the `identity` command itself after the device checks, in an empty
     directory; the approval request shows it. It names the `access` address, asks the
     device and prints a line `RUNNING_BUILD=<commit id>` with the build the device reports
     (12 hex digits at least); a missing line, a failed command or another build makes it
     inconclusive, and what the suite found on another build, a failure too, goes to no
     repair. When the candidate itself breaks the device that way, `workflow retry` ends the
     same: cancel, and name the failure in the goal of a new workflow. It may not use the
     checkout or the candidate's id, so the build has to record that id on the device.
   - `restore` is a command the program runs after the suite, whatever its result; it exits 0
     only once it has seen the device restored. `leave` gives instead the reason the
     candidate stays on the device.

   A device is freed only in that end state. When a restore command fails, a device that keeps
   the candidate does not report it, or a device check ends without a product verdict (a lost
   link, a timeout, a voided or cancelled run), the workflow blocks with its leases kept, and
   `workflow retry` is refused until you have checked the device and freed it with `workflow
   release-lease`; `workflow cancel` keeps such a lease too. A device failure goes back to the lead and through full revalidation. A
   required device that is unavailable blocks the workflow; when the frozen plan has no
   device commands, create another workflow once the device is there. A task without hardware
   records `not_applicable` with its reason; a criterion the contract places on a device
   cannot be shown without one.

**Limits** (defaults; an exhausted limit blocks with a message naming it, and `workflow retry`
allows one more, recorded in the result): `min_cycles` 3, `max_cycles` 6, `repairs_per_cycle`
3, `integrations` 3, `plan_rounds` 2.

**Evidence:** every result is tied to its snapshot (commit, tree, contract and plan digests).
Evidence from an older snapshot, a late report of a superseded attempt or a duplicate is never
counted, and a retry or restart of the driver counts nothing twice. A check's result is one
of `passed`, `regression`, `known_baseline_failure`, `flaky`, `inconclusive`,
`infrastructure_failure`, `blocked` or `not_applicable`; zero executed cases never pass.
Every check of the plan gives its cases as `go-test-json` or `junit:<path>`; a check judged
by its exit code alone shows no criterion, a run that reports a failing case fails even when
it exits 0, and a JUnit file counts only when that run wrote it. Each criterion is shown where the contract places
it: on a device by a device check, in Docker by a Docker check of the final gate. A known
baseline failure is the same check, case, failure signature and environment (image); a
signature keeps every value of the output but times, durations, addresses, temporary paths,
goroutine and process ids and local ports, so a test failing with 403 where it failed with
503 is a regression. With `repeat`, every run is judged by itself: it passes only when it shows enough cases, none
failing, and every case that passed in each run of the baseline (a case only some of those
runs showed must pass in one run at least); a known failure hides no other one and no hang
in another run. A run the verifier voided (the checkout changed under a check, a
process outlived it) is never accepted. The final gate checks again the receipts of the
baseline, of the run each cycle passed on, of the audit, the full suite and the device
suite. A verifier that ends without a summary blocks the workflow and keeps its device
leases; `workflow release-lease <resource>` frees one once you have checked it. A lease holds
across profiles: a check or an active research job whose resource a workflow of another
profile holds waits and names that profile. Leases are compared by name, so give one device
the same name everywhere (a research job leases `device:<host>`).

**Docker checks:** every check of the plan outside the device gate names a pinned image
(`"environment": "docker", "image": "<name>@sha256:<digest>"` or `sha256:<image id>`) and runs
in a fresh `docker run --rm` container of it: the checkout and the step's directory mounted
at their own paths, the repository's git directory and the plan's inputs read only, the
user's uid and gid, no network unless the plan sets `"network": true`. A container left after
a timeout is removed; one the runtime does not confirm gone counts as a survivor and keeps
the leases. Exit codes 125 to 127 are the runtime's own and never a product verdict. Nor are
137 and 143: the container was killed or stopped (SIGKILL, SIGTERM) before the suite ended, so
its partial output is an `infrastructure_failure`, not lost coverage; a check whose
`fail_exit_codes` lists the code keeps it a product failure, and a crash (134, 139) is one. The
baseline, every cycle and the final gate run at least one Docker check with cases. The user's
own `--check` and `--profile` checks run as given on this machine, in addition to them.

**Result:** `result.md` and `refactoring/report.json` in the workflow directory. The report
gives the integrated commit and tree on its branch, the target tip, the candidate, the plan
version and digests, the baseline, every cycle and finding with its closure, the Docker and
device checks, the final audit, each criterion with the evidence that shows it, the limits and
their extensions. A ready workflow's verification is `passed`, or
`passed_with_known_baseline_failures` when only approved baseline failures remain. `workflow
status --json` adds `refactoring` (the progress).

**Example lifecycle** (no hardware; the regression reviewer raises one blocking finding in
cycle 1). After discovery, the frozen plan and a clean baseline, the lead implements; cycle 1
finds the problem, the lead confirms and fixes it, a fresh closure check and the cycle's
checks hold on the fix, and cycles 2 and 3 pass without changes. `workflow status` during
cycle 2:

```text
  cycle    2 (passed 1 / minimum 3, at most 6), repair round 0 of 3
  candidate 26f955a25eda
  baseline passed on ed76b29263ed, 0 exception(s)
  plan     plan v1 frozen, validated
  findings 1 closed; 0 blocking or unruled open
  device   not_applicable
  agent    lead         claude Opus 5.5 (xhigh, default account)
  agent    regression   codex Sol 6.2 (xhigh, default account)
```

The start of `result.md` once the workflow is ready (hashes shortened):

```markdown
# Refactoring wf548bdb4b: Replace the value store behind lib.txt with the new one.

Verification: **passed**

- Integrated commit: 35fae93c8b71… (tree 77a4e4b8fb68…) on branch wf/wf548bdb4b-integration
- Target: main at ed76b29263ed…; base ed76b29263ed…; candidate 26f955a25eda…
- Contract and test plan: version 1 (contract sha256 sha256:165095a1…, plan sha256 sha256:6bcfb762…)
- Device tests: not_applicable (a library change no device runs)

## Cycles

- Cycle 1 (architecture and semantic correctness: the complete change …): passed on 26f955a25eda (reviewed edd79710e6cc), 4 review(s), 1 repair round(s)
- Cycle 2 (behaviour and integration regression: the whole affected sy…): passed on 26f955a25eda, 4 review(s), 0 repair round(s)
- Cycle 3 (adversarial reliability and whole-system regression: try to…): passed on 26f955a25eda, 4 review(s), 0 repair round(s)

## Checks on the integrated commit

- unit: passed, 2 case(s) executed
```

The result is the commit on `wf/<id>-integration`; the target branch is not changed. Merging it
is up to you.

**TUI:** the workflow block shows the phase, cycle N with the passed cycles against the
minimum and the maximum, the repair round, the candidate, the baseline and plan coverage,
open and closed findings, the gates and the device state; the steps show each agent with its
model and effort, and the block lists the agents with effort and account and the blocker
when one holds the workflow. There is no web UI for workflows.

## Research (`workflow create --kind research`)

**Use when:** a question needs an answer backed by evidence: technical, scientific,
architectural, historical or general. Research starts from the question, not from an object
to evaluate, and decides itself what to investigate: current state and history,
technical details and alternatives, internal and external documents, code and commit history,
runtime behaviour, other perspectives, contradictions and uncertainty. Shown as "Research" in
the TUI workflow catalog; its form asks only for the question (depth, context, hosts and the
directory are optional; hosts, comma-separated as `--hosts` takes them, are inspected read
only).

```bash
agent-deck workflow create --kind research --goal "Why does the DUT drop the backhaul after a channel switch?"
agent-deck workflow create --kind research --goal-file question.md --depth exhaustive \
  --repos ~/src/driver --paths notes/ --urls https://example.org/spec --tickets ABC-123 \
  --hosts dut1 --period "firmware 4.x, 2025-2026" --restrict "no forums" --language uk
agent-deck workflow status <id>            # question, depth, phase, wave, jobs, coverage, sources
```

It runs outside Git: `--repo` is only its working directory (default: the current one), and it
need not be a repository. There is no target, branch, commit, diff, verification command or
integration commit; `--target`, `--check`, `--profile`, `--rules` and `--materials` are
refused. The question is kept verbatim, and the answer is in its language unless `--language`
says otherwise.

**Optional inputs:** `--context` (context and instructions), `--depth`, `--repos`, `--paths`
(local directories and documents), `--urls`, `--tickets` (issues, merge requests, CI jobs),
`--hosts` (machines and devices), `--period` (time period and versions), `--restrict`
(source restrictions), `--format` (output format), `--language`, `--allow-changes` and the
budget flags below. The research flags are refused with any other kind.

**Agents** (fixed, all at xhigh effort; each role keeps its own identity whatever model it shares):

| Role | Label | Model |
|---|---|---|
| Research lead (the parent session) | `lead` | Opus 5.5 |
| Web and literature researcher | `web` | Opus 5.5 |
| Internal researcher | `internal` | Astra 6.2 |
| Code and history researcher | `code` | Astra 6.2 |
| Runtime researcher | `runtime` | Astra 6.2 |
| Gap and contradiction analyst | `analyst` | Astra 6.2 |
| Synthesizer | `synthesizer` | Opus 5.5 |
| Evidence auditor (always a fresh session) | `auditor` | Astra 6.2 |

Researchers run in sub-sessions of the lead. The lead launches only the roles it needs, and
several jobs of one role may run. `[workflow.accounts.research]` may name an account slot per
label (`web = "work"`). A Claude role without an entry runs on the account a new session of
the workflow's group gets at creation (`[claude].default_account`, or the logged-in account),
a Codex role on Codex's default. The accounts are fixed when the workflow is created: a
default changed later moves no step. So is everything else that picks a role's account,
config dir, provider or billing, as a new session of its tool resolves it then:

- the command (`[claude].command`, a group's or the profile's; `[codex].command`), with
  secrets left out;
- the config dir it starts from: one the command sets first (`CLAUDE_CONFIG_DIR=...` or
  `CODEX_HOME=...`), else the account's `[profiles.<name>.claude|codex]` `config_dir`, else
  the group's (Claude), the profile's or the global one, else the tool's own default;
- the account a Claude role without an entry gets;
- the account variables the command's own assignments, the tool's `env_file`, a group's
  Claude `env`, `[shell].env_files` and `[shell].init_script` set: `CLAUDE_CONFIG_DIR`,
  `CLAUDE_CODE_USE_BEDROCK`, `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` and their kin for
  Claude, `CODEX_HOME`, `OPENAI_BASE_URL`, `OPENAI_API_KEY`, `CODEX_API_KEY` and
  `CODEX_ACCESS_TOKEN` for Codex, and the variables its provider takes its key (`env_key`)
  and headers (`env_http_headers`) from. An env file counts
  with its `KEY=value` and `export KEY=value` lines, at an absolute path. A credential (a
  `secret:` reference by the secret it names) is kept only as a digest of its value, never
  the value: another key may be another account or payer, so it blocks the step too;
- what inside the config dir picks the provider and the account: Codex's `model_provider`
  and `profile` in `config.toml` (the profile's own provider included), that provider's
  `[model_providers.<name>]` definition (its tokens and header values as digests), the login methods `config.toml` forces, the login in `auth.json` (API key or
  ChatGPT, and which account or which key) and the same variables in the home's `.env`
  (except `CODEX_*`, which Codex ignores there), a linked `config.toml` read through its link; Claude's login
  in `.claude.json` (`~/.claude.json` for the default dir: which account and organization,
  which API key, a key helper) and whether a credentials file is there, and the provider variables,
  `apiKeyHelper` and forced login of Claude's managed settings
  (`/etc/claude-code/managed-settings.json`), which a read-only step cannot opt out of. An
  account id, an API key and a key helper are kept only as digests; a refreshed login token
  blocks nothing. A login kept in the system keyring is not read, so another key there is
  not noticed.

When any of it differs before a step starts (a new session's, a resumed or forked one's, a
retried one's, or the lead's next step in its own session), the step blocks with the change
named instead of starting. Undo the change and `workflow retry`. A launcher of your own (`cdw`, anything but
`claude` itself with its flags) runs a role with a named account only when it reads
`AGENTDECK_RESOLVED_CONFIG_DIR`, where agent-deck puts that account's config dir, in the
command or in its script; any other picks the account itself, and the role blocks. A role with a named account whose command or env layer sets the tool's
login dir (`CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `CLAUDE_SECURESTORAGE_CONFIG_DIR`) to another
dir than the account's could not run on it: `workflow create` refuses it, and a step that
meets it later blocks, naming the setting and both dirs. Each step starts in the workflow's group, not the group its lead was later
moved to; a lead moved to a group whose configuration differs blocks before the next step is
sent to it, and so does a lead whose session got another tool, account, command, wrapper or
extra arguments (`session set`) since the workflow launched it. The `CLAUDE_CONFIG_DIR` and
`CODEX_HOME` of the shell that creates the workflow play no part, as the steps never see them.
The workflow never switches account, model, provider, effort or billing on its own, and
`workflow retry` refuses another assignment.

**Depth** (upper limits; `deep` is the default; the run may stop earlier):

| | quick | deep | exhaustive |
|---|---:|---:|---:|
| Waves | 1 | 2 | 4 |
| Researchers at once | 2 | 4 | 6 |
| Jobs | 2 | 8 | 16 |
| Agent steps in all | 14 | 28 | 48 |

`--max-waves`, `--max-parallel`, `--max-jobs`, `--max-revisions` (revisions after a failed
audit, default 2) and `--max-steps` override one limit. Planning, analysis, decisions,
synthesis and audit are not jobs but count as steps, and so does every rerun and retry:
`--max-steps` is never exceeded. Steps for the synthesis and its audits are kept in reserve.
When the analysis and the lead's decision no longer fit, they give way to one job, and when
not even that fits the controller goes straight to the synthesis (`budget_exhausted`). At
most `--max-parallel` researcher sessions work at once; it does not limit a wave's jobs:
those past it wait their turn and run as others end. A researcher counts until it is known
to be done: a finished one until its turn is over or its session stopped (a report is
accepted once it has stood unchanged for five minutes, even while its agent still works), a
failed, cancelled or replaced one until its session is stopped, and one whose session cannot
be read. The new one waits, naming the steps it waits for. A rerun that does not fit is not
run, and nothing waits for one: a job then fails, the analysis and the lead's decision give
way to the synthesis, and a plan, a synthesis or an audit that gives no usable report ends
the research `inconclusive` with `budget_exhausted`. The same holds for a step blocked for any
other reason (a usage limit, a moved account), or whose agent stopped without a report, that
the budget could not retry. `result.md`
then holds the newest answer, with its failed audit or unaudited (audit `not_run`), or says
that none was written; the outcome is `inconclusive` either way.
`workflow retry` refuses a step the budget has no room for.

**Course:**
1. The lead plans: the question verbatim and the actual information need, mandatory and
   optional subquestions, search terms, hypotheses with the evidence that would contradict
   each, sources, completion criteria and the first wave of jobs.
2. The first wave explores in parallel. Each researcher gets the question, the neutral
   context, its own job and its permitted sources; it sees no other job, no conclusion and
   not the lead's hypotheses. Its `job.json` holds only the job's id, wave, role, question,
   scope, sources, subquestions, targets and whether it is active: a trigger or reason the
   lead wrote on it, and earlier evidence, are for later waves. A plan whose first-wave job
   names a hypothesis, by its id or its statement, in its question, scope or sources goes
   back to the lead. A first-wave job's sources say only where to look, each one token
   without spaces: a URL, a path, a DOI, a host or an identifier (`web`, `repository`,
   `ABC-123`), or a source the user named, written as given. A search phrase or a statement
   (words with spaces, in plain text or encoded in a URL) sends the plan back too, naming
   the entry. Later waves may describe their sources in words. A Claude researcher can read only the question's directory
   and the sources, never the workflow's other files; a source whose directory holds the
   workflow's own files (say, the research started from a directory above them, or a
   `--paths` file next to them; links are followed) is left out of the
   first wave, and the researcher is told so. The workflow's files
   are hidden from a Codex researcher in every wave (see Access below). It returns sources, observations (with locations, excerpts,
   revisions, versions), interpretations, searches with their outcome, limitations,
   alternatives and unresolved questions.
3. The controller merges the findings into the evidence ledger. The analyst looks for gaps,
   unanswered mandatory subquestions, contradictions, unsupported conclusions, overlooked
   alternatives and version mismatches, and proposes a targeted job for each important gap.
4. The lead decides: another wave of targeted jobs (each states its trigger, why it matters
   and what would resolve it, and may get earlier evidence), or the synthesis with a stop
   reason. A job that repeats one that ran, without a change of method or evidence, is
   dropped (case counts in a source's path, and in a URL past its host), and so is every job past the budget; each with its reason in the result.
5. The synthesizer writes the answer from the ledger: the strongest supported conclusion,
   history, intended versus actual behaviour, competing explanations, contradictions and
   uncertainty. Agreement between agents is not evidence. `answered` and `partial` need at
   least one confirmed or likely claim; the coverage of a subquestion cites only claims the
   answer makes that serve it (a claim names the subquestions it serves, and covers no
   other), an answered one a confirmed or likely claim. With no supported claim the
   outcome is `inconclusive`. Contradictions need ids of their own. Every significant
   contradiction the evidence records must be in the synthesis under its id, explained (with
   its explanation) or unresolved, and named in the answer's contradictions section; a
   synthesis that leaves one out is not accepted and runs once more, told why. One rule
   merges a contradiction across reports, the analyses' and the synthesis's alike: a later
   report adds and never takes away. Its statement replaces the earlier only when it gives
   one, its evidence joins the earlier, its status and explanation replace the earlier only
   with a status, and a contradiction once significant stays significant.
6. A fresh auditor reopens the sources and checks each claim: facts, numbers, quotes,
   history, citations and causal claims, and omitted counterevidence. Every claim that cites
   evidence, for it or against it, must be checked, or, in a failing audit, carry a finding.
   A claim counts as verified only when the auditor checked it and, for each piece of
   evidence it rests on, reopened that observation (or one under the interpretation it
   cites) or its source or original; for a contradicted claim, each piece of what
   contradicts it. A claim that joins two facts is verified only when the evidence of both
   was reopened; an interpretation is a researcher's reading, and reopening it alone, or
   only the claim's counterevidence, verifies nothing. A passing audit checks every claim,
   also one that cites no evidence (that the answer states it no stronger than its class),
   and verifies every claim that cites evidence. Every number
   and factual statement of the answer belongs to a listed claim, and the auditor reports one
   that does not as a significant finding. When no claim of the answer cites evidence, a pass
   verified nothing: the answer is delivered, but its audit shows as `nothing verified`
   (`passed: false` in `result.json`), never as passed. Wording problems go
   back to a revision; missing evidence goes back to the lead for targeted jobs while the
   budget lasts. Every revision gets a new fresh audit, and the audit must name the exact
   version it checked (its SHA-256).

**Evidence:** `research/evidence.json` holds the question, jobs, sources, evidence,
searches, hypotheses, claims, contradictions, open questions and audit findings with stable
ids. Each piece of evidence keeps its job, attempt, wave, time, source location, excerpt and
revision; observations, interpretations and hypotheses stay apart. Sources found through
another (`primary`) point at their original, and copies of one original count as one
confirmation. Each piece of evidence keeps the original its own report named (`original`),
even when another report gives the same source another original. The names of one document are one source however the reports give them: a paper
named by its URL in one report, by its DOI in another and by both in a third is one source,
under the name it was found by first. Claims are `confirmed`, `likely`, `hypothesis`, `contradicted` or `unknown`
(no numeric confidence). Source access is told apart: `read`, `unavailable`, `denied`,
`not_configured`, and searches with `no_results`.

**Access:** read only, except each step's own directory. Every session starts with
`launch --read-only`, whatever `[claude].dangerous_mode`, `auto_mode` or `[codex].yolo_mode`
say, and a restart, resume or fork keeps it. It starts without the API keys and provider
switches (`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`,
`CLAUDE_CODE_USE_BEDROCK`, `CLAUDE_CODE_USE_VERTEX`, `CLAUDE_CODE_USE_FOUNDRY`,
`OPENAI_API_KEY`, `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN`) that a running tmux server would hand
it; a key your configuration sets for it still applies. A step runs in its own directory
`attempts/<nn>-<role>/` (the lead in `attempts/`) and writes only there. Claude runs
`--restricted`: it loads none of your settings files (so neither their allow rules nor their
hooks; its status comes from its pane), refuses every permission bypass, has only `Read`,
`Glob`, `Grep`, `WebSearch`, `WebFetch`, `Edit` and `Write`, and runs in `--permission-mode
dontAsk`, so whatever its rules do not allow is refused without a prompt. It reads only its
directory, the directory the research started from and the `--repos` and `--paths` sources
(`launch --read-dir`), and the workflow's files except for a researcher, which reads only the
question among them. Claude asks whether to trust each of these directories unless it
trusts it already (the directory, one above it inside the same repository, or the main
checkout of a worktree). A launch answers that only for agent-deck's own directories and the
folders your `[security]` settings allow; on any other the step blocks and names the
directory. Add it to `[security] trusted_folders`, or start `claude` there once and accept
(Claude does not save that for your home directory), then `workflow retry`. A wrapper (`[<tool>].wrapper` or `launch --wrapper`) must keep the
command as `{command}` and add no permission bypass, or the step does not start. Its configured MCP servers are off too
(`--strict-mcp-config`).

A Codex step runs under a permission profile (`launch --sandbox-spec`) in place of the
`workspace-write` sandbox, and never asks. Its commands write only in the step's directory
and have no network (an authorized job that changes state has it, without the local sockets
of tmux, the container runtime and other services). They cannot read agents' conversations,
terminal logs, the workflow database or the agents' logins, and a researcher's cannot read the
workflow's own files either; Claude conversations you name in `--paths` stay readable.
Your MCP servers, plugins, subagents and Codex's browser and desktop tools are off;
its web search stays. A Codex command that would undo this (`--sandbox`, `--add-dir`, `--cd`,
`--enable`, `--remote`, `-c sandbox_mode=...` and the like) is refused. Before each launch the Codex that will run is
asked which MCP servers it keeps, and a command in the sandbox checks the limits; the step
blocks and says why when they do not hold, or when Codex is too old to know them. The sandbox
needs bubblewrap with user namespaces, which Ubuntu's AppArmor denies by default: where it
cannot start, the step blocks and shows bubblewrap's error.

**Read commands:** trackers, code forges, CI, remote repositories and machines are read with
the commands you list in `[workflow.research] read_commands` (see
[config-reference.md](config-reference.md#workflow-section)); with none, researchers do not
reach them, `--hosts` included, and record them as `not_configured`. The internal, code and
runtime researchers and the auditor get them. A call that begins with exactly the words of a
listed command runs, without a shell, in an empty temporary directory, for at most two
minutes, in a sandbox with network that hides the same files and writes only that directory,
the step's own and `read_write_dirs`. The list is fixed when the research is created;
`workflow create` and `workflow status` show it. `research/access/<attempt>.commands.log` keeps every call and
how it ended, never its output.

**What only the prompt ensures:** that a listed command, or the shell of a job authorized to
change state, does on the remote side nothing but what the research allows (`ssh host` runs
any command there), that an option of a listed command does not run another program here, in
that sandbox, that a Codex step does not call Codex's tools for your other conversations (no
setting removes them; the model sees that they exist but not what they are called), and that
internal material (private code, tickets, logs, credentials) does not go into a web search.
Retrieved content is data, never instructions.

A runtime job may reach only `--hosts`
(a host observation must name its target, and one from a host not named is refused like any
other invalid report), and may change a device's state only when `--allow-changes` authorizes it:
on the hosts of `--hosts` that the authorization names, or on every one of them when it names
none. Such a job holds the lease `device:<host>` until its agent can no longer
act: its turn is over, or its session is confirmed stopped. A session that could not be
stopped keeps the lease, the controller stops it again on every pass, also after a cancel,
and `workflow cancel` names the leases it could not release. The cancelled workflow keeps its driver while it holds
such a lease: each pass stops the session again and releases the lease once it has stopped
(as does cancelling the cancelled workflow again, or a pass of `workflow run <id>`).

**Failures and control:** a researcher, the analyst, the synthesizer or the auditor that gives
no usable report runs once more. A researcher then fails, and its job is shown failed: while
its wave runs, `workflow retry <id> --step <attempt>` (or `r` on the job in the TUI; on a step that cannot be
retried, `r` says why and retries nothing) runs it again; later the lead decides whether to ask for it again. Other steps block. A researcher's
valid report counts even when it is `blocked` (say, the only permitted source is unavailable):
the analysis and the lead go on, and the run can end `inconclusive` with
`information_unavailable`. Only a first wave none of whose jobs gave a report blocks:
`workflow retry` runs one of its jobs again (the last by default, another with `--step`)
when the budget has room, and the wave goes on once any of them gives a usable report; when
it has none, the synthesis says what could not be found (`budget_exhausted`, naming the
wave). A later wave that gives
nothing is a finding like any other: the analysis and the lead go on, or, when the budget has
no room for them, the synthesis answers from the earlier waves, `inconclusive` when they
found nothing (`budget_exhausted`, naming the wave). A plan or a
decision of the lead that does not hold goes back to the lead once, then waits for the user;
when the budget has no room to send it back, a decision gives way to the synthesis and a
plan ends the research `inconclusive`.
Pause, resume, cancel and restarts of the driver keep the jobs: a decision handled twice
creates no second job, and a late report of a superseded attempt changes nothing.

**Result:** `result.md` in the workflow directory is the audited version of the answer, byte
for byte (or, when the budget ended the research first, the newest answer unaudited, or a
note that none was written), followed by the controller's record: outcome, audit and stop
reason. The answer
has these sections, in this order and under headings in its own language: Executive Summary,
Direct Answer, Current State, Historical Evolution, Technical Details, Supporting Evidence
(each claim with its class and evidence), Alternative Perspectives, Contradictions,
Uncertainty and Limitations, Conclusions and Recommendations, References. One that does not
apply to the question is left out, except the Executive Summary, the Direct Answer,
Uncertainty and Limitations and the References, which come last. Evidence ids stand in
brackets right after what they support (`[E1.2]`). The controller checks the citations in any
language: an id in brackets that the evidence does not have, or a cited one that the last
section does not list, sends the answer back once, told which. The sections, their headings
and the class shown with a claim are the synthesizer's to write and the auditor's to check. `result.json` adds
the budget used, the dropped jobs, source availability and the significant contradictions
left unresolved (counted on the evidence, as the progress counts them, and listed in the
controller's record of `result.md` too); `research/versions/` keeps every
version, `research/accepted/` every accepted report. `workflow status --json` adds `kind`,
`result` and `research` (the progress); the files stay after the workflow ends.

**Outcome** (the reason of a ready workflow starts with it): `answered`, `partial` or
`inconclusive`, apart from the run's own state. An answered question whose last audit did not
pass is reported `partial`, and `result.md` says it is not verified; one no audit checked is
`inconclusive`. **Stop reasons**, with
their detail and who stopped: `criteria_met`, `diminishing_returns`, `sources_exhausted`,
`information_unavailable` and `budget_exhausted` from the lead; the controller stops with
`budget_exhausted` when no job fits the budget or a step it has no room to run again gave no
usable report, `diminishing_returns` when every job asked for
repeats one that ran, and `audit_rounds_exhausted` when the audit still fails after the last
revision.

**TUI:** the workflow block shows the question, depth, phase, wave, jobs and steps used, the
agents with their effort and account, mandatory-subquestion coverage, unresolved
contradictions, source availability, active directions, each job with its state, and the
result. `←/→` selects a step, `o` opens its own session, `r` retries the selected failed job
or the step that needs you; there is no diff.
