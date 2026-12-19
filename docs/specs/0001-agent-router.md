# Spec 0001: Agent router

ConnerTechnology/nixos-config, named below and in `eval/labels.jsonl`, moved with its history to `nixos/` in ConnerTechnology/cloud and was deleted on 2026-12-19. Its PR numbers survive in cloud's commit messages as `ConnerTechnology/nixos-config#N`.

Status: agreed with Thomas on 2026-12-13, including the six follow-up questions. Building.

Progress (2026-12-16): steps 1 to 4 and 6 done. Step 3's check was feature #13 (`route outcome`, `route override`, and a `route run` fix found on the way), built through the lead skill with Opus building and Astra and Neon reviewing; every part's PR merged and closed its sub-issue. Step 4's check: agent-router-entire holds the log on `agent-router/log` and the feature's Entire checkpoints beside it. Step 6: Thomas made this repo public (2026-12-13), after client details were rewritten out of its history. `route` v0.1.0 is released here, and nixos-config #24 and #25 install it and the lead skill plugin pinned to v0.1.0. Deployed and checked 2026-12-16: from a fresh shell in ctdev, `route` is the nix build and a new Claude session lists `agent-router:lead`. v0.1.1 (2026-12-16) adds the lead skill's "With poteto-mode" section: pstack stays on in the lead's session, only `route run` builds and reviews parts, and `poteto-agent` subagents do side work only. v0.1.2 (2026-12-17) lets agy reviewers read files (`read_file(*)`): a read outside the worktree, such as agy's own skill files, had ended Gemini reviews with no reply. nixos-config #31 installs it. Entire checkpoints and the decision log stay in the private ConnerTechnology/agent-router-entire, because transcripts hold whatever the agents saw. Step 5 is next.

## Why

Thomas works with a lead agent the way he would work with a tech lead. He describes what he wants built, they talk until both understand it, and the lead delegates the work to a team. He pays for three model families (Claude, ChatGPT through Codex, and Gemini through agy), but today only Claude does the work. One model working alone also has blind spots.

The agent router lets the lead send each part of the work to the model best suited to it, have models from other families review it, and record how each choice turned out. A periodic retro reads that record and recommends changes to the routing, or no change.

## Research behind the design

Read on 2026-12-13. The design follows these findings:

