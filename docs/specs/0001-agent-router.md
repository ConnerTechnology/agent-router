# Spec 0001: Agent router

Status: agreed with Thomas on 2026-12-13, including the six follow-up questions. Ready for build.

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
- Targeted shadow runs on close calls, such as parts with change-kind confidence between 0.6 and 0.7. Nobody has measured this, and it would skew the replay matrix unless the eval keeps those runs apart. The first retro decides.

### Pieces

- This repo, `ConnerTechnology/agent-router`, private, holds:
  - `route`, a Go command. It takes a part's short description, asks Jev, applies the routing file and its fallback, prints the builder and reviewers, and appends the decision to the log. Other subcommands record outcomes and compute the eval.
  - The global routing file, edited by hand.
  - A skill for the lead: how to split work, call `route`, dispatch each part, send it for review, record the outcome, track progress in GitHub, and release.
  - A retro skill: runs the eval, reads Entire transcripts of failed parts, and recommends a change to the routing file or none.
- nixos-config installs `route` and both skills on ct-conner-technology-dev, pinned to a release, like the other tools.
- pstack is not changed. It is a third-party plugin, and this sits beside it.
- Every builder runs pstack. Claude subagents get it from the managed plugin, and Codex and agy load its session-start mandate even when run headless (`codex exec`, `agy -p`), checked on 2026-12-13. pstack would have each worker start its own helper agents and review panels, which would spend more of that account's limit, repeat the lead's cross-family review, and credit the builder's model with work other agents did. So every builder's brief starts with `Read <path>/worker.md before anything else.`, the pstack delegate guide at that runtime's install path, then says the worker builds one part, starts no review panels of its own, and that review comes from the lead's reviewers. Reviewers and shadow builders get the same opening line.

### Routing

- Jev (TypeSafe) answers two questions per part in one call:
  - **Change kind** (choice): adds something that follows an existing pattern; rename, move or refactor with no behavior change; changes behavior in one place; changes behavior in several places that must all match.
  - **Risk** (score): low, medium, high. Risk is about the cost of a mistake: regressions, broken compatibility, security, data loss.
- The state sent to Jev is the part's short description only. No repo text, no spec.
- Below 0.6 confidence on change kind, the part goes to the fallback model.
- Below 0.6 confidence on risk, the part counts as high risk. The log marks these parts. A high rate means the risk descriptions need rewording, not a lower bar.
- Starting table:

  | Change kind | Builder |
  |---|---|
  | Adds something that follows an existing pattern | Claude Sonnet 5.5 |
  | Rename, move or refactor | `gpt-6.2-sol` |
  | Changes behavior in one place | `gpt-6.3-astra` |
  | Changes behavior in several places | Claude Opus 5.5 |
  | Fallback (confidence under 0.6) | Claude Opus 5.5 |

  Sol builds refactors because the project's tests grade a refactor well, which makes it the safe place to try another family. Sonnet is the alternative there.
- Reviewers come from a family other than the builder's. Low risk: none. Medium: one, the strongest model of another family. High: two, one from each other family.
- Gemini 4 Neon at high effort (`gemini-4-neon-high`) starts as a reviewer and in shadow runs only, until the data shows where it holds up as a builder. agy lists Neon, Carbon and Hydrogen with no descriptions, so Neon is a starting choice, and changing it is one line. The Orchestrator models are not used, because they pick a model internally and would hide what the eval measures.
- Effort follows risk. Low and medium risk use the model's default (medium). High risk uses high. The fallback is Opus at high. The routing file holds the effort per risk level, and the log records the effort used.
- The lead may override a route, only with a reason: `route override <id> --builder <model> --reason "<why>"`. The log keeps both the router's pick and the lead's, and the retro compares how each did.
- When an account hits its usage limit, its work goes to the Claude model for the same change kind, and the log records why.
- One global routing file lives in this repo. A project can add an override file in its own repo that changes only what differs. The eval reports per project, so an override is added only when the data shows a difference.

### Outcomes and eval

- Per part, the log records: whether the project's checks passed on the builder's diff, the number of fix rounds before the lead accepted it (0, 1, 2 or more), whether it was redone by another model, and later, whether it needed rework after merge.
- Success: checks pass and zero fix rounds.
- Shadow runs: on 1 in 5 parts, chosen by a fixed rule so the same log always gives the same selection, a second model builds the same part in a separate worktree. Its result is graded and never merged. Shadow runs fill in a replay matrix: which models succeed on which kinds of part.
- The shadow builder is the model from another family with the fewest shadow results for that change kind, at the same effort as the real builder. If its account is at its usage limit, the next least-tested model runs it. Jev does not pick shadows: the check has to be independent of the router it checks.
- Every fifth shadow-run part goes into a locked set that tuning never uses.
- The retro runs monthly. It reports success by change kind and model against two baselines: always Opus, and random routing. It recommends a routing change or none. Thomas approves any change, and the change must hold up on the locked set. Nothing updates itself.

