# VERSION file + bump script + GitHub Actions

## Context
SemVer is required, the version bump must be committed, and a weekly patch bump must produce
a new image. A tag pushed by `GITHUB_TOKEN` does not trigger another workflow.

## Decision
`VERSION` is the single source of truth. `scripts/bump-version.sh` bumps it, writes the
CHANGELOG section, commits and tags. `weekly-bump.yml` (cron Monday) updates dependencies,
runs tests, bumps patch (or minor via dispatch), pushes the commit and tag, and builds/pushes
the multi-arch image **in the same workflow**. `release.yml` handles manually pushed tags.

## Consequences
- One weekly green run = one `latest` image with security updates.
- Minor bumps are an explicit dispatch input, major is manual.
