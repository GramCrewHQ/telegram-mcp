#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
bash .github/check-server.sh "$@"
python3 - <<'PY'
import json
import re
from pathlib import Path
import yaml

def check(ok, context):
    if not ok:
        raise SystemExit(f"Invalid bundle: {context}")

def read(path):
    return json.loads(Path(path).read_text(encoding="utf8"))

version = read("server.json")["version"]
check(read("npm/package.json")["version"] == version, "npm version")
servers = {"gramcrew": {"command": "gramcrew", "args": ["mcp"]}}
check(read(".mcp.json") == {"mcpServers": servers}, ".mcp.json")
plugin = read(".claude-plugin/plugin.json")
gemini = read("gemini-extension.json")
for manifest in (plugin, gemini):
    check(manifest["name"] == "gramcrew-telegram" and manifest["version"] == version
          and manifest["description"].strip(), "extension metadata")
check(plugin["skills"] == "./skills" and plugin["mcpServers"] == "./.mcp.json"
      and plugin["license"] == "Apache-2.0" and plugin["author"]["name"]
      and plugin["displayName"], "Claude plugin")
check(gemini["contextFileName"] == "GEMINI.md" and gemini["mcpServers"] == servers, "Gemini")
variables = {"GRAMCREW_TELEGRAM_API_" + key.upper(): key for key in ("id", "hash")}
settings = {s["envVar"]: s for s in gemini["settings"]}
check(settings.keys() == variables.keys() and settings["GRAMCREW_TELEGRAM_API_HASH"]["sensitive"] is True,
      "Gemini settings")
bundle = read("mcpb/manifest.json.tmpl")
server = bundle["server"]
config = server["mcp_config"]
check(bundle["manifest_version"] == "0.3" and bundle["version"] == version
      and server["type"] == config["command"] == "node" and server["entry_point"] == "server/index.js"
      and config["args"] == ["@{__dirname}/server/index.js", "mcp"], "MCPB launcher")
for env, suffix in variables.items():
    key = "api_" + suffix
    field = bundle["user_config"][key]
    check(field["sensitive"] is True and field["required"] is False
          and field["type"] == "string" and field["default"] == "" and field["title"].strip()
          and config["env"][env] == "@{user_config." + key + "}", key)

tools = {t["name"] for t in read("packs/core-pack/manifest.json")["tools"]}
skills = list(Path("skills").glob("*/SKILL.md"))
check({p.parent.name for p in skills} == {"gramcrew-" + s for s in
      ("morning-brief", "client-actions", "safe-draft", "cross-chat-search")}, "skill directories")
for path in skills:
    source = path.read_text(encoding="utf8")
    match = re.match(r"^---\n(.*?)\n---\n", source, re.S)
    check(match, path)
    meta = yaml.safe_load(match[1])
    name, desc = meta["name"], meta["description"]
    check(name == path.parent.name and len(name) <= 64 and re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", name)
          and isinstance(desc, str) and desc.strip() and len(desc) <= 1024
          and meta["license"] == "Apache-2.0" and meta["compatibility"] and meta["metadata"], path)
    refs = set(re.findall(r"\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b", source)) - {"matching_accounts", "chat_id"}
    check(refs and refs <= tools, f"{path} unknown tools {refs - tools}")

blocked = re.compile(r"\$|/mo|pricing|discount|passwords|(?<!telegram )login codes|attacks|—", re.I)
for root in map(Path, ("skills", "GEMINI.md", ".claude-plugin", "gemini-extension.json", "mcpb")):
    for path in root.rglob("*") if root.is_dir() else [root]:
        if not path.is_dir():
            check(not blocked.search(path.read_text(encoding="utf8")), f"{path} wording")
PY
bash scripts/test-mcpb.sh
