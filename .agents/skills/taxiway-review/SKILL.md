---
name: taxiway-review
description: Use when a Taxiway change needs its independent review, when reviewing a commit range, diff or pull request, or when handling review findings and re-reviews.
---

# Taxiway independent review

Owns how the review required by the [invariants](../../../AGENTS.md#invariants)
is done. Read [`AGENTS.md`](../../../AGENTS.md) first.

## Reviewer

- A different, fresh agent, never the implementer and never an agent that
  wrote part of the change; [Running the reviewer](#running-the-reviewer) says
  how to start it.
- It reviews the exact commit range or diff (`git diff <base>...<head>`, with
  both SHAs), plus the issue and its acceptance criteria. It writes nothing:
  no edits, pushes or GitHub writes. The one exception is what the
  regression test run of the [Checklist](#checklist) needs: a temporary
  worktree of the base and, as root, the unprivileged user and its copy of
  that tree.
- Its prompt gives the range, the issue if any, the PR's title and body (the
  proposed ones before the PR is opened), this skill and any finding the
  maintainer declined, never an expected verdict or claims to confirm. Each
  review covers one PR.

### Running the reviewer

- **Subagent by default.** Run the reviewer as a read-only subagent: it
  returns its report directly and leaves nothing behind. A subagent cannot
  start a subagent of its own, so an implementer that is a subagent hands back
  the exact range and leaves the review to the agent that delegated to it,
  unless it can run a child session and wait for its report itself.
- **Child session.** Only when the review needs its own environment, such as
  a long E2E run or a separate container, or when no subagent can be started.
  It clones from the remote, so the range must be pushed under the
  [approvals](../taxiway-workflow/SKILL.md#approvals), and nobody watches it,
  so it is created with `permission_mode: "auto"`, never `"default"` or
  `"plan"`, which wait on a prompt nobody sees; a caller that cannot grant
  `auto` does not use one. It is archived as soon as its report is read.
- **Stall check.** About 10 minutes after a child session's last event, and
  every 10 minutes after that until its report arrives, check its events for
  a pending prompt or a stopped turn: schedule the check with a tool the
  client provides, or, without one, keep the turn open and poll. If it is
  stuck, interrupt and archive it, then rerun the review as a subagent when
  one can be started.
- **Finish before handing back.** The agent that delegated the review does not
  hand back or end the session until the report is handled and its findings
  addressed; while a child session runs, it may end a turn after scheduling
  the stall check. When no reviewer can be started or the review cannot
  finish, say so plainly: the PR, when it is opened, lists the review as
  pending in Limitations and has no `Independent review` line in Validation.
  Never present your own review as independent.

## Checklist

Review adversarially: look for what is wrong, not for confirmation.

- **Acceptance.** The change meets the issue's acceptance criteria and the PR
  text matches what the diff does, its issue links included, as
  [Pull request labels](../../../docs/contributing/issues.md#pull-request-labels)
  says.
- **Behavior delta.** List existing behavior the diff changes or removes and
  probe at least one old-versus-new. List the callers of each changed function
  and check the change from each of them. An unannounced change in usage,
  output or defaults is a finding even if the fix is right.
- **Rule preservation.** Every rule removed, moved or merged still exists in
  its owner, or its removal is stated and justified.
- **Single owner.** No rule restated outside its owner; other files link to it.
- **Links.** Links and anchors resolve; `make lint` runs `check-agent-docs`.
  Pages under `docs/` and the landing page follow
  [`taxiway-docs`](../taxiway-docs/SKILL.md), [links](../taxiway-docs/SKILL.md#links)
  included.
- **Tests.** Claimed checks were actually run on this head, and skipped or
  blocked ones are reported as such. New behavior has tests where
  [Testing](../../../docs/contributing/testing.md) puts them, and lifecycle
  changes follow the [E2E scenario rule](../taxiway-testing/SKILL.md#e2e-scenarios).
  Each new assertion can fail and is mapped to the test that ran it (no early
  returns, no absence-only checks without a positive counterpart); E2E
  assertions follow [Writing E2E scenarios](../../../docs/contributing/testing.md#writing-e2e-scenarios).
  A regression test fails on the base, on its assertion and not on a compile
  error: the reviewer copies it into a temporary
  worktree of the base, outside the reviewed tree, and runs it as an
  unprivileged user. In a cloud container, which runs as root, it follows
  [Root user](../taxiway-testing/references/cloud-environment.md#root-user)
  with a new directory from `mktemp -d` in place of `/home/e2e/taxiway`, which
  the implementer may be using. It then removes only the worktree and the
  directory it created. A test it cannot run, such as an E2E scenario or a
  regression test that does not compile on the base, is listed under the
  validations it could not run. It never runs
  [contributor code](../taxiway-security/SKILL.md#contributor-code). A test that is
  reordered or narrowed to pass skips no state where the product is broken;
  such a state is an issue proposal through
  [`taxiway-intake`](../taxiway-intake/SKILL.md).
- **Workarounds.** A workaround and any upstream claim follow
  [`taxiway-upstream`](../taxiway-upstream/SKILL.md#workaround-and-tracking-issue).
- **Leftovers.** After a removal or rename, no stale hint, help text or doc
  still points to the old name.
- **Commit hygiene.** [Conventional Commits](../../../docs/contributing/development.md#commit-messages)
  split by intention; no scratch files, local run state, branch names, run or review IDs,
  session narrative or unrelated changes;
  repository text in English.
- **Security.** The [security rules](../../../AGENTS.md#security) hold, as
  [`taxiway-security`](../taxiway-security/SKILL.md) applies them.
- **Mentions.** No project or organization unrelated to Taxiway and its
  documented dependencies.

## Findings

- Report either "no findings" or the findings by severity (blocking,
  should-fix, nit), each with its `file:line` and a concrete fix; then
  out-of-scope follow-ups and the validations the reviewer could not run.
- The maintainer's default is to fix every finding, nits included. A finding
  the implementer disagrees with goes to the maintainer with both positions.
- **Approving round.** It covers the whole PR, `<base>...<head>`, and goes to a
  fresh reviewer, started as [Running the reviewer](#running-the-reviewer)
  says, that neither receives nor reads earlier rounds' reports in any form:
  posted, drafted or linked from Validation. It approves when it finds nothing
  blocking or should-fix within the PR's scope; its remaining nits are fixed
  without a new round. A round that covers less, or saw those reports, cannot
  approve. A finding the maintainer declined does not count against the
  verdict; the report notes it as declined.
- **Scope.** A finding that extends the PR beyond its starting scope, or a
  problem outside the change, becomes an issue proposal through
  [`taxiway-intake`](../taxiway-intake/SKILL.md), not a fix in this change.
- **Tighter fixes.** A fix prefers tightening or removing text to adding it,
  and adds only what the finding requires, such as a missing rule or test.
- **Convergence.** After blocking or should-fix findings are fixed, or when
  the scope of the change changes, a new approving round follows. When two
  rounds after the first still find some, stop and present the remaining
  findings to the maintainer.

## Review reports

The agent that ran the review publishes the report of each round as a
comment on the PR; the reviewer itself stays read-only, as
[Reviewer](#reviewer) says. Each comment gives:

- the round number;
- the range reviewed, as `<base>...<head>` with both full SHAs;
- the verdict: no findings, or findings to fix;
- the findings by severity, as [Findings](#findings) lists them;
- for each finding, the commit that fixes it, added by editing the comment
  once that commit is pushed, or why it is not fixed.

The comment covers this PR only; out-of-scope follow-ups go to intake, as
[Findings](#findings) says.

Rounds run before the PR is opened are posted as soon as it is. An
implementer that handed its range back leaves the comments to the agent that
ran the review. The comments are public and follow
[public writing](../taxiway-security/SKILL.md#public-writing).

The PR's Validation section states the review rounds as the line
`Independent review: N rounds`, followed by links to those comments, and that
findings were addressed. The agent that ran the review adds each link once its
comment is posted.

On an external contributor's PR, neither applies: the report goes into the
review drafted as
[`taxiway-contributions`](../taxiway-contributions/SKILL.md#external-pr) says,
posted only after the maintainer approves it.
