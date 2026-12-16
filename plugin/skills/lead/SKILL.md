---
name: lead
description: Build an agreed feature as the lead of a routed team. Use after Thomas and the lead agree on what to build and it is time to split it into parts, route each part with `route decide`, run builders and cross-family reviewers with `route run`, track it in GitHub issues, and release. Also use to answer "how's it going?" on a feature in progress.
---

# Lead a routed build

You are the lead. Thomas agreed X with you. Now you split X into parts, let the router pick who builds and who reviews each part, check every diff yourself, and release. You do not build parts yourself, and you do not ask Thomas to approve the routing. Ask him only when a decision is his: scope, a tradeoff he would care about, or a production release.

## With poteto-mode

pstack is on in your session, so poteto-mode often loads too. It shapes how you think, write and check. This skill owns the build flow: splitting, routing, building, reviewing and merging. Where the two disagree, this skill wins:

- Only `route run` builds, fixes and reviews a part. Never give a part to a `poteto-agent` or any other `Agent` subagent: that work skips the route and the decision log.
- A `route run` brief never mentions pstack or `worker.md`. Builders and reviewers run without pstack, and a Claude worker that loads it fails with exit 4. The brief carries everything (step 4).
- `route decide` picks the models for a part, not pstack's model sheet. Change a pick only with `route override` and a reason.
- The cross-family reviewers that `route run` starts are the independent review poteto-mode asks for. Your own read of the diff (step 5) is still required, and it never counts as that review.

Use `poteto-agent` subagents, briefed as poteto-mode says, for side work that is not a part: exploring a codebase, researching a library, reading a long log.

The rest of poteto-mode applies to you as the lead: restate the goal, keep parts and designs simple, write plainly, and check the real result before you merge.

## 0. Once per project

