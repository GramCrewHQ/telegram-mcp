#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
python3 - "${1:-.cx/outbox}" <<'PY'
import json
import sys
import zipfile
from pathlib import Path

out = Path(sys.argv[1]) / "gramcrew-telegram-mcp.mcpb"
out.parent.mkdir(parents=True, exist_ok=True)
manifest = Path("mcpb/manifest.json.tmpl").read_text().replace("@{", "${")
package = json.loads(Path("npm/package.json").read_text())
version = json.loads(Path("server.json").read_text())["version"]
if not json.loads(manifest)["version"] == package["version"] == version:
    sys.exit("Bundle and launcher versions differ")
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as archive:
    archive.writestr("manifest.json", manifest)
    archive.writestr("package.json", json.dumps({"version": package["version"]}))
    archive.write("npm/bin/gramcrew.js", "server/gramcrew.js")
    archive.write("mcpb/index.js", "server/index.js")
    archive.write("LICENSE")
print(out)
PY
