import { execFileSync } from 'node:child_process';

export const repository = 'ogobrecht/apc';
export const packageName = '@ogobrecht/apc';

export const platforms = ['darwin', 'linux', 'windows'].flatMap((goOS) =>
  ['amd64', 'arm64'].map((goArch) => {
    const os = goOS === 'windows' ? 'win32' : goOS;
    const cpu = goArch === 'amd64' ? 'x64' : goArch;
    return { goOS, goArch, os, cpu, name: `${packageName}-${os}-${cpu}` };
  }),
);

export function releaseVersion(tag) {
  if (!/^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(tag ?? '')) {
    throw new Error('Expected a release tag in vMAJOR.MINOR.PATCH form.');
  }
  return tag.slice(1);
}

export function requirePublishedRelease(tag, { stable = true } = {}) {
  const version = releaseVersion(tag);
  const release = JSON.parse(execFileSync('gh', [
    'release', 'view', tag, '--repo', repository, '--json', 'tagName,isDraft,isPrerelease,publishedAt',
  ], { encoding: 'utf8', timeout: 30_000 }));
  if (release.tagName !== tag || release.isDraft || !release.publishedAt || (stable && release.isPrerelease)) {
    const qualifier = stable ? ' without the prerelease flag' : '';
    throw new Error(`${tag} must be a published GitHub Release${qualifier}.`);
  }
  return version;
}

export function downloadRelease(tag, directory, options) {
  requirePublishedRelease(tag, options);
  execFileSync('gh', ['release', 'download', tag, '--repo', repository, '--dir', directory], {
    stdio: 'inherit', timeout: 120_000,
  });
}