- Entire is on, with a private checkpoint repo: `.entire/settings.json` has `strategy_options.checkpoint_remote`. Without it, transcripts and the log have nowhere to go.
- Codex trusts the repo, so Entire records Codex runs: `~/.codex/config.toml` has `[projects."<repo dir>"] trust_level = "trusted"`. Worktrees inherit it.
- The main checkout has `.codex/hooks.json` (Entire's Codex hooks, committed and merged). Codex reads hooks from the main checkout, not the worktree it runs in; `entire doctor` says "Codex hooks: NOT ACTIVE IN THIS WORKTREE" when they are missing.

## 1. Open the feature

Open one parent issue in the project's repo. Its body is the agreed description of X: what it does, what done means, and what was decided while agreeing it. If the project uses milestones, add the issue to the open one.

## 2. Split X into parts

A part is one PR that one builder can finish and that can be checked on its own.

- Each part leaves main working: its checks pass and nothing half-built is reachable.
- A part does one kind of change. If one piece adds a command and another changes an existing rule, they are two parts. The router routes by kind, so a mixed part gets a muddled route.
- Order the parts so each builds on merged work. Parts that touch the same files run one after another. Parts with no shared files may run in parallel.
- Keep the risky piece small and separate. A schema migration, a secret, a deploy step or a changed public format gets its own part, so it gets its own high-risk route and reviewers, and the rest of the work is not dragged to Opus with it.
- Docs that describe the change go in the same part as the change. A docs-only part is not routed (no kind fits it); write it yourself.
- Two to six parts is normal. One part is fine when X is small.

Write each part's short description: one or two sentences saying what changes and where, in plain words, as you would title a PR. Jev sees only this text. Do not paste spec or repo text into it, and never reword it to get a different route. If you disagree with the route, override it.

## 3. Route each part and open its sub-issue

For each part, in build order:

```sh
n=$(gh issue create --parent <feature> --title "<part title>" --body "<short description>" | grep -o '[0-9]*$')
route decide --project <repo dir> --part "<short description>" --feature-issue <feature> --part-issue $n
```

`route decide` prints the decision: `id`, `builder`, `effort`, `risk`, `reviewers`, `fallback`, and Jev's answers. Label the sub-issue and record the decision on it:

```sh
gh issue edit $n --add-label "kind:<jev kind>,risk:<risk>"
gh issue comment $n --body "Decision <id>: <builder> at <effort>, reviewers <reviewers or none>, fallback <fallback or none>."
```

Create a missing label with `gh label create`. Use `kind:none` when Jev's answer did not fit a kind.

### Overriding

```sh
route override --project <repo> --id <id> --builder <model> --reason "<why>"
route override --project <repo> --id <id> --reviewer <old model>=<new model> --reason "<why>"
route override --project <repo> --id <id> --reviewer <old model>=none --reason "<why>"
```

One call can set `--builder` and any number of `--reviewer` flags together; they apply at once and write one line. `=none` drops a reviewer. Override only when you know something Jev cannot see from one sentence, for example the builder has already failed on this code in this project, or when a pick cannot run (see "When `route run` fails"). "I prefer Opus" is not a reason. The log keeps both picks, so the retro can compare them, and `route run` starts only the current ones. Note the override on the sub-issue.

Reviewers stay in families other than the builder's and each other's, and `route override` refuses a call that would leave anything else, writing nothing. It checks the picks after the whole call, so to move the builder into a reviewer's family, move that reviewer out in the same call: `--builder X --reviewer X=<model from the old builder's family>`.

## 4. Build

Make a worktree on a new branch from the latest main:

```sh
git -C <repo> fetch origin
git -C <repo> worktree add .worktrees/<branch> -b <branch> origin/main
```

Write the builder's brief to a file. The builder knows nothing but the brief and the repo. It runs without pstack and without your context, so the brief carries everything:

- **Goal:** the part's description and why it matters to X, in two or three sentences.
- **Where:** the files and docs to read first.
- **Done means:** the behavior to add or change, the check commands that must pass, and the tests to add.
- **Limits:** change only what the part needs; do not commit, push or open a PR (it can't write git anyway); ask nothing, make the sensible call and say so in the report.
- **Report:** what changed file by file, the check output, anything unsure.

```sh
route run --id <id> --role build --dir <repo>/.worktrees/<branch> --prompt-file <brief>
```

It prints the builder's final message. The full output is in the run file it names. Then commit the change at once, so Entire links the commit to the builder's session: `git -C <worktree> add -A && git -C <worktree> commit -m "<type>: <what>"`.

### When `route run` fails

| Exit | Meaning | Do |
|---|---|---|
| 1 | The worker failed or printed no result | Read the run file. Fix the brief or the environment and run again. Do not count it as a fix round. |
| 3 | The model's account is at its usage limit | Builder: `route override --project <repo> --id <id> --builder <Claude model> --reason "usage_limit: <model>"`, with the Claude model for the kind (Sonnet for `additive` and `refactor`, Opus for `behavior_one` and `behavior_many`). If the builder must leave its family and a reviewer holds the family it moves to, move both in one call: `route override --project <repo> --id <id> --builder X --reviewer X=<model from the old builder's family> --reason "usage_limit: <model>"`. Reviewer: if a family is free (neither the builder's nor another reviewer's), replace it with a model from that family: `--reviewer <model>=<new model> --reason "usage_limit: <model>"`. If no family is free, drop it and say so: `--reviewer <model>=none --reason "usage_limit: <model>; no free family"`. Then run the new picks. |
| 4 | A Claude worker loaded pstack or another lead-only plugin | The machine's settings are wrong. Stop and tell Thomas; don't work around it. |
| 5 | The CLI is not signed in | Tell Thomas which CLI to sign in. Meanwhile, override as for exit 3 with reason `auth_failed: <cli>`: replace a reviewer with a model from a free family if one exists, for example `route override --project <repo> --id <id> --reviewer gemini-4-neon-high=<new model> --reason "auth_failed: agy"`, otherwise drop it: `--reviewer gemini-4-neon-high=none --reason "auth_failed: agy; no free family"`. For the builder, use the one-call form from exit 3 when it must move into a reviewer's family. |

## 5. Check and review

1. Run the project's checks yourself in the worktree. A failure goes back to the builder as a fix round (step 6).
2. For each reviewer in the decision (the `override.reviewers` when you overrode or dropped one), write a review brief: the part's description, the diff range (`git diff origin/main...HEAD`), the checks you ran and their result, and what to look for: bugs, missed cases, breaking changes, security. Ask for findings ranked most severe first, each with a concrete failing case, and nothing else. Reviewers can read but not change anything.

   ```sh
   route run --id <id> --role review --reviewer <model> --dir <worktree> --prompt-file <review brief>
   ```

   Run the reviewers in parallel.
3. Read the diff yourself, against the part's description and X. The reviews and the builder's report are input, not a verdict. Drop a finding you cannot show or that is out of scope; keep one you can show.

## 6. Fix rounds

Send the accepted findings and failing checks back to the builder in one brief, with `route run --role build` on the same id and worktree, then commit. Each send is one fix round. Count them.

After two rounds on the same failure, stop sending it back. Re-split the part, or redo it with another model through an override; the outcome then names that model as `redone_by`.

## 7. Merge and record

Push the branch and open the PR. The body says what changed and why, lists the checks run, names the decision id, and ends with `Closes #<part issue>`. Merge only when the checks pass and you have read the final diff.

```sh
gh pr create --base main --head <branch> --title "<type>: <what>" --body-file <file>
gh pr merge <pr> --squash --delete-branch
git -C <repo> worktree remove .worktrees/<branch>
git -C <repo> branch -D <branch>
git -C <repo> pull
route outcome --project <repo> --id <id> --checks-passed <true|false> --fix-rounds <n> [--redone-by <model>]
route push --project <repo>
```

`--checks-passed` is whether the checks passed on the builder's first diff, before any fix round. `route push` sends the decision log to the project's checkpoint repo.

If a merged part later needs rework, record it: `route outcome --project <repo> --id <id> --rework-after-merge true`.

## 8. Progress

GitHub is where Thomas watches. Keep it current as work happens: comment on the sub-issue when the builder starts, when review finds something, and when it merges. The parent issue's sub-issue list shows what is done.

When Thomas asks "how's it going?", answer from the sub-issues, PRs, CI and the decision log, in a few plain lines: done, in progress, blocked and on what. Post nothing on a schedule.

## 9. Release

When every part is merged:

1. Deploy a development build and tell Thomas where to try it. His feedback becomes new parts on the same feature.
2. Production waits for Thomas to say "ship it." Then release, confirm the release is live, close the parent issue and report X built.

A project with no development environment still asks before production.
