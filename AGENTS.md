# Sub2API repository workflow

## Non-negotiable rules

- Always redact secrets, private and production IPs, and customer data from code, logs, responses, commits, Issues, PRs, reviews, and releases. Before publishing, verify live repository visibility with `gh repo view --json visibility Synflux-AI/sub2api`. Redaction applies at every visibility level.
- Use synthetic fixtures and neutral placeholders. Remove supplier and channel details, internal hostnames, private links, and identifying timestamps. Sanitize upstream payloads before logging.
- If data leaks, notify maintainers and remove exposed posts or revisions. Edits can leave history and notifications intact. Leave Git history rewrites to maintainers.
- Push only to `origin` (`Synflux-AI/sub2api`). Target its `release` branch for PRs. Never push or open PRs to `upstream` (`Wei-Shaw/sub2api`).
- Keep `main` an exact mirror of `upstream/main`. Never release or deploy from it. Never edit or commit directly on `main` or `release`, including automated version updates.

## Synchronization and development

- Check `git status` and preserve local changes. Fetch `upstream`, fast-forward local `main` to `upstream/main`, then merge local `main` into `release`. Stop on unexpected divergence. Never use `git reset --hard` or discard commits to force a sync.
- Use an existing Issue when applicable. Branch from up-to-date `release`. Create or use a local `dev` branch only on explicit request.
- Name branches `<type>/<short-description>` or `<type>/<issue-number>-<short-description>` in lowercase ASCII kebab-case. Use `feat`, `fix`, `docs`, `refactor`, `test`, `ci`, or `chore` without username or tool prefixes.
- Write commit titles and bodies in Chinese. English technical identifiers are fine. Exclude generated frontend output, test databases, caches, local overrides, and secrets.
- After merge, delete the remote branch and verify the local worktree is clean before removing it.

## Validation

- Use Go modules in `backend/` and pnpm with `frontend/pnpm-lock.yaml` in `frontend/`. Changing package managers or adding other lockfiles requires an explicit migration request.
- Format changed Go files with `gofmt`. From `backend/`, lint changed packages with `golangci-lint run <package-paths>`. Before a backend PR, run `make test-unit`, `make test-integration`, `golangci-lint run ./...`, and `govulncheck ./...`.
- After Ent schema changes, run `go generate ./ent` from `backend/` and commit generated files. Smoke-test migrations on a disposable database.
- From `frontend/`, run `pnpm install --frozen-lockfile` and relevant lint, type checks, and tests. Run `pnpm run build` for bundle or embedded asset changes.
- Validate affected Compose files or shell scripts and smoke-test deployment changes locally.
- Require focused regression tests and review for client protocol, streaming, provider compatibility, authorization, data access, migration, release, and deployment changes.

## Releases and deployment

- GitHub Actions owns CI, security scans, and image publication. Release only from a protected version tag on a commit reachable from `origin/release` that passed required checks.
- Find the latest synced three-part tag with `git tag --merged origin/release --sort=-v:refname`. Reuse the exact upstream `vX.Y.Z` tag for each sync. For project-only releases, append an incrementing fourth segment starting at `.1` until the next sync.
- Publish only the immutable Linux `amd64` image to the project's GHCR repository unless explicitly requested otherwise. Never publish production artifacts manually.
- Deploy only through the manual deployment workflow using a published immutable version or digest. Verify rollout health. Never rerun CI, rebuild, republish, deploy from source or `latest`, or trigger deployment automatically on pushes or tags.

## Documentation

- Keep `AGENTS.md` authoritative and `CLAUDE.md` symlinked to it. Update affected API, migration, deployment, and behavior docs in the same change.
- Use `README.md` for user setup and usage, `DEV_GUIDE.md` for development setup and troubleshooting, and `docs/` or the Issue or PR for designs. Keep `openspec/changes/` historical only.
