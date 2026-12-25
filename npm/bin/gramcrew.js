#!/usr/bin/env node
'use strict';

// Runs the prebuilt gramcrew binary of the same version as this package.
// The first run downloads it from GitHub Releases and checks it against
// SHA256SUMS.txt. stdout carries the MCP protocol, so this file only ever
// writes to stderr.

const { spawn } = require('node:child_process');
const { createHash, randomUUID } = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { gunzipSync, inflateRawSync } = require('node:zlib');

const RELEASES = 'https://github.com/GramCrewHQ/telegram-mcp/releases';
const DOWNLOAD_TIMEOUT_MS = 5 * 60 * 1000;

// Node's platform and architecture to the names used by release-cli.yml.
const TARGETS = {
  'darwin/arm64': { os: 'darwin', arch: 'arm64' },
  'darwin/x64': { os: 'darwin', arch: 'amd64' },
  'linux/arm64': { os: 'linux', arch: 'arm64' },
  'linux/x64': { os: 'linux', arch: 'amd64' },
  'win32/x64': { os: 'windows', arch: 'amd64' },
};

function log(message) {
  process.stderr.write(`gramcrew: ${message}\n`);
}

function releaseTarget(platform, arch) {
  const target = TARGETS[`${platform}/${arch}`];
  if (!target) throw new Error(`No prebuilt gramcrew binary for ${platform}/${arch}. See ${RELEASES}`);
  return target;
}

function archiveName(version, target) {
  return `gramcrew_${version}_${target.os}_${target.arch}.${target.os === 'windows' ? 'zip' : 'tar.gz'}`;
}

function binaryName(target) {
  return target.os === 'windows' ? 'gramcrew.exe' : 'gramcrew';
}

function cacheDir(version, platform, env, home) {
  const base = platform === 'win32'
    ? env.LOCALAPPDATA || path.join(home, 'AppData', 'Local')
    : path.join(home, '.cache');
  return path.join(base, 'gramcrew-npm', `v${version}`);
}

function verifyChecksum(data, sums, name) {
  const entry = sums.split(/\r?\n/)
    .map((line) => /^([0-9a-f]{64}) [ *](.+)$/.exec(line))
    .find((match) => match && match[2] === name);
  if (!entry) throw new Error(`SHA256SUMS.txt has no entry for ${name}`);
  const actual = createHash('sha256').update(data).digest('hex');
  if (actual !== entry[1]) {
    throw new Error(`Checksum mismatch for ${name}: expected ${entry[1]}, got ${actual}`);
  }
}

// Archives are read in memory and only the binary's own entry is returned.
// Paths inside an archive never decide where a file is written.
function extractBinary(archive, target) {
  const wanted = binaryName(target);
  const binary = target.os === 'windows' ? readZip(archive, wanted) : readTar(gunzipSync(archive), wanted);
  if (!binary) throw new Error(`${wanted} is not in the archive`);
  return binary;
}

