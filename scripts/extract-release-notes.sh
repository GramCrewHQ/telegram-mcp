#!/usr/bin/env bash
# Run from the repository root. Exit 3 only for a missing prerelease section.
set -euo pipefail
python3 - "${1:?usage: extract-release-notes.sh vX.Y.Z}" "${GITHUB_REPOSITORY:-GramCrewHQ/telegram-mcp}" <<'PY'
import re
import sys
from pathlib import Path
from urllib.parse import urljoin

tag, repo = sys.argv[1:]
if not re.fullmatch(r"v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?", tag):
    sys.exit(f"Invalid release tag: {tag}")

version = re.escape(tag[1:])
changelog = Path("CHANGELOG.md").read_text(encoding="utf-8")
heading = re.search(
    rf"^##[ \t]+(?:\[{version}\]|{version})(?:[ \t]+-[ \t]+\d{{4}}-\d{{2}}-\d{{2}})?[ \t]*$",
    changelog, re.MULTILINE,
)
if not heading:
    print(f"CHANGELOG.md: missing section for {tag}", file=sys.stderr)
    sys.exit(3 if "-" in tag else 1)

body = re.split(r"^##[ \t]+", changelog[heading.end():], maxsplit=1, flags=re.MULTILINE)[0]
body = re.sub(r"^(?:[ \t]*\n)+|(?:\n[ \t]*)+\Z", "", body)
if not body.strip():
    sys.exit(f"CHANGELOG.md: empty section for {tag}")

base = f"https://github.com/{repo}/blob/{tag}/"
body = re.sub(r"\]\((?![#/])([^\s)]+)", lambda m: "](" + urljoin(base, m[1]), body)
updates = "https://gramcrew.com/updates"
print(body)
if updates not in body:
    print(f"\nFull release notes: {updates}")
PY
