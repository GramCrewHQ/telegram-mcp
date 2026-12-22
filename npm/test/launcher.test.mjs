import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { deflateRawSync, gzipSync } from 'node:zlib';
import launcher from '../bin/gramcrew.js';

const { archiveName, cacheDir, extractBinary, install, releaseTarget, verifyChecksum } = launcher;
const here = path.dirname(fileURLToPath(import.meta.url));
const script = path.join(here, '..', 'bin', 'gramcrew.js');
const { version } = JSON.parse(fs.readFileSync(path.join(here, '..', 'package.json'), 'utf8'));
const unixOnly = { skip: process.platform === 'win32' && 'the fake binary is a shell script' };
const sha256 = (data) => createHash('sha256').update(data).digest('hex');

function tempDir(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gramcrew-npm-test-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  return dir;
}

function tarGz(entries) {
  const blocks = [];
  for (const { name, data = '', type = '0' } of entries) {
    const body = Buffer.from(data);
    const header = Buffer.alloc(512);
    header.write(name, 0);
    header.write(body.length.toString(8).padStart(11, '0'), 124);
    header.write(type, 156);
    header.write('ustar', 257);
    blocks.push(header, body, Buffer.alloc((512 - (body.length % 512)) % 512));
  }
  return gzipSync(Buffer.concat([...blocks, Buffer.alloc(1024)]));
}

function zip(entries) {
  const files = [];
  const directory = [];
  let offset = 0;
  for (const { name, data } of entries) {
    const body = Buffer.from(data);
    const packed = deflateRawSync(body);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(8, 8);
    local.writeUInt16LE(name.length, 26);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE(8, 10);
    central.writeUInt32LE(packed.length, 20);
    central.writeUInt32LE(body.length, 24);
    central.writeUInt16LE(name.length, 28);
    central.writeUInt32LE(offset, 42);
    files.push(local, Buffer.from(name), packed);
    directory.push(central, Buffer.from(name));
    offset += local.length + name.length + packed.length;
  }
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(Buffer.concat(directory).length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...files, ...directory, end]);
}

test('archive names match the ones release-cli.yml builds', () => {
  const workflow = fs.readFileSync(path.join(here, '../../.github/workflows/release-cli.yml'), 'utf8');
  const built = workflow.match(/for target in (.+); do/)[1].split(' ').sort();
  assert.ok(workflow.includes('name="gramcrew_${VERSION}_${os}_${arch}"'));
  assert.ok(workflow.includes('dist/$name.zip') && workflow.includes('dist/$name.tar.gz'));

  const supported = [['darwin', 'arm64'], ['darwin', 'x64'], ['linux', 'x64'], ['linux', 'arm64'], ['win32', 'x64']]
    .map(([platform, arch]) => releaseTarget(platform, arch));
  assert.deepEqual(supported.map(({ os, arch }) => `${os}/${arch}`).sort(), built);
  assert.deepEqual(supported.map((target) => archiveName('1.2.3', target)), [
    'gramcrew_1.2.3_darwin_arm64.tar.gz',
    'gramcrew_1.2.3_darwin_amd64.tar.gz',
    'gramcrew_1.2.3_linux_amd64.tar.gz',
    'gramcrew_1.2.3_linux_arm64.tar.gz',
    'gramcrew_1.2.3_windows_amd64.zip',
  ]);
});

test('unsupported systems are refused', () => {
  for (const [platform, arch] of [['win32', 'arm64'], ['linux', 'ia32'], ['freebsd', 'x64']]) {
    assert.throws(() => releaseTarget(platform, arch), /No prebuilt gramcrew binary/);
  }
});

test('the cache is separate for each version', () => {
  assert.equal(cacheDir('1.2.3', 'linux', {}, '/home/me'), path.join('/home/me', '.cache', 'gramcrew-npm', 'v1.2.3'));
  assert.equal(cacheDir('1.2.3', 'win32', { LOCALAPPDATA: '/local' }, '/me'), path.join('/local', 'gramcrew-npm', 'v1.2.3'));
  assert.equal(cacheDir('1.2.3', 'win32', {}, '/me'), path.join('/me', 'AppData', 'Local', 'gramcrew-npm', 'v1.2.3'));
});

test('checksum verification passes only for the listed hash', () => {
  const data = Buffer.from('archive');
  verifyChecksum(data, `${sha256('other')}  other.zip\n${sha256(data)}  a.tar.gz\n`, 'a.tar.gz');
  verifyChecksum(data, `${sha256(data)} *a.tar.gz\r\n`, 'a.tar.gz');
  assert.throws(() => verifyChecksum(Buffer.from('tampered'), `${sha256(data)}  a.tar.gz\n`, 'a.tar.gz'), /Checksum mismatch/);
  assert.throws(() => verifyChecksum(data, `${sha256(data)}  xa.tar.gz\n`, 'a.tar.gz'), /no entry/);
  assert.throws(() => verifyChecksum(data, `${sha256(data)}  aXtar.gz\n`, 'a.tar.gz'), /no entry/);
  assert.throws(() => verifyChecksum(data, '', 'a.tar.gz'), /no entry/);
});

