# Codex Review Loop

Resume the right Codex session when an open Gitea PR changes or receives a review. The dashboard connects repositories and sets reviewers. Both loops can run on the same PR.

- **Gitea Review Loop** resumes the reviewer session when a ready PR receives a new commit or its author replies inline to a review of the current commit. The session reviews that commit and rechecks earlier findings.
- **Gitea Commit Loop** resumes the authoring session when someone else submits a review or an eligible reviewer posts a conversation comment on the PR. It can address actionable feedback, push a tested revision to the same PR, and request re-review after CI.

## Install

Requires Go 1.25+, Node 22+, Gitea 1.27, and a Codex CLI with `codex queue --resume`.

```sh
cd web
npm ci
npm run build
cd ..
go build -o codex-review-loop .
```

Put the binary on the controller and Codex host PATH. Copy [Gitea Review Loop](.agents/skills/gitea-review-loop/SKILL.md) and [Gitea Commit Loop](.agents/skills/gitea-commit-loop/SKILL.md) into the target repository or the Codex user's skills directory, keeping each skill in its own named directory. Start or resume each session with its skill available.

## Run the dashboard

Set these variables on the controller. Example hostnames are placeholders. Generate separate secrets of at least 24 characters and keep them out of Git.

| Variable | Purpose |
| --- | --- |
| `REVIEW_GITEA_URL` | Trusted Gitea base URL, e.g. `https://git.example.org`. Subpaths are supported. |
| `REVIEW_GITEA_ADDRESS` | Optional IP address for a deployment with a direct route to the same HTTPS Gitea service. The URL supplies the port, TLS server name, certificate identity, and links. Only the controller's Gitea client uses this address. |
| `REVIEW_WEBHOOK_URL` | Optional override for the Gitea callback URL. For a separate HTTPS ingress, proxy only the webhook using `--webhook-listen 127.0.0.1:8096`. |
| `REVIEW_GITEA_TOKEN` | Optional bootstrap credential. You can also save it in Connections. It should be restricted to enrolled repos. It needs repository admin access to manage hooks, permission to request reviewers, and `read:issue` to check PR conversation comments. |
| `REVIEW_PUBLIC_URL` | HTTPS address of the controller that Gitea and the Codex host can reach. Use the origin root. |
| `REVIEW_ADMIN_PASSWORD` | Dashboard password. Browser username is `admin`. |
| `REVIEW_WEBHOOK_SECRET` | Dedicated Gitea webhook secret. The dashboard configures it on the hook. |
| `REVIEW_WORKERS` | JSON map of host IDs to distinct worker tokens, e.g. `{"workstation":"<worker token>"}`. |
| `REVIEW_DEFAULT_REVIEWERS` | Optional comma-separated fallback Gitea usernames. |
| `REVIEW_PILOT_REPOSITORY` | Optional default repository for the dashboard. A token entered in Connections must be able to administer this repository. |
| `REVIEW_SECURE_ADMIN` | Set to `1` to permit admin and worker requests only over direct TLS or through a loopback proxy or SSH tunnel. |
| `REVIEW_SKIP_CI` | Set to `1` for repositories without commit status checks. Default waits for success. |

```sh
codex-review-loop serve --listen 127.0.0.1:8090 --state state.json --web web/dist
```

Expose the controller through an HTTPS reverse proxy that preserves the request host, or add `--tls-listen ADDRESS --tls-cert PATH --tls-key PATH` to serve HTTPS directly alongside the HTTP webhook listener. Use one controller instance and a private data directory for the state file. Gitea must allow delivery to the controller's address. Open the dashboard, enter `owner/repository` or its Gitea URL, and click **Enable repository**.

If the ready PR already has a submitted review, the loop tracks the latest valid review and requests re-review from its author after a new head passes CI. For a PR without a submitted review, explicitly configured reviewer usernames take precedence, followed by reviewers Gitea already assigned, including applicable CODEOWNERS, then the configured default.

## Configure Feishu delivery

Open **Connections** using HTTPS or an SSH tunnel. Save your existing enterprise app bot's App ID and App Secret. Grant the app group-information read access and permission to send as the bot. In **Repositories**, click **Load Feishu groups**, pick an eligible group and save the repository. Group names and IDs come from the bot's own group memberships. After selecting a group, multi-select its members under **Delegated reviewers**. Link each selected member to an eligible Gitea account once. Saved links are reused for the repository.

A custom group webhook can instead be saved with its signing secret, if signing is enabled. This fallback sends to that one fixed group. Optional direct reviewer messages use `REVIEW_FEISHU_REVIEWERS`, a JSON map from Gitea usernames to the same Feishu application's open IDs. A repository's selected group takes precedence. Bot credentials entered in the dashboard stay in the controller's private state file.

The controller sends a Feishu re-review notification when a fix passes CI. Group notifications mention reviewers whose Feishu accounts are linked. The Activity page shows the delivery status. An ambiguous delivery is left visible for inspection to avoid sending the same group notification twice.

## Connect a Codex session

On the Codex host, configure `REVIEW_PUBLIC_URL`, `REVIEW_HOST_ID`, and `REVIEW_WORKER_TOKEN` in both the worker and the environment Codex uses for commands. Use the ID and token from `REVIEW_WORKERS`.

