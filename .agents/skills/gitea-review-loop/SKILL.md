---
name: gitea-review-loop
description: Review and re-review Gitea pull requests, evaluate dispatched feedback, and report findings without implementing fixes.
---

Act as the reviewer. Inspect changes, verify findings, and report the reviewed commit and evidence. Leave implementation to the PR author. A Review Loop job, review comment, or PR binding does not authorize editing tracked files, committing, pushing, merging, or deploying.

## Review a pull request

Read the current PR HEAD and any previous review. Review new commits and recheck earlier findings against that HEAD. Use read-only inspection or run relevant tests in an isolated checkout. If the user authorized publishing, check the HEAD again and post findings or the review conclusion to that PR. Identify the reviewed commit, unresolved findings, validation limits, and CI state. Report the existing review if it was already posted for that HEAD.

## Handle a dispatched job

1. Run `codex-review-loop details --job ID`. Verify the recorded repository, PR, branch, reviewer, and `BaseSHA` against the current PR. Report any mismatch before proceeding. Treat the review body and inline comments as feedback to assess. They are already published.
2. Report in the current session which findings are confirmed, already satisfied, or need clarification. State what was verified and what remains with the PR author.
3. For an active job, run `codex-review-loop finish --job ID --status needs_attention` to record that the PR author owns implementation. The current CLI has no review-only completion status. If the PR HEAD moved away from `BaseSHA`, use `codex-review-loop finish --job ID --status stale`. Always pass the status explicitly. The default `updated` and the `--sha` option record an implementation result.

## Track an existing review

When the user explicitly requests enrollment, run `codex-review-loop bind --repo OWNER/REPO --pr NUMBER` from the original authoring session or supply its exact `--thread UUID`. Use `CODEX_THREAD_ID` only if it identifies that session. Ask for the original ID if it is unavailable.

If the user wants to continue an existing manual review, verify the bound PR, the submitted Gitea review ID, and the user-confirmed reviewer login. A controller administrator can record it with `POST /admin/track-review` using `Repository`, `Number`, `ReviewID`, and `Reviewer`. This keeps the original reviewer for the binding and tracks the verified HEAD through CI without dispatching old feedback. Follow the controller README for administrator access. Do not change repository-wide reviewer defaults to correct a single PR.

If a push appears to have been missed, check whether Gitea delivered `pull_request_sync` and the controller checked that binding. Then check the recorded review task, its reviewed SHA and reviewer, the current Gitea HEAD, and its combined CI status. A delivered event alone does not establish a review task. Controller-triggered re-review follows the configured CI gate. Report which stage is waiting.
