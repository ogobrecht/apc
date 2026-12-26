import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFile, mkdir, writeFile } from 'node:fs/promises';
import { join, resolve } from 'node:path';
import { packageName, platforms, releaseVersion, repository } from './distribution.mjs';

const homepage = `https://github.com/${repository}`;

async function build(tag, assets, destination) {
  if (!assets || !destination) {
    throw new Error('Usage: node packaging/build.mjs vMAJOR.MINOR.PATCH ASSET_DIR NEW_OUTPUT_DIR');
  }
  const version = releaseVersion(tag);
  const checksums = new Map();
  for (const line of (await readFile(join(assets, 'SHA256SUMS'), 'utf8')).trimEnd().split(/\r?\n/)) {
    const match = /^([a-f0-9]{64}) [ *](apc-[\w.-]+)$/.exec(line);
    if (!match || checksums.has(match[2])) throw new Error('Invalid or duplicate SHA256SUMS entry');
    checksums.set(match[2], match[1]);
  }
  const releases = [];
  for (const { goOS, goArch, os, cpu, name } of platforms) {
    const windows = os === 'win32';
    const archive = `apc-${tag}-${goOS}-${goArch}.${windows ? 'zip' : 'tar.gz'}`;
    const path = resolve(assets, archive);
    const sha256 = createHash('sha256').update(await readFile(path)).digest('hex');
    if (checksums.get(archive) !== sha256) throw new Error(`Checksum mismatch or missing entry for ${archive}`);
    releases.push({ os, cpu, windows, archive, path, sha256, name });
  }

  const output = resolve(destination);
  await mkdir(output);
  const tarballDir = join(output, 'npm');
  await mkdir(tarballDir);
  const license = await readFile(new URL('../LICENSE', import.meta.url));
  const launcher = await readFile(new URL('./launcher.cjs', import.meta.url));
  const dependencies = {};
  const packages = [];
  for (const release of releases) {
    const executable = release.windows ? 'apc.exe' : 'apc';
    const [extractor, flag] = release.windows ? ['unzip', '-p'] : ['tar', '-xOf'];
    const binary = execFileSync(extractor, [flag, release.path, executable], {
      maxBuffer: 64 * 1024 * 1024, timeout: 30_000,
    });
    if (!binary.length) throw new Error(`Empty executable in ${release.archive}`);
    packages.push(await pack(release.name, {
      description: `APC executable for ${release.os} ${release.cpu}`,
      os: [release.os], cpu: [release.cpu], files: [executable],
    }, executable, binary));
    dependencies[release.name] = version;
  }
  packages.push(await pack(packageName, {
    description: 'Manage a local Podman pod from an apc.toml project configuration',
    engines: { node: '>=22' }, bin: { apc: 'launcher.cjs' },
    files: ['launcher.cjs'], optionalDependencies: dependencies,
  }, 'launcher.cjs', launcher));
  await writeFile(join(tarballDir, 'packages.json'), `${JSON.stringify(packages, null, 2)}\n`);
  await mkdir(join(output, 'Formula'));
  const systems = [['macos', 'darwin'], ['linux', 'linux']].map(([system, os]) => {
    const sections = [['intel', 'x64'], ['arm', 'arm64']].map(([arch, cpu]) => {
      const { archive, sha256 } = releases.find((release) => release.os === os && release.cpu === cpu);
      return `    on_${arch} do\n      url "${homepage}/releases/download/${tag}/${archive}"\n      sha256 "${sha256}"\n    end`;
    });
    return `  on_${system} do\n${sections.join('\n')}\n  end`;
  });
  await writeFile(join(output, 'Formula', 'apc.rb'), `class Apc < Formula
  desc "Manage a local Podman pod from an apc.toml project configuration"
  homepage "${homepage}"
  version "${version}"
  license "MIT"

${systems.join('\n\n')}

  def install
    bin.install "apc"
  end

  test do
    assert_equal "apc version #{version}", shell_output("#{bin}/apc --version").strip
  end
end
`);

  async function pack(name, metadata, file, contents) {
    const stage = join(output, name.slice('@ogobrecht/'.length));
    await mkdir(stage);
    const manifest = {
      name, version, license: 'MIT', repository: { type: 'git', url: `git+${homepage}.git` },
      ...metadata,
    };
    await writeFile(join(stage, 'package.json'), `${JSON.stringify(manifest, null, 2)}\n`);
    await writeFile(join(stage, 'LICENSE'), license);
    await writeFile(join(stage, file), contents, { mode: 0o755 });
    if (name === packageName) {
      await writeFile(join(stage, 'README.md'), `# APC\n\nInstall with \`npm install -g ${packageName}\`. Run \`apc --help\` to get started.\n\nRequires Node.js 22 or newer and a separate [Podman](https://podman.io/) installation. Keep npm optional dependencies enabled so npm can install the executable for your platform. See the [APC project](${homepage}) for usage.\n`);
    }
    const result = execFileSync('npm', ['pack', '--json', '--ignore-scripts', '--pack-destination', tarballDir], {
      cwd: stage, encoding: 'utf8', timeout: 120_000,
    });
    const [{ filename, integrity }] = JSON.parse(result);
    return { manifest, filename, integrity };
  }
}

try {
  await build(...process.argv.slice(2));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
