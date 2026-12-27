import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const names = [
  '@ogobrecht/apc-darwin-x64', '@ogobrecht/apc-darwin-arm64',
  '@ogobrecht/apc-linux-x64', '@ogobrecht/apc-linux-arm64',
  '@ogobrecht/apc-win32-x64', '@ogobrecht/apc-win32-arm64',
  '@ogobrecht/apc',
];

test('a matching published artifact can be retried after latest advances', (t) => {
  const { state, publish } = fixture(t);
  state.latest = '0.4.0';
  for (const name of names) state.published[name] = state.artifacts[name].integrity;

  const result = publish();
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(state.publications, []);
});

test('a registry collision stops publication before any package is written', (t) => {
  const { state, publish } = fixture(t);
  state.published['@ogobrecht/apc'] = 'sha512-different-artifact';

  const result = publish();
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /Published tarball differs for @ogobrecht\/apc@0\.3\.1/);
  assert.deepEqual(state.publications, []);
});

test('a retry completes a partial publication and publishes the launcher last', (t) => {
  const { state, publish } = fixture(t);
  state.failAfter = 2;

  const first = publish();
  assert.equal(first.status, 1, first.stderr);
  assert.match(first.stderr, /Simulated publish failure/);
  assert.equal(state.publications.length, 2);
  assert.ok(!state.publications.includes('@ogobrecht/apc'));

  delete state.failAfter;
  const retry = publish();
  assert.equal(retry.status, 0, retry.stderr);
  assert.deepEqual(new Set(state.publications), new Set(names));
  assert.equal(state.publications.at(-1), '@ogobrecht/apc');
});

test('a retry with missing packages may not move latest backward', (t) => {
  const { state, publish } = fixture(t);
  state.latest = '0.4.0';

  const result = publish();
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /Refusing to move npm latest from 0\.4\.0 back to 0\.3\.1/);
  assert.deepEqual(state.publications, []);
});

test('all platform uploads are submitted before waiting for npm scans', (t) => {
  const { state, publish } = fixture(t);
  state.scanPlatformsTogether = true;

  const result = publish();
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(state.publications, names);
});

function fixture(t) {
  const directory = mkdtempSync(join(tmpdir(), 'apc-publisher-test-'));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  const packages = names.map((name) => {
    const filename = `ogobrecht-${name.split('/')[1]}-0.3.1.tgz`;
    const bytes = Buffer.from(`Test artifact for ${name}\n`);
    writeFileSync(join(directory, filename), bytes);
    const integrity = `sha512-${createHash('sha512').update(bytes).digest('base64')}`;
    return { manifest: { name, version: '0.3.1' }, filename, integrity };
  });
  writeFileSync(join(directory, 'packages.json'), JSON.stringify(packages));
  const artifacts = Object.fromEntries(packages.map((entry) => [entry.manifest.name, entry]));
  const state = { artifacts, published: {}, publications: [] };
  const stateFile = join(directory, 'registry.json');
  const registry = new URL('./test/registry.mjs', import.meta.url);
  const publisher = fileURLToPath(new URL('./publish-npm.mjs', import.meta.url));

  return {
    state,
    publish() {
      writeFileSync(stateFile, JSON.stringify(state));
      const result = spawnSync(process.execPath, ['--import', registry.href, publisher, 'v0.3.1', directory], {
        encoding: 'utf8', env: { ...process.env, APC_TEST_REGISTRY: stateFile }, timeout: 15_000,
      });
      if (result.error) throw result.error;
      Object.assign(state, JSON.parse(readFileSync(stateFile, 'utf8')));
      return result;
    },
  };
}
