# Versioning and releases

Semantic versioning, one source of truth: the **`VERSION` file** at the repo root
(`1.0.0`, no `v` prefix).

| Change | Bump | Who does it |
|---|---|---|
| Dependency / security refresh | **patch** (1.0.0 → 1.0.1) | `weekly-bump` workflow, every Monday 04:00 UTC |
| Small fix or feature | **minor** (1.0.0 → 1.1.0) | `weekly-bump` workflow with `bump: minor`, or a manual `make bump-minor` |
| Breaking change | **major** | manual, not planned |

## Tooling

- `scripts/bump-version.sh patch|minor|major [--no-commit]` — reads `VERSION`, bumps it,
  writes the new version, prepends a `## [x.y.z] - YYYY-MM-DD` section to `CHANGELOG.md`
  ("Dependency and security updates" by default), commits `chore(release): vX.Y.Z` and creates
  the annotated tag `vX.Y.Z`. `--no-commit` only rewrites the files (used for dry runs).
- `make bump-patch` / `make bump-minor` / `make bump-major` wrap the script.
- `make release-check` runs `go test ./...` + lint before bumping.

## Workflows

| Workflow | Trigger | Does |
|---|---|---|
| `ci.yml` | push / PR | vet, lint, `go test -race`, build, docker build (no push) |
| `weekly-bump.yml` | Mondays 04:00 UTC (`cron: '0 4 * * 1'`) + `workflow_dispatch` (input `bump`: patch default, minor) | `go get -u ./... && go mod tidy`, tests, runs the bump script, pushes the version commit and tag, then **builds and pushes the multi-arch image in the same run** |
| `release.yml` | tag `v*` | builds & pushes the multi-arch image and creates the GitHub Release from the CHANGELOG |

The weekly workflow builds the image itself because a tag pushed with the default
`GITHUB_TOKEN` **does not trigger** another workflow. `release.yml` remains the path for tags
pushed manually (e.g. by the GitHub App / a human) and is idempotent if the image already
exists (tags are overwritten).

### Image tags

`ghcr.io/nextgencontributions/finn-kirjanpito`:

- `latest` — newest release (what self-hosters pull: `docker compose pull && docker compose up -d`)
- `v1.0.1`, `1.0` — pinned tags for rollbacks

Platforms: `linux/amd64`, `linux/arm64`.

## Rolling back

```bash
docker compose down
# pin the previous tag in docker-compose.yml (image: ...:v1.0.0) then:
docker compose up -d
```

The database schema is migrated forward on start; a rollback across a migration requires
restoring the pre-upgrade backup (see `docs/runbook.md`).
