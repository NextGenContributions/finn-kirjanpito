#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: scripts/bump-version.sh <patch|minor|major> [--no-commit] [--note "text"]
EOF
  exit 2
}

part=""
no_commit=false
note="Dependency and security updates"

while [[ $# -gt 0 ]]; do
  case "$1" in
    patch|minor|major)
      if [[ -n "${part}" ]]; then
        echo "error: multiple bump types specified" >&2
        usage
      fi
      part="$1"
      shift
      ;;
    --no-commit)
      no_commit=true
      shift
      ;;
    --note)
      if [[ $# -lt 2 || -z "$2" ]]; then
        echo "error: --note requires a non-empty argument" >&2
        usage
      fi
      note="$2"
      shift 2
      ;;
    --note=*)
      note="${1#--note=}"
      if [[ -z "${note}" ]]; then
        echo "error: --note requires a non-empty argument" >&2
        usage
      fi
      shift
      ;;
    -h|--help)
      usage
      ;;
    *)
      echo "error: unknown argument: $1" >&2
      usage
      ;;
  esac
done

if [[ -z "${part}" ]]; then
  echo "error: bump type (patch|minor|major) is required" >&2
  usage
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root_dir="$(cd "${script_dir}/.." && pwd)"
cd "${root_dir}"

if [[ "${no_commit}" == "false" ]]; then
  if [[ -n "$(git status --porcelain)" ]]; then
    echo "error: working tree is dirty; commit or stash changes first (or pass --no-commit)" >&2
    exit 1
  fi
fi

if [[ ! -f VERSION ]]; then
  echo "error: VERSION file not found" >&2
  exit 1
fi

current_version="$(tr -d '[:space:]' < VERSION)"
if [[ ! "${current_version}" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
  echo "error: invalid semver in VERSION: ${current_version}" >&2
  exit 1
fi

major="${BASH_REMATCH[1]}"
minor="${BASH_REMATCH[2]}"
patch="${BASH_REMATCH[3]}"

case "${part}" in
  patch)
    patch=$((10#${patch} + 1))
    ;;
  minor)
    minor=$((10#${minor} + 1))
    patch=0
    ;;
  major)
    major=$((10#${major} + 1))
    minor=0
    patch=0
    ;;
esac

new_version="${major}.${minor}.${patch}"
today="$(date -u +%Y-%m-%d)"

if [[ "${no_commit}" == "false" ]] && git rev-parse --verify "refs/tags/v${new_version}" >/dev/null 2>&1; then
  echo "error: tag v${new_version} already exists" >&2
  exit 1
fi

printf '%s\n' "${new_version}" > VERSION

tmp_changelog="$(mktemp "${root_dir}/.changelog.XXXXXX")"
trap 'rm -f "${tmp_changelog}"' EXIT

if [[ ! -f CHANGELOG.md ]]; then
  cat > "${tmp_changelog}" <<EOF
# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [${new_version}] - ${today}

### Changed
- ${note}
EOF
else
  inserted=false
  skip_leading_blank=false
  while IFS= read -r line || [[ -n "${line}" ]]; do
    if [[ "${skip_leading_blank}" == "true" && -z "${line}" ]]; then
      skip_leading_blank=false
      continue
    fi
    skip_leading_blank=false

    if [[ "${inserted}" == "false" && "${line}" =~ ^##[[:space:]]+\[Unreleased\] ]]; then
      printf '%s\n\n' "${line}" >> "${tmp_changelog}"
      printf '## [%s] - %s\n\n### Changed\n- %s\n\n' "${new_version}" "${today}" "${note}" >> "${tmp_changelog}"
      inserted=true
      skip_leading_blank=true
      continue
    fi

    if [[ "${inserted}" == "false" && "${line}" =~ ^##[[:space:]]+\[ ]]; then
      printf '## [%s] - %s\n\n### Changed\n- %s\n\n' "${new_version}" "${today}" "${note}" >> "${tmp_changelog}"
      inserted=true
    fi

    printf '%s\n' "${line}" >> "${tmp_changelog}"
  done < CHANGELOG.md

  if [[ "${inserted}" == "false" ]]; then
    printf '\n## [%s] - %s\n\n### Changed\n- %s\n' "${new_version}" "${today}" "${note}" >> "${tmp_changelog}"
  fi
fi

mv "${tmp_changelog}" CHANGELOG.md

if [[ "${no_commit}" == "false" ]]; then
  git add VERSION CHANGELOG.md
  git commit -m "chore(release): v${new_version}" >&2
  git tag -a "v${new_version}" -m "v${new_version}"
fi

printf '%s\n' "${new_version}"