test('only the binary is taken from an archive', () => {
  const entries = [
    { name: '../gramcrew', data: 'evil' },
    { name: '/gramcrew', data: 'evil' },
    { name: './README.md', data: 'x'.repeat(600) },
    { name: './gramcrew', data: 'good' },
  ];
  assert.equal(extractBinary(tarGz(entries), releaseTarget('linux', 'x64')).toString(), 'good');
  assert.throws(() => extractBinary(tarGz(entries.slice(0, 3)), releaseTarget('linux', 'x64')), /not in the archive/);
  assert.throws(() => extractBinary(tarGz([{ name: './gramcrew', type: '2' }]), releaseTarget('linux', 'x64')), /not in the archive/);

  const windows = [{ name: '../gramcrew.exe', data: 'evil' }, { name: 'gramcrew.exe', data: 'good' }];
  assert.equal(extractBinary(zip(windows), releaseTarget('win32', 'x64')).toString(), 'good');
  assert.throws(() => extractBinary(zip(windows.slice(0, 1)), releaseTarget('win32', 'x64')), /not in the archive/);
  assert.throws(() => extractBinary(Buffer.from('not a zip'), releaseTarget('win32', 'x64')), /not in the archive/);
});

test('install verifies, caches atomically and downloads once', async (t) => {
  const dir = path.join(tempDir(t), 'cache');
  const archive = tarGz([{ name: './gramcrew', data: 'binary' }]);
  const name = 'gramcrew_1.2.3_linux_amd64.tar.gz';
  const base = 'https://github.com/GramCrewHQ/telegram-mcp/releases/download/v1.2.3/';
  let sums = `${sha256('something else')}  ${name}\n`;
  const requested = [];
  const options = {
    version: '1.2.3',
    target: releaseTarget('linux', 'x64'),
    dir,
    log() {},
    async download(url) {
      requested.push(url);
      return url.endsWith('SHA256SUMS.txt') ? Buffer.from(sums) : archive;
    },
  };

  await assert.rejects(install(options), /Checksum mismatch/);
  assert.equal(fs.existsSync(dir), false, 'nothing is written before the check');

  sums = `${sha256(archive)}  ${name}\n`;
  requested.length = 0;
  const [first, second] = await Promise.all([install(options), install(options)]);
  assert.equal(first, path.join(dir, 'gramcrew'));
  assert.equal(second, first);
  assert.deepEqual([...new Set(requested)].sort(), [base + 'SHA256SUMS.txt', base + name].sort());
  assert.equal(fs.readFileSync(first, 'utf8'), 'binary');
  assert.deepEqual(fs.readdirSync(dir), ['gramcrew'], 'no temporary files stay behind');
  if (process.platform !== 'win32') assert.equal(fs.statSync(first).mode & 0o777, 0o755);

  requested.length = 0;
  await install(options);
  assert.deepEqual(requested, []);
});

// Runs the real launcher in a child process. fetch is replaced, so nothing
// goes over the network, and the binary is a shell script.
function setup(t, binary, checksum) {
  const home = tempDir(t);
  const name = archiveName(version, releaseTarget(process.platform, process.arch));
  const archive = tarGz([{ name: './gramcrew', data: `#!/bin/sh\n${binary}\n` }]);
  fs.writeFileSync(path.join(home, 'archive'), archive);
  fs.writeFileSync(path.join(home, 'sums'), `${checksum ?? sha256(archive)}  ${name}\n`);
  const preload = path.join(home, 'preload.cjs');
  fs.writeFileSync(preload, `
    const fs = require('node:fs');
    globalThis.fetch = async (url) => new Response(
      fs.readFileSync(__dirname + (String(url).endsWith('SHA256SUMS.txt') ? '/sums' : '/archive')));
  `);
  return { args: ['--require', preload, script], options: { env: { ...process.env, HOME: home } }, home };
}

test('stdout belongs to the binary, logs go to stderr', unixOnly, (t) => {
  const { args, options } = setup(t, 'printf "%s|" "$@"; cat; exit 7');
  const run = () => spawnSync(process.execPath, [...args, 'mcp', 'two words'], { ...options, input: '{"id":1}', encoding: 'utf8' });

  const first = run();
  assert.equal(first.stdout, 'mcp|two words|{"id":1}');
  assert.match(first.stderr, /Downloading/);
  assert.equal(first.status, 7);

  const cached = run();
  assert.equal(cached.stdout, first.stdout);
  assert.equal(cached.stderr, '');
});

test('a failed check keeps stdout empty and runs nothing', unixOnly, (t) => {
  const { args, options, home } = setup(t, 'echo started', sha256('other'));
  const result = spawnSync(process.execPath, args, { ...options, encoding: 'utf8' });
  assert.equal(result.stdout, '');
  assert.match(result.stderr, /Checksum mismatch/);
  assert.equal(result.status, 1);
  assert.equal(fs.existsSync(path.join(home, '.cache')), false);
});

test('signals reach the binary and its fate is passed on', unixOnly, async (t) => {
  const { args, options } = setup(t, `
    [ "$1" = die ] && kill -KILL $$
    trap 'exit 9' TERM
    echo ready
    while :; do sleep 0.05; done`);
  assert.equal(spawnSync(process.execPath, [...args, 'die'], options).signal, 'SIGKILL');

  const child = spawn(process.execPath, args, { ...options, stdio: ['ignore', 'pipe', 'ignore'] });
  child.stdout.once('data', () => child.kill('SIGTERM'));
  const code = await new Promise((resolve) => child.once('exit', resolve));
  assert.equal(code, 9);
});