```sh
codex-review-loop worker
```

Keep the worker and Codex daemon running under the account that owns the session. For a separate daemon use `worker --remote unix:///path/to/socket`. The worker only connects out to the dashboard and the local or selected Codex daemon.

From the authoring session, open a PR and register it when automatic revisions are authorized:

```sh
codex-review-loop bind --repo owner/repository --pr 42 --thread 01234567-0123-4123-8123-0123456789ab
```

From the reviewer session, register the same PR to continue reviewing later updates:

```sh
codex-review-loop bind --reviewer --repo owner/repository --pr 42
```

Add `--check` to either bind command to verify the worker credentials, repository, PR, session UUID format and binding conflicts without saving a binding or queuing work. This does not test whether Codex can resume the session. If the controller rejects `--reviewer`, upgrade the controller and worker together. Dropping the flag binds the author instead.

Omit `--thread` when `CODEX_THREAD_ID` identifies the current session. The reviewer binding starts tracking from the head Gitea returns at registration. Set any standing authorization to publish reviews in the reviewer session. The first review request for a draft waits until it is ready.

The controller checks inline review threads during its 15-second poll. New replies from the PR author on a review of the current HEAD are grouped after 10 seconds of quiet. The reviewer session receives the verified replies in `AuthorReplies` even if HEAD has not changed. The controller skips replies from before registration or the first poll after upgrading an existing binding. A new HEAD supersedes queued replies on the old commit. General PR conversation comments do not wake the reviewer.

The authoring session receives verified Gitea review batches submitted using **Comment**, **Request changes**, or **Approve**, including their inline comments. This includes reviewers who were not assigned in advance. Keep automatic revision sessions scoped to PRs where you are comfortable receiving feedback from anyone who has permission to submit a review. Reviews without actionable fixes produce no commit. A reviewer explicitly pinned by an administrator remains the author binding's sole reviewer.

New PR conversation comments from configured or assigned reviewers also reach the authoring session. A pinned reviewer takes precedence. The controller verifies that the comment belongs to the bound PR and suppresses repeat deliveries. Conversation feedback stays informal, including comments that say a review passed. The session can report that feedback without a code change. Editing, deleting, or having posted a comment before the webhook subscription was enabled does not create a new task.

### Continue a review submitted outside the loop

After binding the PR, an operator can use the controller's administrator endpoint `POST /admin/track-review` with the Gitea review ID and the confirmed reviewer. Use the HTTPS controller or an SSH tunnel and the same HTTP Basic authentication as the dashboard. For example:

```json
{"Repository":"owner/repository","Number":42,"ReviewID":123,"Reviewer":"reviewer-login"}
```

The controller verifies the submitted comment or request for changes against Gitea and keeps that reviewer for this binding. It waits for a new head or for CI on the current updated head, then requests re-review. Existing requested reviewers in Gitea can be managed separately by a maintainer. Historical feedback is recorded without waking the Codex session. In-flight work takes precedence and an identical retry returns the existing task.

## Operation

- The controller validates the signed webhook and confirms the reviewer, PR, commit, and feedback through the Gitea API. Feedback jobs are deduplicated by Gitea review ID or conversation comment ID. Each session receives one active job at a time.
- The signed `pull_request_sync` webhook schedules an immediate Gitea API check for the bound PR. The reviewer session receives the latest head as soon as the change is observed. Gitea re-review requests and Feishu reminders for recorded feedback wait for CI. The 15-second poll checks CI and recovers missed push deliveries.
- When upgrading, update the controller and worker binaries and install the latest skills. Save each enrolled repository from the dashboard to update its existing webhook with `pull_request_review`, `pull_request_sync`, and `pull_request_comment`.
- Before requesting re-review or sending its Feishu reminder, the controller checks Gitea for a submitted review on the current head from the intended reviewer. An explicit approval at the start of a PR conversation comment, such as `✅ 复审通过（c3e0c5b）。`, also suppresses the reminder when it names the current commit. A failed lookup leaves the action pending for a later poll.
- Jobs wait in durable storage while a worker is offline. A dispatched job stays visible until its original session reports a result. Inspect the worker log and resume the bound session if automatic resume fails. Dispatch is intentionally not retried automatically after an ambiguous handoff.
- The worker queues job IDs and fixed instructions. Review content is fetched separately when the session reads the job. Keep the automation on repositories and reviewer accounts your team trusts, and keep the originating session's repository permissions scoped to the requested work.
- Only non-default PR branches in the same repository are supported. A moved head supersedes pending feedback for that commit. Normal push semantics prevent overwriting newer remote commits. Repository approvals and merge permissions remain under Gitea.
- This release uses one shared admin dashboard for a trusted team, with individually scoped host tokens. The review provider is Gitea.

## Verify

```sh
go test -race ./...
go vet ./...
(cd web && npm run build && npx --no-install astryx doctor --built dist)
```

The integration test exercises the webhook and reviewer lifecycle using a fake Gitea API. A deployment also needs a real hook delivery and same-session Codex resume check. See [Gitea Webhooks](https://docs.gitea.com/1.27/usage/repository/webhooks/) and [Codex Developer Commands](https://learn.chatgpt.com/docs/developer-commands).

The dashboard uses the Astryx design system and adapts its Settings page template.
