#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
extract="$PWD/scripts/extract-release-notes.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
unset GITHUB_REPOSITORY

cat > CHANGELOG.md <<'MD'
## Unreleased
Pending

## [0.6.1] - 2026-12-30

Maintenance.

### Changed
- Publishing


## 0.6.0
[More](README.md#who-waits-for-your-answer) and [site](https://example.org)
## [0.5.0]
[Guide](docs/guide.md)
## 0.7.0-rc.2

## 0.4.0 - 2026-10-01

## 0.3.0
Older
MD

bash "$extract" v0.6.1 > actual
diff -u - actual <<'MD'
Maintenance.

### Changed
- Publishing

Full release notes: https://gramcrew.com/updates
MD
bash "$extract" v0.6.0 > actual
diff -u - actual <<'MD'
[More](https://github.com/GramCrewHQ/telegram-mcp/blob/v0.6.0/README.md#who-waits-for-your-answer) and [site](https://example.org)

Full release notes: https://gramcrew.com/updates
MD
GITHUB_REPOSITORY=owner/repo bash "$extract" v0.5.0 > actual
grep -Fxq '[Guide](https://github.com/owner/repo/blob/v0.5.0/docs/guide.md)' actual

expect_error() {
  local status=0
  bash "$extract" "$1" > actual 2> error || status=$?
  test "$status" = "$2"
  test ! -s actual
  grep -Fq "${1#v}" error
}
expect_error v9.9.9 1
expect_error v0.4.0 1
expect_error v0.7.0-rc.1 3
expect_error v0.7.0-rc.2 1

cat > CHANGELOG.md <<'MD'
## 0.7.0-rc.1 - 2026-12-31
Preview
## 0.6.0
[Details](https://gramcrew.com/updates)
MD
bash "$extract" v0.7.0-rc.1 > actual
grep -Fxq Preview actual
bash "$extract" v0.6.0 > actual
diff -u - actual <<'MD'
[Details](https://gramcrew.com/updates)
MD