- Routing rarely beats the single strongest model on quality. Its gain is doing the same work with less of the strong model. Requesty's study of coding sessions on one codebase solved 120 of 129 tasks at 72% of Opus's cost, against 119 for Opus alone ([Requesty](https://www.requesty.ai/blog/routing-coding-agents-one-question-jev-decision-policy.md)).
- A router with no track record did worse than always using Opus. Giving it per-model results by task type improved it by 15% ([Agent-as-a-Router](https://arxiv.org/html/2606.22902)).
- The question that worked asks what kind of change the work is, not which model to use or what subject area it is in. The decision model never sees a model name. Subject-area questions looked good in tuning and failed on new tasks.
- A short description routes as well as a long spec. Extra context made routing worse and costlier, and repo text can steer the decision model.
- When the decision model is unsure, use the strongest model.
- Decide once per task and keep the decision. Asking again partway through predicted failure no better than chance.
- An automated loop that rewrote the routing question from per-task results overfit. Changes need a person and a held-out check.
- No source measured cross-family review or two models writing a spec together.
- TypeSafe's own guidance for Jev (its docs and agent skill, read 2026-12-13): Jev makes narrow judgments and code makes the decision, written as a truth table that gives every combination of answers an outcome. Ask one judgment per question. A Choice always picks an option, so pair it with a Noul that asks whether any option fits. Act on a Choice by the chosen option's probability, not its confidence. Read a Noul as yes at 0.7 and no at 0.3, and give the band between its own outcome. Jev can lean toward the first Choice option, so check with the options reversed. Retry 429 and 529 with backoff, and never read a failed call as an answer.

## Decided

### Working model

- Thomas talks to the lead. They go back and forth until X is understood. The lead then splits X into parts and routes them with no approval step from Thomas.
- Thomas can ask "how's it going?" at any time and gets an update. Updates are on demand only: nothing is posted on a schedule.
- Done means developed and released. When all parts are merged, the lead deploys a development build and tells Thomas where to try it. His feedback becomes more work. Production release waits for Thomas to say "ship it." The lead then releases, confirms the release is live, and reports X built. A project with no development environment still asks before production.
- The team records data as it works. A retro reads it and recommends changes. "No changes needed" is a valid retro outcome.
- The lead runs on Opus 5.5.
- Router goal: quality first. ChatGPT and Gemini are used where they are at least as good, and as independent reviewers. Work spreads across the three accounts only to stay under their usage limits. Claude has the most usage; Codex and Gemini have about half each.

### Version 1 scope

In: splitting work into parts, routing each part by change kind and risk, building each part in its own git worktree, cross-family review by rule, recording every decision and outcome, shadow runs, and the retro.

Deferred to version 2, until version 1's data shows whether they pay off:

- Two models writing and refining a spec before a part is built.
- Handing a stuck worker to a stronger model (the LoopRoute pattern, [arXiv 2611.25363](https://arxiv.org/abs/2611.25363)).
- Targeted shadow runs on close calls, such as parts with change-kind probability between 0.6 and 0.7. Nobody has measured this, and it would skew the replay matrix unless the eval keeps those runs apart. The first retro decides.

### Pieces

- This repo, `ConnerTechnology/agent-router`, public since 2026-12-13, holds:
  - `route`, a Go command. `route decide` takes a part's short description, asks Jev, applies the routing file and its fallback, prints the builder and reviewers, and appends the decision to the log. `route run` starts the decision's builder or one of its reviewers in a worktree (see "Worker runs"). `route eval` checks Jev's answers against the answer key (see "Checking the questions"). `route push` sends the project's decision log to its Entire checkpoint repo (see "Records"). `route outcome` records how a merged part turned out (see "Outcomes"). Other subcommands will compute the outcome eval for the retro.
  - The global routing file, edited by hand.
  - A skill for the lead (`plugin/skills/lead/SKILL.md`): how to split work, call `route`, dispatch each part, send it for review, record the outcome, track progress in GitHub, and release. It ships as the Claude Code plugin `agent-router`, from the marketplace at the repo root (`.claude-plugin/marketplace.json`).
  - A retro skill: runs the eval, reads Entire transcripts of failed parts, and recommends a change to the routing file or none.
- The NixOS config, `nixos/` in ConnerTechnology/cloud, installs `route` and both skills on ct-conner-technology-dev, pinned to a release, like the other tools.
- pstack is not changed. It is a third-party plugin, and this sits beside it.
- pstack is for Thomas and the lead only. Routed workers (builders, reviewers and shadow builders) run without it, so pstack does not shape the work between the lead and the routed agents (Thomas, 2026-12-13). pstack is not installed in Codex or agy, which are used only as routed workers (removed 2026-12-13; a headless run of each then listed no pstack skills). Claude keeps pstack for the lead, so each Claude worker run turns it off. pstack's skills and agents must be hidden as well as its session-start instruction, because a skill like typescript-best-practices triggers on its own.
- How a Claude worker runs without pstack (tested 2026-12-13, Claude Code 2.1.346). Today a managed settings file in nixos-config turns pstack on for every session, and managed settings win over everything else: no flag, environment variable or `--settings` value turns a plugin off for one session (Claude Code docs: settings, plugins/loading, plugins/org). `--safe-mode`, `--bare` and `--restricted` hide it but also drop the project's hooks, CLAUDE.md or the claude.ai login. So the fix is in nixos-config: managed settings stop turning plugins on, and Thomas's user settings turn them on instead (nixos-config #23, merged 2026-12-13; `~/.claude/settings.json` on the VM changed the same day). A worker run then passes `--settings` turning off pstack, the codex plugin and the `agent-router` plugin, which wins over user settings, and `PSTACK_SESSION_HOOK=off`. The codex plugin is off because it would let a Claude worker hand its work to Codex outside the routing; the lead plugin is for the lead only. Tested with copies of both files mounted in place: the lead's session listed pstack's 45 skills, 4 agents and its session-start hook; the worker's listed none of them, and the project's own hook still ran. Until that change is deployed, `route run` stops any Claude worker whose session loads one of these plugins, before the model does any work.

### Routing

- Jev (TypeSafe) gets one request per part. The state is `{"part": {"description": "<the part's short description>"}}`: no repo text, no spec. Every question names `part.description` in backticks. The request asks:
  - **Change kind** (Choice): adds something new; changes the code without changing what the software does, including work on tests and build checks only; changes how one existing feature, command or rule behaves; changes existing behavior in several places that must change together.
  - **A kind fits** (Noul, the Choice's companion): the part is one piece of work on code or configuration, not documents only and not a list of unrelated fixes.
  - **Hazards** (one Noul each): a mistake could lose or wrongly record stored data (`stored_data`); it handles secrets, credentials, authentication or permissions (`security`); it changes something other code, systems or users depend on (`shared_interface`); its result is not seen right away, such as a saved value or a setting that matters only after a restart (`hard_to_notice`); a mistake would be hard to undo (`hard_to_undo`).
  - **Existing behavior** (Noul): the part changes what something that already exists does for its users.
- Jev answers; code decides. A Noul at 0.7 or more reads yes, under 0.3 reads no, and between is unsettled. These are TypeSafe's starting thresholds.
- Builder: the change kind's builder, only when "a kind fits" is a yes and the chosen kind's probability is at least 0.6. Otherwise the fallback, with the reason in the log: `no_kind_fits` (a no), `kind_unsure` (unsettled, or the kind under 0.6), or `jev_error`. Confidence is not used: for a Choice it is a rescaling of the top probability.
- A high-risk part is always built by Claude Opus 5.5, whatever its change kind. The routing file sets this as `builder` under `[risk.high]`. When it replaces the kind's builder, the log's `fallback` is `high_risk`. A part that already fell back keeps its own reason, and its builder is Opus either way. The log keeps Jev's change kind, so the retro still sees what Jev read. Reviewers are picked against Opus. Thomas decided this on 2026-12-13: Jev sometimes reads a part that changes behavior in several places as an addition or a refactor and sends it to a cheaper builder, and for a high-risk part that is the costly mistake.
- Risk, with every combination covered:

  | Hazards | Existing behavior | Risk |
  |---|---|---|
  | any hazard yes | any | high |
  | no hazard yes, any unsettled | any | medium |
  | every hazard no | 0.3 or more | medium |
  | every hazard no | under 0.3 | low |
  | Jev failed | | high |

- Jev failures: a 429 (rate limit) or 529 (overloaded) is retried with exponential backoff from 250 ms, following `retry-after` when the response has one, for up to 4 attempts within the 10-second timeout. Any other failure, or running out of attempts or time, is a Jev error: the part gets the fallback and counts as high risk.
- Every question, option, criterion and threshold lives in the routing file, so one file holds everything to review.
- Starting table:

  | Change kind | Builder |
  |---|---|
  | Adds something that follows an existing pattern | Claude Sonnet 5.5 |
  | Rename, move or refactor | `gpt-6.2-sol` |
  | Changes behavior in one place | `gpt-6.3-astra` |
  | Changes behavior in several places | Claude Opus 5.5 |
  | Fallback (no kind fits, kind unsure, or Jev failed) | Claude Opus 5.5 |
  | Any kind at high risk | Claude Opus 5.5 |

  Sol builds refactors because the project's tests grade a refactor well, which makes it the safe place to try another family. Sonnet is the alternative there.
- Reviewers come from a family other than the builder's. Low risk: none. Medium: one, the strongest model of another family. High: two, one from each other family.
- Gemini 4 Neon at high effort (`gemini-4-neon-high`) starts as a reviewer and in shadow runs only, until the data shows where it holds up as a builder. agy lists Neon, Carbon and Hydrogen with no descriptions, so Neon is a starting choice, and changing it is one line. The Orchestrator models are not used, because they pick a model internally and would hide what the eval measures.
- Effort follows risk. Low and medium risk use the model's default (medium). High risk uses high. The fallback is Opus at high. The routing file holds the effort per risk level, and the log records the effort used.
- The lead may override a route, only with a reason: `route override --project <repo dir> --id <id> --builder <model> --reason "<why>"`, with `--reviewer <old>=<new>` to replace a reviewer or `--reviewer <old>=none` to drop one, in the same call when they must change together. The log keeps both the router's pick and the lead's, and the retro compares how each did (see "Overrides").
- When an account hits its usage limit, its work goes to the Claude model for the same change kind, and the log records why: Sonnet for `additive` and `refactor`, Opus for `behavior_one` and `behavior_many`. The lead records it with `route override`, reason `usage_limit`. A reviewer at its limit is replaced with `--reviewer <old>=<new>` by a model from a family other than the builder's and the other reviewers', or dropped with `--reviewer <old>=none` when no family is free.
- One global routing file lives in this repo. A project can add an override file in its own repo that changes only what differs. The eval reports per project, so an override is added only when the data shows a difference.

### Checking the questions

- `eval/labels.jsonl` is the answer key Thomas approved: 30 past part descriptions from a client project, ctdev and nixos-config, each with the change kind a person would give it (`none` when no kind fits), the risk, and why.
- A fixed rule splits it: rows whose id is divisible by 3 (10 rows) are held out, and the other 20 are the tuning set. Wording is tuned on the 20 only. The held-out rows run once, at the end of a tuning round, and that run is reported as it is. A change made after seeing held-out results is reported as such.
- `route eval --labels eval/labels.jsonl [--set tune|holdout|all] [--runs N] [--reverse-kinds]` asks Jev about each row with exactly the production questions. It prints each row's expected and routed change kind and risk, with the kind probabilities, "a kind fits" and every hazard. The summary gives kind accuracy, risk accuracy and, listed separately, risk under-calls: a label higher than the routing, the costly mistake. `--reverse-kinds` sends the change-kind options in reverse order, to check the first-option lean. `route eval` never writes the decision log.
- Tuning follows TypeSafe's rules. Change a wording only to make a definition clearer, never to get a particular row right. No criteria that name a test item, no clause per failing row, no thresholds fitted to rows. Compare wording variants as separate questions in one request over the same state, and read individual answers, not only totals. A row that stays wrong after a clear wording stays wrong.
- First round (2026-12-13, routing file v0.2.0, `jev-1.14.0`). Tuning set, 3 runs: kind 46/60, risk 33/60, no under-calls; with the options reversed, kind 45/60, risk 33/60. Held-out set, one run: kind 7/10, risk 6/10, one under-call (row 3).
- Before the repo went public (2026-12-13), client details were rewritten out of the whole history: the client project is named `client-app`, and rows 3 (held out) and 4 lost two client-specific phrases. Their kind and risk are unchanged. The first round above ran on the old wording.

### Outcomes and eval

- Per part, the log records: whether the project's checks passed on the builder's diff, the number of fix rounds before the lead accepted it (0, 1, 2 or more), whether it was redone by another model, and later, whether it needed rework after merge. `route outcome` records them (see "Outcomes").
- Success: checks pass and zero fix rounds.
- Shadow runs: on 1 in 5 parts, chosen by a fixed rule so the same log always gives the same selection, a second model builds the same part in a separate worktree. Its result is graded and never merged. Shadow runs fill in a replay matrix: which models succeed on which kinds of part.
- The shadow builder is the model from another family with the fewest shadow results for that change kind, at the same effort as the real builder. If its account is at its usage limit, the next least-tested model runs it. Jev does not pick shadows: the check has to be independent of the router it checks.
- Every fifth shadow-run part goes into a locked set that tuning never uses.
- The retro runs monthly. It reports success by change kind and model against two baselines: always Opus, and random routing. It recommends a routing change or none. Thomas approves any change, and the change must hold up on the locked set. Nothing updates itself.

### Records

- Entire records the transcripts of all three families (`claude-code`, `codex` and `antigravity` agents). Each log entry points to its Entire session. Transcripts explain a retro's recommendation. They never feed tuning directly.
- The decision log is one file per project on the VM. After each part it is pushed to that project's private Entire checkpoint repo, on its own branch. ctdev's goes to `ctdev-entire`, agent-router's to `agent-router-entire`. Each client repo gets its own private checkpoint destination, so client data stays with that client.
- Setting up a project, once:
  - `entire enable --agent <agent> --checkpoint-remote github:<owner>/<repo>-entire --absolute-git-hook-path --telemetry=false`, once each for `claude-code`, `codex` and `antigravity`, after creating the private checkpoint repo. Commit what it adds: `.entire/settings.json`, `.entire/.gitignore`, `.claude/settings.json`, `.codex/hooks.json` and `.agents/hooks.json`. agent-router was set up this way on 2026-12-13.
  - The main checkout must have `.codex/hooks.json`, so merge the setup before routing Codex work. Codex reads hooks from the repo's main checkout, not from the worktree it runs in. Tested 2026-12-13 (Codex 0.177.4, Entire 0.14.0): with the file only in the worktree, Entire never saw the Codex session; with it also in the main checkout, it did. `entire doctor` reports this as "Codex hooks: NOT ACTIVE IN THIS WORKTREE".
  - Codex must trust the repo: `[projects."<main checkout path>"] trust_level = "trusted"` in `~/.codex/config.toml`. Worktrees inherit it. agent-router's entry was added on 2026-12-13.
- How a run links to its transcript. The run record's `session_id` is Entire's session id for Claude and Codex. When the lead commits the builder's change, Entire adds an `Entire-Checkpoint: <id>` trailer and the ref `refs/entire/checkpoints/<shard>/<id>`, whose `0/metadata.json` names the session. `entire session info <session_id> --json` gives the session's `last_checkpoint_id`. Proven for Codex through `route run` on agent-router on 2026-12-13: run record session `01a270d3-…`, commit trailer `01M9RD76…`, and the same session in the checkpoint's metadata and in `entire session info`.
- `route push --project <repo dir>` pushes the decision log, run records included and run files not, to the checkpoint repo named in `.entire/settings.json` (`strategy_options.checkpoint_remote`, provider `github`). The branch is `agent-router/log`, because `entire clean` deletes branches named `entire/...`. The branch holds one file, the log, named as on the VM. Each push is one commit on top of the last.
  - It never forces. It fetches the branch and compares its file with the local log. If they are the same, it does nothing. If the remote copy is the start of the local log, it pushes a fast-forward. Anything else means another machine pushed or the local log was rewritten. It then pushes nothing and says how to compare the two. This machine's log is the source of truth, so a person decides.
  - It touches no other ref. Its working copy is a bare repo under the state dir (`agent-router/push/<project>.git`), never in the project. Losing it costs one fetch.
  - A project with no checkpoint remote, or a provider other than github, is an error.
- The Jev API key is stored with sops-nix in the cloud repo's `nixos/`, as its `nixos/PLAN.md` step S4 describes. It is decrypted at boot into a file only `thomas` can read.

### Progress in GitHub

- A feature is a parent issue in the project's repo. It holds the agreed description of X. If the project uses milestones, the issue joins one.
- Each part is a sub-issue (`gh issue create --parent`). Labels give its change kind and risk. Its body names the builder and reviewers. The part's PR closes it.
- "How's it going?" is answered from the sub-issues, PRs, CI and the decision log.

## Design

### Flow for one feature

1. Thomas and the lead agree on X. The lead opens the parent issue.
2. The lead splits X into parts, each small enough to build and check on its own, in build order.
3. For each part, the lead runs `route decide` with the part's short description. `route` asks Jev, applies the routing file, and prints a decision. The lead opens the sub-issue from it.
4. The lead makes a fresh worktree on a new branch and runs `route run --role build` there with the builder's prompt. `route run` starts the builder headlessly, with `claude -p` (pstack turned off, as described under "Pieces"), `codex exec` or `agy -p`. The builder leaves its change uncommitted; the lead commits it right after the run, so Entire links the commit to the builder's session. A shadow part also gets a second builder in its own worktree.
5. The project's checks run on the diff. The lead runs `route run --role review --reviewer <model>` for each reviewer, which reads the diff and the evidence and prints its findings. Fix rounds go back to the builder.
6. The lead reviews the diff itself, merges, and runs `route outcome`. The PR closes the sub-issue.
7. When all parts are merged: development build, Thomas tests, "ship it," production release, report.

### Decision record

One JSON line per part, appended by `route decide` and never rewritten. Reading a decision folds in the lines appended for it later (see "Outcomes"), so the record a reader sees looks like this:

```json
{
  "id": "2026-12-14-0007",
  "project": "ConnerTechnology/client-app",
  "feature_issue": 12,
  "part_issue": 15,
  "description": "Add a GET /files/{id}/status endpoint that returns the extraction state",
  "jev": {
    "model": "jev-1.14.0",
    "kind": "additive",
    "kind_probabilities": {"additive": 0.97, "refactor": 0.01, "behavior_one": 0.01, "behavior_many": 0.01},
    "kind_confidence": 0.96,
    "fits": 0.95,
    "hazards": {"stored_data": 0.10, "security": 0.04, "shared_interface": 0.20, "hard_to_notice": 0.35, "hard_to_undo": 0.08},
    "existing_behavior": 0.09,
    "latency_ms": 240
  },
  "routing_file": "global@v0.2.0",
  "builder": "claude-sonnet-5-5",
  "effort": "medium",
  "risk": "medium",
  "risk_fallback": null,
  "override": null,
  "reviewers": [],
  "fallback": null,
  "shadow": {"builder": "gemini-4-neon-high", "locked": false},
  "entire_sessions": ["..."],
  "outcome": {
    "checks_passed": true,
    "fix_rounds": 0,
    "redone_by": null,
    "rework_after_merge": null
  },
  "shadow_outcome": {"checks_passed": true, "fix_rounds": 1}
}
```

`jev` holds every answer Jev gave, and the model version that answered. `kind_confidence` is logged for the retro and never used for routing. `fallback` names why the builder differs from the table: `no_kind_fits`, `kind_unsure`, `jev_error`, `high_risk` (the part is high risk, so Opus builds it), `usage_limit`, or null. `risk_fallback` is `jev_error` when the risk did not come from Jev's answers, and null otherwise. `override` holds the lead's current picks when the lead overrode the route, and null otherwise; `builder` and `reviewers` stay the router's picks (see "Overrides").

### Worker runs

`route run --id <decision id> --role build|review [--reviewer <model>] --dir <worktree> --prompt-file <file>`

- It reads the decision from the project's log by id, so only the decision's picks run, with the lead's overrides folded in: the current builder for `build`, and one of the current reviewers for `review`. An unknown id, a reviewer the decision does not name, or a reviewer an override replaced or dropped is refused before anything starts.
- The routing file maps each model's family to its CLI and the exact arguments for each role, with the model, the decision's effort, the worktree and the prompt filled in. Only the global routing file sets these, and the models and their families: a project override, which lives in the repo the workers edit, may set neither.
- Permissions. A Claude builder edits files and runs commands inside Claude Code's sandbox, which can write only the worktree and cannot be bypassed. A Codex builder runs in Codex's `workspace-write` sandbox. Neither can write the git directory (Codex keeps `.git` read-only on purpose), so builders leave their change uncommitted and the lead commits it after review. Entire's git hooks run on that commit. Reviewers are read-only: Claude gets read tools and `git diff`, `log`, `show` and `status`; Codex runs in its `read-only` sandbox; agy runs in plan mode, which refuses edits, with `--sandbox`, and is allowed the same four git commands through `--settings`, which applies to that session only and is never saved. Headless agy refuses any command it was not told to allow. No run asks for permission. The allowed git commands can still write (`git diff --output=<file>`, or a diff program named in an environment variable), so `route run` does not rely on them alone: before a reviewer starts it notes the worktree's HEAD and every changed or untracked file `git status` lists, with a hash of each one's content, and checks them again when the reviewer ends. Any difference fails the run, for every family, and the error names what changed.
- Output. It prints the worker's final message, writes the CLI's full output to a run file beside the log (`runs/<project>/<id>-<role>-<model>-<time>.log`), and appends a run record to the log: the decision id, role, model, effort, worktree, start and end time, status, the CLI's exit code, the session id (Claude's `session_id`, Codex's `thread_id`, agy's `conversation_id`; for Claude and Codex this is Entire's session id), the run file, and `denied`: the tool calls the CLI refused the worker, such as `Bash: git status`, when there were any. Run records have `"record": "run"` and no `id`, so they never take a decision's id.
- Failed runs. A run fails when the CLI exits nonzero or reports an error. It also fails when the worker gives no final reply, or only blank space, for any family; a Codex message marked as commentary is a progress note and does not count as the reply. A review fails when the CLI refused the reviewer any tool call, even though the CLI still says the run succeeded: Claude lists these in its result's `permission_denials`, Codex marks the command `declined`, and agy lists `denied_actions`. A build with refused tool calls does not fail, since the builder may have worked around them: route prints a warning on stderr and keeps them in the run record. A review also fails when the reviewer changed the worktree (see "Permissions"). The error, and a last line route adds to the run file, say why: no final reply, the refused tool calls by name, or what changed in the worktree. That reason comes first, so it is kept when the CLI's own error runs to several lines.
- Exit codes. 0 when the worker finished, 1 when it failed, 3 when the account is at its usage limit (status `usage_limit`: the lead re-routes to the Claude model for the same change kind), 4 when a Claude worker loaded pstack (`forbidden_plugin`), 5 when the CLI is not signed in (`auth_failed`).
- Usage limits are recognized from each CLI's own error text, kept as a pattern in the routing file: Claude's `rate_limit_event` with status `rejected`, or "You've hit your limit"; Codex's "You've hit your usage limit" or "Usage limit reached"; agy's "You've reached your quota limit", "You have exhausted your quota on this model" or `RESOURCE_EXHAUSTED`. These strings come from the CLIs' binaries. No usage limit has been seen live yet.

### Outcomes

`route outcome --project <repo dir> --id <decision id> --checks-passed <true|false> --fix-rounds <n> [--redone-by <model>] [--rework-after-merge <true|false>]`

- The lead runs it after merging a part. It finds the log from the project's origin remote, as `route decide` does.
- The log stays append-only. `route outcome` never changes the decision line. It appends an outcome line, `{"record": "outcome", "decision": "<id>", ...the fields given..., "recorded_at": "<time>"}`, with only the fields given on the command line. Like run records, outcome lines have no `id`, so they never take a decision's id.
- It can run again for the same decision. Each run appends another line, and the later line wins for each field it sets. A field it does not set keeps its earlier value. So weeks after the merge the lead can record `--rework-after-merge true` alone, without repeating the rest. A field cannot be set back to null.
- It refuses, and appends nothing, for an unknown decision id, a negative number of fix rounds, a `--redone-by` model the routing file does not name, and a first outcome that lacks either `--checks-passed` or `--fix-rounds`. The log stays locked from reading the decision to appending the line, so two first outcomes cannot both pass.
- Reading a decision, as `route run` and `route outcome` do, folds the later lines into it. `outcome` starts from the decision line's (all null) and takes each of the decision's outcome lines in log order. `entire_sessions` gains the session id of each of the decision's run records, in run order, each once, skipping runs that reported none.
- It prints the folded decision as indented JSON, as `route decide` does.

### Overrides

`route override --project <repo dir> --id <decision id> [--builder <model>] [--reviewer <old>=<new> ...] [--reviewer <old>=none ...] --reason "<why>"`

- The lead runs it when a pick cannot or should not run: the model's account is at its usage limit, its CLI is not signed in, or the lead knows something the router could not. One call can change the builder and any number of reviewers, and needs at least one of them. `--reviewer <old>=<new>` replaces a reviewer; `--reviewer <old>=none` drops it, for when no family is free to take its place. `--reason` is required.
- Everything one call asks for applies at once, and the rules are checked on the picks that result, not one change at a time. This matters for a high-risk part, where the builder and the two reviewers already hold all three families: moving the builder to a reviewer's family is legal only when the same call moves that reviewer out of it, for example `--builder gpt-6.3-astra --reviewer gpt-6.3-astra=claude-sonnet-5-5`.
- The log stays append-only. `route override` never changes the decision line, so its `builder` and `reviewers` stay the router's picks. Each call appends one override line, `{"record": "override", "decision": "<id>", "builder": "<model>", "reviewers": [{"old": "<model>", "new": "<model>"}, ...], "reason": "<why>", "recorded_at": "<time>"}`, leaving out `builder` or `reviewers` when the call did not change them. A dropped reviewer has `"new": null`. Override lines have no `id`.
- Reading a decision folds its override lines in log order into `override`: `builder`, the builder now (the router's until an override replaces it); `reviewers`, the reviewers now, with each replacement in its old reviewer's place and each dropped reviewer gone; and `changes`, one entry per override line with its `builder`, its `reviewers` (old and new, `new` null for a drop), `reason` and `recorded_at`. Keeping the router's picks on the decision and the lead's in `override` lets the retro compare the two. `route run` starts only the picks in `override` when it is set, and refuses a reviewer an override replaced or dropped.
- It refuses, and appends nothing, for an unknown decision id or another project's decision; a `--reviewer` whose old model is not a current reviewer, a reviewer named twice, or one replaced with itself; a new builder that already builds the part. Then it checks the picks the whole call would leave: each is a model the routing file names, the builder's family has a `build` CLI and each reviewer's a `review` CLI, no reviewer is from the builder's family, and no two reviewers share a family. If any fails, nothing is written. The checks start from the current picks, with earlier overrides folded in, and the log stays locked from reading the decision to appending the line.
- The models and their families come only from the global routing file, as the CLIs do: a project override may not set `models`. So `route decide`, `route override` and `route run` always agree on what family a model is in.
- It prints the folded decision as indented JSON, as `route outcome` does.

### Routing file

TOML. It holds every question Jev is asked, with its instructions, options and true and false criteria; the thresholds that read the answers; the builder per kind; the fallback model; the builder for high-risk parts; the reviewer rules; and the shadow-run rate. Loading it rejects unknown keys, a hazard the code does not know, a missing criterion, and a question that does not name `part.description`. A project override uses the same keys in a file at its repo root, except `clis` and `models`, which loading it rejects. A retro's recommended change is a PR to this file, so Thomas's approval is the merge.

## Verify before relying on it

- Entire's hooks fire for headless `agy -p`. agy is not signed in on the dev VM, so this is untested. Codex is proven (see "Records"): it needs `--dangerously-bypass-hook-trust`, which `route run` passes, a repo Codex trusts, and `.codex/hooks.json` in the main checkout.
- A Claude build through `route run` links to its Entire session. Headless `claude -p` was proven to record outside `route run`, but `route run` stops Claude workers until the nixos-config plugin change is deployed.
- A separate branch in an Entire checkpoint repo does not disturb Entire's own storage. Tests show `route push` leaves other refs alone, and Entire pushes only `refs/entire/checkpoints/*`. No Entire checkpoint has been pushed to `agent-router-entire` beside the log branch yet. GitHub made `agent-router/log` the default branch there because it was the first. If the two clash, the log goes to a sibling private repo per project.
- `route run` detects a real usage limit for each CLI. The patterns come from the CLIs' binaries and have not been seen live.
- A Gemini review through `route run`. agy was not signed in on the dev VM on 2026-12-13, so the agy path is tested only with a fake CLI.
- A Claude build with pstack off end to end on the dev VM, which needs the nixos-config change above. It was tested in a mount namespace that simulates the change.
- Jev returns the documented shape for these questions, at the latency the docs claim, with the key from sops-nix.

## Build order

Each step ends in a check on real work.

1. sops-nix on the dev VM with the Jev key. Check: the key file exists at boot, readable only by `thomas`.
2. `route decide` with the routing file and the log. Check: ten real part descriptions from past client and ctdev work get sensible decisions, and the log holds them.
3. `route run`, then the lead skill dispatching to all three families, on one small real feature, with GitHub issues. Claude workers need the nixos-config pstack change (see "Pieces") before this check, and agy must be signed in. Check: each part's PR merges and closes its sub-issue.
4. `route outcome`, Entire across the three agents, and the log push. Check: one feature's log and transcripts land in its private checkpoint repo.
5. Shadow runs, `route eval` and the retro skill. Check: the retro produces a report and a recommendation from the data so far.
6. Package everything in the cloud repo's `nixos/`, pinned to a release.

## Open questions

None. The six follow-up questions were settled with Thomas on 2026-12-13 and are folded into "Decided" above.