function readTar(tar, wanted) {
  const text = (start, end) => tar.toString('utf8', start, end).split('\0')[0];
  for (let at = 0; at + 512 <= tar.length && tar[at] !== 0;) {
    const size = parseInt(text(at + 124, at + 136), 8);
    const start = at + 512;
    if (!(size >= 0) || start + size > tar.length) throw new Error('The archive is damaged');
    const type = text(at + 156, at + 157);
    if ((type === '0' || type === '') && text(at, at + 100).replace(/^\.\//, '') === wanted) {
      return tar.subarray(start, start + size);
    }
    at = start + Math.ceil(size / 512) * 512;
  }
  return null;
}

function readZip(zip, wanted) {
  const end = zip.lastIndexOf(Buffer.from('PK\x05\x06', 'latin1'));
  if (end < 0) return null;
  let at = zip.readUInt32LE(end + 16);
  for (let left = zip.readUInt16LE(end + 10); left > 0; left--) {
    if (zip.readUInt32LE(at) !== 0x02014b50) throw new Error('The archive is damaged');
    const nameLength = zip.readUInt16LE(at + 28);
    if (zip.toString('utf8', at + 46, at + 46 + nameLength) === wanted) {
      const method = zip.readUInt16LE(at + 10);
      const packedSize = zip.readUInt32LE(at + 20);
      const size = zip.readUInt32LE(at + 24);
      const local = zip.readUInt32LE(at + 42);
      const start = local + 30 + zip.readUInt16LE(local + 26) + zip.readUInt16LE(local + 28);
      const packed = zip.subarray(start, start + packedSize);
      if (method !== 0 && method !== 8) throw new Error(`Unsupported zip method ${method}`);
      const data = method === 8 ? inflateRawSync(packed) : packed;
      if (data.length !== size) throw new Error('The archive is damaged');
      return data;
    }
    at += 46 + nameLength + zip.readUInt16LE(at + 30) + zip.readUInt16LE(at + 32);
  }
  return null;
}

async function download(url) {
  try {
    const response = await fetch(url, { signal: AbortSignal.timeout(DOWNLOAD_TIMEOUT_MS) });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    return Buffer.from(await response.arrayBuffer());
  } catch (err) {
    throw new Error(`Could not download ${url}: ${err.cause?.message || err.message}`);
  }
}

// Writes next to the final path and renames, so that a parallel or interrupted
// run never leaves a partial binary behind.
function save(file, data) {
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  const temporary = `${file}.${randomUUID()}.tmp`;
  try {
    fs.writeFileSync(temporary, data, { flag: 'wx', mode: 0o755 });
    fs.chmodSync(temporary, 0o755); // whatever the umask is
    try {
      fs.renameSync(temporary, file);
    } catch (err) {
      // Windows can't replace a binary that a parallel first run has started.
      if (!fs.existsSync(file)) throw err;
    }
  } finally {
    fs.rmSync(temporary, { force: true });
  }
}

async function install({ version, target, dir, download, log }) {
  const file = path.join(dir, binaryName(target));
  if (fs.existsSync(file)) return file;

  const name = archiveName(version, target);
  const base = `${RELEASES}/download/v${version}`;
  log(`Downloading ${name} (first run only)`);
  const [archive, sums] = await Promise.all([download(`${base}/${name}`), download(`${base}/SHA256SUMS.txt`)]);
  verifyChecksum(archive, sums.toString('utf8'), name);
  save(file, extractBinary(archive, target));
  log(`Checksum verified, saved to ${file}`);
  return file;
}

function run(file, args, pipeStreams) {
  // Register before spawn: the binary can report ready before spawn returns.
  // Ctrl+C in a terminal already reaches the binary. Without a terminal, an
  // MCP client signals only this process.
  process.on('SIGINT', () => { if (!process.stdin.isTTY) child.kill('SIGINT'); });
  for (const signal of ['SIGTERM', 'SIGHUP']) process.on(signal, () => child.kill(signal));

  const child = spawn(file, args, { stdio: pipeStreams ? 'pipe' : 'inherit' });
  if (pipeStreams) {
    // Desktop can provide JS streams instead of the host's file descriptors.
    child.stdin.on('error', (err) => {
      // A child that exits before initialize reports its own reason on stderr.
      if (err.code !== 'EPIPE' && err.code !== 'ECONNRESET') throw err;
    });
    process.stdin.pipe(child.stdin);
    child.stdout.pipe(process.stdout);
    child.stderr.pipe(process.stderr);
  }
  child.on('error', (err) => {
    log(`Could not start ${file}: ${err.message}`);
    process.exit(1);
  });
  child.on(pipeStreams ? 'close' : 'exit', (code, signal) => {
    if (!signal) process.exit(code);
    process.removeAllListeners(signal);
    process.kill(process.pid, signal);
  });
}

async function main(args = process.argv.slice(2), pipeStreams = false) {
  const { version } = require('../package.json');
  const target = releaseTarget(process.platform, process.arch);
  const dir = cacheDir(version, process.platform, process.env, os.homedir());
  run(await install({ version, target, dir, download, log }), args, pipeStreams);
}

module.exports = { main, archiveName, cacheDir, extractBinary, install, releaseTarget, verifyChecksum };

if (require.main === module) {
  main().catch((err) => {
    log(err.message);
    process.exit(1);
  });
}
