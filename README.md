# Codex Review Loop

Send Gitea review feedback back to the Codex session that opened the pull request. The dashboard connects repositories and sets reviewers. A small process on the Codex host wakes the original session, and a Skill guides the fix in the existing PR.

**Supported flow:** bind an open same-repository PR → request review → receive a submitted Gitea review → wake the original session → push a tested change to the PR branch → request review again when CI is green.

## Install

Requires Go 1.25+, Node 22+, Gitea 1.27, and a Codex CLI with `codex queue --resume`.

```sh
cd web
npm ci
npm run build
cd ..
go build -o codex-review-loop .
```

Put the binary on the controller and Codex host PATH. Copy [the Skill](.agents/skills/gitea-review-loop/SKILL.md) into the target repository's `.agents/skills/gitea-review-loop/SKILL.md` or install it in the Codex user's skills directory. Start or resume the session with the Skill available.

## Run the dashboard

Set these variables on the controller. Example hostnames are placeholders. Generate separate secrets of at least 24 characters and keep them out of Git.

| Variable | Purpose |
| --- | --- |
| `REVIEW_GITEA_URL` | Trusted Gitea base URL, e.g. `https://git.example.org`. Subpaths are supported. |
| `REVIEW_GITEA_TOKEN` | Credential restricted to enrolled repos. It needs repository admin access to manage hooks and permission to request reviewers. |
| `REVIEW_PUBLIC_URL` | HTTPS address of the controller that Gitea and the Codex host can reach. Use the origin root. |
| `REVIEW_ADMIN_PASSWORD` | Dashboard password. Browser username is `admin`. |
| `REVIEW_WEBHOOK_SECRET` | Dedicated Gitea webhook secret. The dashboard configures it on the hook. |
| `REVIEW_WORKERS` | JSON map of host IDs to distinct worker tokens, e.g. `{"workstation":"<worker token>"}`. |
| `REVIEW_DEFAULT_REVIEWERS` | Optional comma-separated fallback Gitea usernames. |
| `REVIEW_SKIP_CI` | Set to `1` for repositories without commit status checks. Default waits for success. |

```sh
codex-review-loop serve --listen 127.0.0.1:8090 --state state.json --web web/dist
```

Expose the controller through an HTTPS reverse proxy that preserves the request host. Use one controller instance and a private data directory for the state file. Gitea must allow delivery to the controller's address. Open the dashboard, enter `owner/repository` or its Gitea URL, and click **Enable repository**. Explicit reviewer usernames take precedence. Otherwise the loop uses reviewers Gitea already assigned, including applicable CODEOWNERS, then the configured default.

## Connect a Codex session

On the Codex host, configure `REVIEW_PUBLIC_URL`, `REVIEW_HOST_ID`, and `REVIEW_WORKER_TOKEN` in both the worker and the environment Codex uses for commands. Use the ID and token from `REVIEW_WORKERS`.

```sh
codex-review-loop worker
```

Keep the worker and Codex daemon running under the account that owns the session. For a separate daemon use `worker --remote unix:///path/to/socket`. The worker only connects out to the dashboard and the local or selected Codex daemon.

From the original session, open a PR and use the Skill to register it:

```sh
codex-review-loop bind --repo owner/repository --pr 42 --thread 01234567-0123-4123-8123-0123456789ab
```

Omit `--thread` when `CODEX_THREAD_ID` is available. A draft gets its first review request when it becomes ready. Ask an assigned reviewer to submit a Gitea review using **Comment** or **Request changes**. The loop handles submitted review batches and their inline comments.

## Operation

- The controller validates the signed webhook and confirms the eligible reviewer, PR, commit, and review through the Gitea API. Jobs are keyed by the Gitea review ID and dispatched one at a time per session.
- Jobs wait in durable storage while a worker is offline. A dispatched job stays visible until its original session reports a result. Inspect the worker log and resume the bound session if automatic resume fails. Dispatch is intentionally not retried automatically after an ambiguous handoff.
- The worker queues job IDs and fixed instructions. Review content is fetched separately when the session reads the job. Keep the automation on repositories and reviewer accounts your team trusts, and keep the originating session's repository permissions scoped to the requested work.
- Only non-default PR branches in the same repository are supported. A moved head supersedes pending feedback for that commit. Normal push semantics prevent overwriting newer remote commits. Repository approvals and merge permissions remain under Gitea.
- This release uses one shared admin dashboard for a trusted team, with individually scoped host tokens. Gitea is the review notification channel. Feishu delivery and hosted GitHub PR support are not included.

## Verify

```sh
go test -race ./...
go vet ./...
(cd web && npm run build && npx --no-install astryx doctor --built dist)
```

The integration test exercises the webhook and reviewer lifecycle using a fake Gitea API. A deployment also needs a real hook delivery and same-session Codex resume check. See [Gitea Webhooks](https://docs.gitea.com/1.27/usage/repository/webhooks/) and [Codex Developer Commands](https://learn.chatgpt.com/docs/developer-commands).

The dashboard uses the Astryx design system and adapts its Settings page template.
