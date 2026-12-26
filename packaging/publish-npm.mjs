import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { setTimeout } from 'node:timers/promises';

const registry = 'https://registry.npmjs.org';
const launcher = '@ogobrecht/apc';
const platforms = ['darwin', 'linux', 'win32'].flatMap((os) => ['x64', 'arm64'].map((cpu) => `${launcher}-${os}-${cpu}`));

async function publish(tag, packageDirectory) {
  if (!/^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(tag ?? '') || !packageDirectory) {
    throw new Error('Usage: node packaging/publish-npm.mjs vMAJOR.MINOR.PATCH PACKED_NPM_DIR');
  }
  const version = tag.slice(1);
  const repository = 'ogobrecht/apc';
  const release = JSON.parse(execFileSync('gh', [
    'release', 'view', tag, '--repo', repository, '--json', 'tagName,isDraft,isPrerelease,publishedAt',
  ], { encoding: 'utf8', timeout: 30_000 }));
  if (release.tagName !== tag || release.isDraft || release.isPrerelease || !release.publishedAt) {
    throw new Error(`${tag} must be a published GitHub Release without the prerelease flag.`);
  }

  const directory = resolve(packageDirectory);
  const packages = JSON.parse(await readFile(join(directory, 'packages.json'), 'utf8'));
  const expected = [...platforms, launcher];
  if (packages.length !== expected.length) throw new Error('Expected six platform packages and one launcher');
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
  const latestResponse = await fetch(`${registry}/${encodeURIComponent(launcher)}/latest`, { signal: AbortSignal.timeout(15_000) });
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
  for (const [index, entry] of entries.entries()) {
    if (existing[index]) {
      console.log(`${entry.name}@${version} is already published with matching integrity.`);
      continue;
    }
    execFileSync('npm', ['publish', entry.path, '--access', 'public', '--tag', 'latest', '--ignore-scripts', '--registry', registry], {
      stdio: 'inherit', timeout: 120_000,
    });
    let visible = false;
    for (let attempt = 0; attempt < 5; attempt++) {
      if (await available(entry)) {
        visible = true;
        break;
      }
      await setTimeout(2000);
    }
    if (!visible) throw new Error(`${entry.name}@${version} is not yet visible. Retry using the same tarballs.`);
  }
}

try {
  await publish(...process.argv.slice(2));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
