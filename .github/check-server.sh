#!/usr/bin/env bash
set -euo pipefail

# OCI packages carry the tag in the identifier, npm packages have a version.
# Check both against the server version. release-cli.yml expects OCI first.
jq -es --arg tag "${1:-}" '
  length == 1 and (.[0] | .version as $version |
    .name == "io.github.GramCrewHQ/telegram-mcp" and
    (.description | type == "string" and length > 0 and length <= 100) and
    .repository == {source: "github", url: "https://github.com/GramCrewHQ/telegram-mcp"} and
    .websiteUrl == "https://gramcrew.com" and
    (.version | test("^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.-]+)?$")) and
    ($tag == "" or $tag == "v" + .version) and
    (.packages | length == 2) and
    (.packages[0] |
      .registryType == "oci" and
      .identifier == "ghcr.io/gramcrewhq/telegram-mcp:v" + $version) and
    (.packages[1] |
      .registryType == "npm" and
      .identifier == "@gramcrew/telegram-mcp" and
      .version == $version) and
    all(.packages[];
      .transport.type == "stdio" and
      .packageArguments[0].value == "mcp" and
      (.environmentVariables | INDEX(.name) |
        .GRAMCREW_TELEGRAM_API_ID.isRequired == true and
        .GRAMCREW_TELEGRAM_API_HASH.isRequired == true and
        .GRAMCREW_TELEGRAM_API_HASH.isSecret == true)))
' server.json >/dev/null || { echo "Invalid server.json or mismatched release tag" >&2; exit 1; }

grep -Fq "io.modelcontextprotocol.server.name=\"$(jq -r .name server.json)\"" Dockerfile || {
  echo "Dockerfile registry label must match server.json" >&2
  exit 1
}

# The MCP Registry accepts the npm package only if it names this server.
jq -e --slurpfile server server.json '
  .name == $server[0].packages[1].identifier and .mcpName == $server[0].name
' npm/package.json >/dev/null || {
  echo "npm/package.json name and mcpName must match server.json" >&2
  exit 1
}

# Check decoded JSON without publishing internal names in this repository.
python3 - <<'PYTHON'
import hashlib
import json

blocked = {
    7: "46f5c054391561c50a7bd2de13d0520769fa3e70913fa1f7684d34701e769089",
    8: "8e632e02dfbef5420633ad51590da49d37103e4c5b80358f436c8e3eb6bd6e09",
}
with open("server.json", encoding="utf-8") as source:
    data = json.dumps(json.load(source)).lower().encode()
for size, digest in blocked.items():
    for start in range(len(data) - size + 1):
        if hashlib.sha256(data[start:start + size]).hexdigest() == digest:
            raise SystemExit("Internal name in server.json")
PYTHON
