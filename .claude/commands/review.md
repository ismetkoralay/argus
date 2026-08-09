---
description: Review the working diff with the reviewer agent, against Argus's threat model
allowed-tools: Read, Grep, Glob, Bash(git status:*), Bash(git diff:*), Bash(git log:*), Task
---

Review the current working diff before it gets committed.

Run the `reviewer` agent over the uncommitted changes (`git diff` and
`git diff --staged`), or over `$ARGUMENTS` if I named specific files.

On top of its normal checks, this repo has failure modes worth naming explicitly:

- **Untrusted PR content.** Diff text, PR titles, and comment bodies are attacker
  controlled. Anything that concatenates them into a prompt needs the existing
  containment. Check the prompt-injection and marker-forgery regression tests still
  cover the changed path — do not let a refactor quietly drop them.
- **Secrets.** App private key, webhook secret, installation tokens. Never logged,
  never in an error string, never in a Check Run body. `internal/logging` redacts by
  key substring, but that's the backstop, not the control.
- **Signature verification.** Any change under `internal/webhook` gets extra scrutiny:
  HMAC comparison must stay constant-time, payload size limits must stay enforced,
  and a failure must not be reported as something else.
- **Optional Postgres.** `internal/history` is opt-in. Nothing on the review path may
  hard-depend on `DATABASE_URL` being set. Its tests must skip, not fail, without it.
- **Swallowed LLM errors.** A provider or JSON decode failure logs and skips the unit.
  It never silently produces an empty review that looks like a clean one.
- **Concurrency.** The orchestrator fans out with bounded concurrency and dedups
  concurrent reviews per commit. Look for races on shared finding slices and for
  goroutines that outlive a cancelled request context.

Report findings as the agent normally does, then give me the verdict line. Don't fix
anything yet — I'll pick what to apply.
