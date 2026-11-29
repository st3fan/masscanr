# masscanr

## Project and workspace

Build a distributed port scanner in Go to inventory networks owned by the
user's company. Keep scan scope explicit and limited to authorized networks.

The project root is `st3fan/masscanr`, not the parent `st3fan` directory. Run
project commands here and keep changes inside this repository. The parent
contains unrelated projects.

## GitHub workflow

- [Issue #1](https://github.com/st3fan/masscanr/issues/1) records the historical
  V1 scope and decisions. For new work, use a normal GitHub Intent Issue and
  keep its body current with confirmed scope, design decisions, acceptance
  criteria, and plan. Use native sub-issues for distinct outcomes.
- Use the GitHub CLI (`gh`) for issues, PRs, reviews and API calls (`gh api`).
- For dependent slices, use the installed `gh-stack` skill and `gh stack` for
  stacked branches and PRs. Read its command guidance before stack operations.
- Create or identify an Intent Issue before implementation. Obtain separate
  approval to start coding. Give sub-issues clear scope, acceptance criteria,
  dependencies, and validation expectations.
- Deliver small, manageable PRs linked to their issues. Keep dependent stacks
  to approximately 2–5 PRs, with explicit dependencies and review order. Keep
  descriptions consistent with final scope and include validation results.
- Merge PRs, create tags, and publish GitHub releases only with separate user
  authorization. Releases do not automatically accompany merges.

## Implementation and validation

- Write idiomatic Go and keep changes focused on the issue being addressed.
  Run `gofmt`, `go test ./...`, and checks appropriate to the change.
- For dashboard changes, use the `web/` workspace, regenerate OpenAPI types when
  the API changes, and run typecheck, lint, formatting, unit tests, and build.
  Reuse shared JSON:API client and shadcn components. Browser writes require an
  approved Intent, same-origin private access, and server-side request safeguards.
- Ask before running the actual app locally. Existing user authorization in the
  current session remains valid for the approved run and necessary retries.
- Tests may target the following authorized IPv4 prefixes: `64.98.136.0/22`
  , "204.136.98.0/23", "204.136.96.0/23", "204.136.79.0/24", "204.136.78.0/24", "204.136.77.0/24", "204.136.76.0/24", "204.136.75.0/24", "204.136.74.0/24", "204.136.72.0/23", "184.150.208.0/21".  Use fixtures/offline checks for other test targets.
- Do not leave test VMs running. Cleanup may delete only instances with the
  `masscanr` label and the current run's unique ownership tag. Never modify
  unrelated infrastructure, including the existing VM at `144.202.29.87`.
- Keep credentials in ignored `.env` or the environment, out of commits, logs,
  worker configuration and `.env.example`. The example contains placeholders.

## Review previews

- When work is ready for the user to look at, deploy or refresh its Preview
  Controller environment with `./preview.sh --wait <intent> <pushed-commit-sha>`.
  The user has authorized review preview deployments without a separate
  permission request. This does not authorize scans, cloud workers, production
  deployments, PR merges, or releases.
- The script checks controller reachability before submission. Connect through
  Tailscale or the home network. Read its management URL, project key, and token
  from the process environment or the ignored local `.env`; never print the
  token. Do not refresh a preview while it has an active scan.
- As soon as the controller accepts the submission, give the user the stable
  preview URL as a clickable Markdown link and say that it is building. The
  page shows build progress. Verify the attempt is healthy and active before
  reporting it ready, and include the clickable link again in the final
  response. If configuration, network access, or deployment fails, report the
  blocker and do not claim a preview is ready.

## Local PostgreSQL

- Development and tests may create databases as the current operating-system
  user through the local Unix socket; no password or credentials are needed.
- Give every development/test database a unique name (for example,
  `masscanr_test_<random-id>`). Never reuse or drop an unrelated database.
- Tests must clean up only the database they created. Keep connection URLs in
  the environment and out of logs and commits.

<!-- sdlc:managed:start -->
# Agent guidance

This repository uses **Stefan's Development Lifecycle**, the user-installed Codex skill `$sdlc`. Invoke `$sdlc bootstrap`, `$sdlc objective`, or `$sdlc intent` for lifecycle work; the detailed reusable rules are maintained in that skill, not copied into every project. **Bootstrap creates a reviewable PR for these guides, never a direct trunk change.**

- Treat natural-language requests or reports of new features, bugs, refactors, maintenance, or investigations as implicit `$sdlc intent` requests, even when the human does not name the skill. Continue an existing Intent for follow-up work. Informational questions, status requests, merges, releases, and deployments do not create a new Intent. An explicit request to bypass SDLC applies only to that task. Invoking SDLC does not authorize coding.
- Read `OBJECTIVE.md` and `TECHNOLOGY.md` (when present) before proposing significant work. The former defines enduring purpose and direction; the latter defines the project's chosen technology stack and engineering preferences. Use normal GitHub Intent Issues to propose changing it.
- Work **conversation-first, GitHub-backed**: discuss questions, drafts, decisions, and approvals with the human in Codex. Keep current intent, acceptance criteria, design decisions, risks, and implementation plan **synchronized in GitHub Issue bodies**. Do not require the human to edit or approve an Issue in the GitHub UI; direct Issue edits are valid and must be respected. Do not commit `intent.md`, `spec.md`, `plan.md`, or use GitHub Issue Artifacts.
- Track progress and blockers in the GitHub Issue body. Use labels for classification, native sub-issues and dependencies for distinct work, and small, reviewable PRs or PR stacks for delivery. Integrate approved safe changes into the default branch (trunk) independently of releases.
- The human approves significant decisions, start of implementation, PR merges, impactful operations, releases, and deployments separately. Never infer one approval from another.
- Do not silently change `TECHNOLOGY.md` or ignore its constraints when implementing an Issue; discuss meaningful stack changes with the human and propose them in a reviewed PR.
- If `VERSIONS.md` exists, follow it for release policy. Do not create Version Issues or assume a release accompanies a merge.
- Preserve and obey the project's stricter security, testing, operational, and repository boundaries below. If generic and project-specific instructions conflict, raise the conflict rather than silently weakening safeguards.
<!-- sdlc:managed:end -->
