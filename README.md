# Argus

<!-- TODO: demo GIF near here — a real PR getting an Argus review (inline
     comments + summary, and the "Argus Review" check going green). This is
     the single highest-ROI thing in this README; add it once you've run
     Argus against a real installed GitHub App. -->

GitHub App that posts an automated first-pass code review — inline comments, a
summary, and a Check Run — on every pull request, using a local LLM (Ollama) by
default.

[![CI](https://github.com/ismetkoralay/argus/actions/workflows/ci.yml/badge.svg)](../../actions/workflows/ci.yml)
[![E2E (kind)](https://github.com/ismetkoralay/argus/actions/workflows/e2e-kind.yml/badge.svg)](../../actions/workflows/e2e-kind.yml)
[![Security](https://github.com/ismetkoralay/argus/actions/workflows/security.yml/badge.svg)](../../actions/workflows/security.yml)

See [`PRD.md`](./PRD.md) for product scope and [`TECH_DESIGN.md`](./TECH_DESIGN.md)
for the detailed architecture.

## The problem

Pull request review is a bottleneck on most teams, and inconsistent between
reviewers even when it isn't. A lot of the feedback that does get left is
mechanical — an unchecked error, a function doing too much, an obvious injection
risk — and gets caught late because there's no second reviewer available, or the
one reviewer is busy. Argus automates that mechanical first pass so a human starts
from a diff that's already had the obvious issues flagged, instead of from zero.

## Architecture

```mermaid
flowchart LR
    GH[GitHub] -->|"pull_request / issue_comment /<br/>pull_request_review_comment<br/>(HMAC-signed)"| WH["Webhook server<br/>POST /webhooks/github"]
    WH -->|"ack 200,<br/>async"| ORCH[Orchestrator]
    WH -->|"ack 200,<br/>async"| FB[FeedbackHandler]
    ORCH <-->|"diff, .argus.yml,<br/>review + summary,<br/>Check Run"| GHC["GitHub client<br/>(App JWT + installation token)"]
    FB <-->|"resolve parent comment"| GHC
    GHC <--> GH
    ORCH -->|"diff units<br/>(bounded concurrency)"| LLM["LLM Provider<br/>(Ollama)"]
    LLM -->|"structured findings (JSON)"| ORCH
    ORCH -.->|optional| PG[("Postgres<br/>reviews + findings")]
    FB -.->|optional| PG
    CLI["argusctl stats"] -.-> PG
    ORCH -.-> MET["GET /metrics"]
    ORCH -.-> LOG["JSON logs (stdout)"]
```

The webhook server (`internal/webhook`) verifies `X-Hub-Signature-256` against the
App's webhook secret, then routes three triggers: a `pull_request` `opened`/
`synchronize` event, an `issue_comment` containing `/argus review` on an open PR,
or an `/argus good`/`/argus bad` reply to one of Argus's own inline comments. It
responds `200` immediately and runs the work asynchronously so GitHub never times
out waiting on it.

The orchestrator (`internal/review`) authenticates as the GitHub App
(`internal/githubapp`, JWT → per-installation token), fetches the PR's changed
files and any `.argus.yml` on its head ref, filters ignored paths/lockfiles, and
splits the diff into reviewable units — one per file, falling back to one per hunk
for large files. Units fan out to the LLM provider (`internal/llm`, Ollama by
default) with bounded concurrency, asking for JSON-only structured findings. It
brackets the whole run with an "Argus Review" Check Run — created `in_progress` up
front, completed with `success` (clean) or `neutral` (findings, or a failed
review) once it's done, never `failure`, so it's always informational and can't
block a merge. The orchestrator then applies the repo's severity floor and
category filter, drops anything already posted on a prior review (identified by
re-reading GitHub's own comment listing, not a database), caps the total comment
count, and posts everything as a single GitHub review plus an upserted summary
comment.

`FeedbackHandler` (also `internal/review`) handles the reply path: it resolves the
parent comment of an `/argus good`/`/argus bad` reply, reads back the same
identity hash the orchestrator embedded in that comment when it posted the
finding, and records an up/down signal against it.

Both of those — review history and feedback — persist to an **optional** Postgres
database (`internal/history`) only when `DATABASE_URL` is set; with no database
configured, Argus runs exactly as it does otherwise; a persistence failure is
logged and never fails a review or drops a reply. `cmd/argusctl` is a small,
separate CLI that reads that database directly to print findings/feedback counts
by category — it isn't part of the deployed service and has no HTTP surface.

Every log line for a review is correlated by delivery ID, repo, PR number, and
head SHA (`internal/logging`); secrets are redacted before they'd ever reach a log
line, and diff/prompt content only logs at `LOG_LEVEL=debug`. `internal/metrics`
exposes review counts, findings by category, LLM errors, and a review-latency
histogram at `/metrics`.

## Quick start

Requires Go 1.26+, Docker, and a local [Ollama](https://ollama.com) install.

```bash
ollama pull qwen2.5-coder
ollama serve                     # skip if already running as a background service

cp .env.example .env
# fill in GITHUB_APP_ID / GITHUB_APP_PRIVATE_KEY / GITHUB_WEBHOOK_SECRET —
# see "See it review a real PR" below if you don't have a GitHub App yet

make up                          # builds and runs Argus + Postgres via docker compose
curl localhost:8080/healthz
curl localhost:8080/metrics
```

`make up` starts a bundled Postgres alongside Argus, so review history and the
feedback loop are enabled out of the box in this flow (see `docker-compose.yml`).
`go run ./cmd/service` on its own, with no `DATABASE_URL` in your shell, stays
fully stateless — that's the default everywhere else (bare local runs, base k8s
deploy).

### See it review a real PR

The webhook flow needs a live GitHub App installation and a real pull request, so
it can't be exercised end-to-end in CI or without one — this is the one part of
Quick Start you have to do against your own GitHub account:

1. Create a GitHub App (`github.com/settings/apps/new`) with permissions
   `pull_requests: write`, `contents: read`, `issues: write`, `checks: write`,
   subscribed to `pull_request`, `issue_comment`, and
   `pull_request_review_comment` events. Generate a private key and note the
   App ID.
2. Install the App on a throwaway test repo.
3. Expose your local server to GitHub's webhook with a tunnel, e.g.
   [smee.io](https://smee.io): create a channel, set it as the App's webhook URL,
   then run
   ```bash
   npx smee-client --url <your-smee-channel-url> --target http://localhost:8080/webhooks/github
   ```
4. `make up`, open (or push to) a PR on the test repo, and watch Argus post a
   review — inline comments, a summary, and a Check Run — within about 30 seconds
   of the webhook arriving.
5. Reply `/argus good` or `/argus bad` to one of Argus's inline comments, then
   `DATABASE_URL=postgres://argus:argus@localhost:5432/argus?sslmode=disable go run ./cmd/argusctl stats`
   (matching `make up`'s bundled Postgres, whose port is published on the host)
   to see it counted.

## Key design decisions & trade-offs

> TODO: this section should reflect your own reasoning, not a generated summary —
> it's the part of this doc most likely to get probed. The notes below describe
> what the code actually does; fill in *why*, over the alternatives you didn't
> take.

**Diff-chunking strategy** (`internal/review/diff.go`, `internal/llm/ollama.go`).
Argus sends one unit per changed file to the LLM, falling back to per-hunk
splitting only once a file's patch exceeds a ~4000-character budget
(`maxUnitChars`). Each hunk is rewritten so every line is prefixed with its exact
line number in the current version of the file before it reaches the prompt,
because asking a small local model to compute that number from
`@@ -a,b +c,d @@` diff arithmetic itself proved unreliable.
> TODO: why per-file-then-per-hunk rather than always-per-hunk, or a real token
> count instead of a character-count heuristic? What went wrong before you landed
> on the line-number-annotation approach?

**Inline-comment anchoring against the diff** (`internal/githubapp/client.go`,
`internal/review/orchestrator.go`). Findings are posted via GitHub's review API,
anchored to a `path` + `line` on the PR's head commit, as one `CreateReview` call
covering every finding rather than one API call per comment.
> TODO: the PRD flagged this as the riskiest integration detail to validate early —
> what did spiking it against a real PR actually surface?

**Stateless by default; Postgres is opt-in, not required.** Re-review dedup
identifies a previously posted finding by hashing `file+line` and reading that
hash back out of GitHub's own comment listing (`internal/review/dedup.go`) — that
core review loop needs no database and never has, even though `TECH_DESIGN.md`
originally sketched Redis for this. `internal/history` was added later purely for
review-history and per-finding feedback (`findings.feedback`), gated entirely
behind `DATABASE_URL`; unset, it and everything downstream of it (feedback
recording, `argusctl stats`) is a no-op.
> TODO: was Redis-based dedup ever actually built, or abandoned before M2? And for
> the DB itself — why optional rather than required from the start, given
> feedback/history were always in scope for M4?

**Feedback via reply, not reaction** (`internal/webhook/webhook.go`,
`internal/review/feedback.go`). The false-positive metric needed a lightweight
human signal on a specific finding. GitHub does not emit a webhook when a
reaction is added to a comment — there's no event source for it, only a
read-only summary count on the comment object — so a 👍/👎 reaction, the more
obvious UX, wasn't implementable without polling every open PR's comments.
`/argus good`/`/argus bad` as a reply instead maps onto a webhook Argus already
receives (`pull_request_review_comment`).
> TODO: was polling seriously considered and rejected, or was the reaction
> limitation caught early enough that reply was the only real option? Worth
> saying which.

**Check Run conclusions never say `failure`** (`internal/review/orchestrator.go`:
`checkRunResult`). A clean review is `success`; findings, and a review that
couldn't complete at all, are both `neutral` — informational either way, so the
check can never render as a blocking red X regardless of how a repo's branch
protection is configured elsewhere.
> TODO: was `failure` on a genuine crash (vs. "findings exist") considered and
> rejected, or ruled out from the start per the PRD's "never blocks merges"
> non-goal?

**`argusctl` as a separate binary, not an admin HTTP endpoint.** Reading
findings/feedback stats needed *some* surface. An HTTP endpoint would have meant
either shipping it unauthenticated on the same public port that receives GitHub
webhooks, or building auth this project doesn't otherwise need. A CLI that talks
to Postgres directly sidesteps that entirely, at the cost of needing DB network
access from wherever it's run rather than just an HTTP client.
> TODO: any regret here, or would you make the same call again once there's more
> than one stat to expose?

## Local development

```bash
make run       # go run ./cmd/service — needs GITHUB_*/OLLAMA_* env set, see .env.example
make test      # go test -race ./... — FakeProvider stands in for the LLM, no live Ollama needed
make lint      # golangci-lint run
make build     # static binaries to bin/service and bin/argusctl
```

`internal/history`'s tests are gated on `TEST_DATABASE_URL` and skip cleanly
without it; CI provides one via a Postgres service container
(`.github/workflows/ci.yml`). To run them locally:

```bash
docker run -d --name argus-dev-db -e POSTGRES_USER=argus -e POSTGRES_PASSWORD=argus \
  -e POSTGRES_DB=argus_test -p 5433:5432 postgres:16-alpine
TEST_DATABASE_URL=postgres://argus:argus@localhost:5433/argus_test?sslmode=disable make test
```

A repo controls its review via a committed `.argus.yml` on its head ref:

```yaml
min_severity: warning              # info | warning | error
categories: [bug, security]        # subset of bug, security, performance, style, maintainability
ignore: ["vendor/**", "**/*.lock"] # doublestar globs, filtered before the diff reaches the LLM
max_files: 25
max_comments: 15
persona: "concise senior engineer"
```

Any field left out keeps its default (`internal/repoconfig`); a missing or
malformed file falls back to defaults entirely, logged but not fatal.

With `DATABASE_URL` set, `argusctl stats` prints findings and feedback counts by
category — against the same throwaway Postgres from above, for example:

```bash
DATABASE_URL=postgres://argus:argus@localhost:5433/argus_test?sslmode=disable go run ./cmd/argusctl stats
```

## Deploy to kind

kind runs every cluster node as a Docker container and does **not** share the host
Docker daemon — a locally built image has to be explicitly loaded into the
cluster, and that step is required after every rebuild, not just the first one.

```bash
kind create cluster --name argus-dev

docker build -t argus:latest .
kind load docker-image argus:latest --name argus-dev

cp k8s/secret.example.yaml k8s/secret.yaml   # fill in real values; git-ignored
kubectl apply -f k8s/secret.yaml
kubectl apply -k k8s/
kubectl rollout status deployment/argus

kubectl port-forward svc/argus 8080:8080 &
curl localhost:8080/healthz
curl localhost:8080/metrics
```

After any code change:

```bash
docker build -t argus:latest .
kind load docker-image argus:latest --name argus-dev
kubectl rollout restart deployment/argus
```

Non-secret config (`OLLAMA_BASE_URL`, `OLLAMA_MODEL`, `LOG_LEVEL`) comes from the
`argus-config` ConfigMap (`k8s/configmap.yaml`); `OLLAMA_BASE_URL` defaults to
`http://host.docker.internal:11434` so the pod reaches a host-run `ollama serve`.
This base deploy is deliberately stateless — `k8s/postgres.yaml` isn't part of
`kustomization.yaml`'s resource list.

### Optional: review history and feedback in kind

`k8s/postgres.yaml` is a separate, opt-in manifest (Deployment + PVC + Service).
Apply it and add `DATABASE_URL` to the secret to enable persistence:

```bash
kubectl apply -f k8s/postgres.yaml
kubectl rollout status deployment/postgres

# edit k8s/secret.yaml to uncomment/add:
#   DATABASE_URL: "postgres://argus:argus@postgres:5432/argus?sslmode=disable"
kubectl apply -f k8s/secret.yaml
kubectl rollout restart deployment/argus
```

Both configurations — with and without `DATABASE_URL` — are deployed and smoke
tested on every PR in CI (`.github/workflows/e2e-kind.yml`), including this exact
opt-in flow.

## License

MIT — see [LICENSE](./LICENSE).
