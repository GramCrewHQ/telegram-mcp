#!/usr/bin/env bash
# Exercise both Node entry modes offline, with a stand-in for the cached CLI.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
archive=$(bash scripts/build-mcpb.sh "$work")
python3 -m zipfile -e "$archive" "$work"
cd "$work"
export HOME="$work" XDG_CACHE_HOME="$work"
version=$(jq -r .version manifest.json)
dir="$work/.cache/gramcrew-npm/v$version"
mkdir -p "$dir"
cat > "$dir/gramcrew" <<'JS'
#!/usr/bin/env node
const assert = require('node:assert/strict');
assert.deepEqual(process.argv.slice(2), ['mcp']);
assert.equal(process.env.GRAMCREW_TELEGRAM_API_ID || '', process.env.TEST_ID);
assert.equal(process.env.GRAMCREW_TELEGRAM_API_HASH || '', process.env.TEST_HASH);
process.stdin.pipe(process.stdout);
JS
chmod +x "$dir/gramcrew"
export TEST_ID='' TEST_HASH=''
export GRAMCREW_TELEGRAM_API_ID=$(jq -r .server.mcp_config.env.GRAMCREW_TELEGRAM_API_ID manifest.json)
export GRAMCREW_TELEGRAM_API_HASH=$(jq -r .server.mcp_config.env.GRAMCREW_TELEGRAM_API_HASH manifest.json)
entry=$(jq -r .server.entry_point manifest.json)
probe='{"jsonrpc":"2.0","method":"initialize","id":1}'
test "$(node -e 'import("./" + process.argv[1])' "$entry" <<<"$probe")" = "$probe"
export TEST_ID=123 TEST_HASH=example
export GRAMCREW_TELEGRAM_API_ID="$TEST_ID" GRAMCREW_TELEGRAM_API_HASH="$TEST_HASH"
test "$(node "$entry" mcp <<<"$probe")" = "$probe"

# A host can send initialize while the child is already closing its input.
cat > "$dir/gramcrew" <<'STUB'
#!/bin/sh
exec 0<&-
echo 'startup failed' >&2
exit 5
STUB
status=0
node -e '
  const { Readable } = require("node:stream");
  Object.defineProperty(process, "stdin", { value: Readable.from([process.argv[2].repeat(8192)]) });
  import("./" + process.argv[1]);
' "$entry" "$probe" 2>failure.log || status=$?
if [ "$status" != 5 ] || ! grep -qx 'startup failed' failure.log; then
  echo "Expected the CLI startup error and exit code 5, got $status" >&2
  exit 1
fi