### Records

- Entire records the transcripts of all three families (`claude-code`, `codex` and `antigravity` agents). Each log entry points to its Entire session. Transcripts explain a retro's recommendation. They never feed tuning directly.
- The decision log is one file per project on the VM. After each part it is pushed to that project's private Entire checkpoint repo, on its own branch. ctdev's goes to `ctdev-entire`. Each client repo gets its own private checkpoint destination, so client data stays with that client.
- The Jev API key is stored with sops-nix in nixos-config, as its PLAN.md step S4 describes. It is decrypted at boot into a file only `thomas` can read.

### Progress in GitHub

- A feature is a parent issue in the project's repo. It holds the agreed description of X. If the project uses milestones, the issue joins one.
- Each part is a sub-issue (`gh issue create --parent`). Labels give its change kind and risk. Its body names the builder and reviewers. The part's PR closes it.
- "How's it going?" is answered from the sub-issues, PRs, CI and the decision log.

## Design

### Flow for one feature

1. Thomas and the lead agree on X. The lead opens the parent issue.
2. The lead splits X into parts, each small enough to build and check on its own, in build order.
3. For each part, the lead runs `route decide` with the part's short description. `route` asks Jev, applies the routing file, and prints a decision. The lead opens the sub-issue from it.
4. The lead dispatches the builder, with the delegate brief described under "Pieces", in a fresh worktree on a new branch: a Claude subagent for Claude models, `codex exec -m <model>` for ChatGPT, `agy -p --model <model>` for Gemini. A shadow part also gets a second builder in its own worktree.
5. The project's checks run on the diff. Reviewers read the diff and the evidence. Fix rounds go back to the builder.
6. The lead reviews the diff itself, merges, and runs `route outcome`. The PR closes the sub-issue.
7. When all parts are merged: development build, Thomas tests, "ship it," production release, report.

### Decision record

One JSON line per part, appended by `route decide` and completed by `route outcome`:

```json
{
  "id": "2026-12-14-0007",
  "project": "ConnerTechnology/star-railroad",
  "feature_issue": 12,
  "part_issue": 15,
  "description": "Add a GET /files/{id}/status endpoint that returns the extraction state",
  "jev": {
    "model": "jev-1.14.0",
    "kind": "additive",
    "kind_probabilities": {"additive": 0.81, "refactor": 0.04, "behavior_one": 0.11, "behavior_many": 0.04},
    "kind_confidence": 0.81,
    "risk": "low",
    "risk_probabilities": {"low": 0.70, "medium": 0.25, "high": 0.05},
    "latency_ms": 240
  },
  "routing_file": "global@v0.1.0",
  "builder": "claude-sonnet-5-5",
  "effort": "medium",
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

`fallback` names why the builder differs from the table: `low_confidence`, `usage_limit`, or null. `override` holds the lead's pick and reason when it overrode the route, with `builder` still the router's pick.

### Routing file

TOML. It holds the change kinds with the text Jev reads for each, the builder per kind, the fallback model and threshold, the reviewer rules, and the shadow-run rate. A project override uses the same keys in a file at its repo root. A retro's recommended change is a PR to this file, so Thomas's approval is the merge.

## Verify before relying on it

- Entire's hooks fire for headless `codex exec` and `agy -p`.
- A separate branch in an Entire checkpoint repo does not disturb Entire's own storage. If it does, the log goes to a sibling private repo per project.
- `codex exec` and `agy -p` report a usage-limit error in a form `route` can detect.
- Jev returns the documented shape for these two questions, at the latency the docs claim, with the key from sops-nix.

## Build order

Each step ends in a check on real work.

1. sops-nix on the dev VM with the Jev key. Check: the key file exists at boot, readable only by `thomas`.
2. `route decide` with the routing file and the log. Check: ten real part descriptions from past Star Railroad and ctdev work get sensible decisions, and the log holds them.
3. The lead skill dispatching to all three families, on one small real feature, with GitHub issues. Check: each part's PR merges and closes its sub-issue.
4. `route outcome`, Entire across the three agents, and the log push. Check: one feature's log and transcripts land in its private checkpoint repo.
5. Shadow runs, `route eval` and the retro skill. Check: the retro produces a report and a recommendation from the data so far.
6. Package everything in nixos-config, pinned to a release.

## Open questions

None. The six follow-up questions were settled with Thomas on 2026-12-13 and are folded into "Decided" above.
