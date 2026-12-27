import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { performance } from 'node:perf_hooks';
import { join, resolve } from 'node:path';
import { setTimeout } from 'node:timers/promises';
import { packageName, platforms, requirePublishedRelease } from './distribution.mjs';

const registry = 'https://registry.npmjs.org';

async function publish(tag, packageDirectory) {
  if (!packageDirectory) {
    throw new Error('Usage: node packaging/publish-npm.mjs vMAJOR.MINOR.PATCH PACKED_NPM_DIR');
  }
  const version = requirePublishedRelease(tag);

  const directory = resolve(packageDirectory);
  const packages = JSON.parse(await readFile(join(directory, 'packages.json'), 'utf8'));
  const expected = [...platforms.map(({ name }) => name), packageName];
  if (packages.length !== expected.length) throw new Error(`Expected ${platforms.length} platform packages and one launcher`);
  const entries = [];
  for (const name of expected) {
    const entry = packages.find(({ manifest }) => manifest.name === name);
    const filename = `ogobrecht-${name.slice('@ogobrecht/'.length)}-${version}.tgz`;
    if (!entry || entry.filename !== filename || entry.manifest.version !== version) {
      throw new Error(`Missing or invalid package for ${name}@${version}`);
    }
    const path = join(directory, filename);
    const integrity = `sha512-${createHash('sha512').update(await readFile(path)).digest('base64')}`;
    if (integrity !== entry.integrity) throw new Error(`Integrity mismatch for ${filename}`);
    entries.push({ name, path, integrity });
  }

  async function available({ name, integrity }) {
    const response = await fetch(`${registry}/${encodeURIComponent(name)}/${version}`, { signal: AbortSignal.timeout(15_000) });
    if (response.status === 404) return false;
    if (!response.ok) throw new Error(`npm registry lookup for ${name}@${version} returned HTTP ${response.status}`);
    const { dist } = await response.json();
    if (dist?.integrity !== integrity) throw new Error(`Published tarball differs for ${name}@${version}`);
    return true;
  }

  // Check for collisions before making changes and publish the launcher last.
  const existing = await Promise.all(entries.map(available));
  const pending = entries.filter((entry, index) => {
    if (existing[index]) console.log(`${entry.name}@${version} is already published with matching integrity.`);
    return !existing[index];
  });
  if (!pending.length) return;
  const latestResponse = await fetch(`${registry}/${encodeURIComponent(packageName)}/latest`, { signal: AbortSignal.timeout(15_000) });
  if (latestResponse.ok) {
    const { version: latest } = await latestResponse.json();
    const parts = version.split('.').map(BigInt);
    const current = latest.split('.').map(BigInt);
    for (const [index, part] of parts.entries()) {
      if (part < current[index]) throw new Error(`Refusing to move npm latest from ${latest} back to ${version}`);
      if (part > current[index]) break;
    }
  } else if (latestResponse.status !== 404) {
    throw new Error(`npm latest lookup returned HTTP ${latestResponse.status}`);
  }
  function submit(entry) {
    execFileSync('npm', ['publish', entry.path, '--access', 'public', '--tag', 'latest', '--ignore-scripts', '--registry', registry], {
      stdio: 'inherit', timeout: 120_000,
    });
  }

  async function waitForAvailability(uploaded) {
    const deadline = performance.now() + 10 * 60_000;
    let remaining = uploaded;
    while (remaining.length) {
      const visible = await Promise.all(remaining.map(available));
      remaining = remaining.filter((_, index) => !visible[index]);
      if (!remaining.length) return;
      if (performance.now() >= deadline) {
        const missing = remaining.map(({ name }) => `${name}@${version}`).join(', ');
        throw new Error(`Not yet visible: ${missing}. Retry using the same tarballs after npm processing finishes.`);
      }
      await setTimeout(10_000);
    }
  }

  // npm scans uploads before making them installable. Submit the platform
  // packages as a batch, and check availability before publishing the launcher.
  const pendingPlatforms = pending.filter(({ name }) => name !== packageName);
  for (const entry of pendingPlatforms) submit(entry);
  await waitForAvailability(pendingPlatforms);
  const launcher = pending.find(({ name }) => name === packageName);
  if (launcher) {
    submit(launcher);
    await waitForAvailability([launcher]);
  }
}

try {
  await publish(...process.argv.slice(2));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
