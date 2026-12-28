import assert from 'node:assert/strict';
import { exec, spawn } from 'node:child_process';
import { once } from 'node:events';
import { createServer } from 'node:http';
import { createReadStream } from 'node:fs';
import { access, copyFile, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { delimiter, dirname, join, resolve } from 'node:path';

const packagesDir = resolve(process.argv[2] ?? '');
const packages = JSON.parse(await readFile(join(packagesDir, 'packages.json'), 'utf8'));
const launcher = packages.find(({ manifest }) => manifest.name === '@ogobrecht/apc').manifest;
const windows = process.platform === 'win32';
const workspace = await mkdtemp(join(await realpath(tmpdir()), 'apc-npm-test-'));
const prefix = join(workspace, 'prefix');
const bin = windows ? prefix : join(prefix, 'bin');
const server = createServer((request, response) => {
  const path = decodeURIComponent(new URL(request.url, url).pathname).slice(1);
  const tarball = packages.find(({ filename }) => path === `tarballs/${filename}`);
  if (tarball) {
    response.writeHead(200, { 'Content-Type': 'application/octet-stream' });
    createReadStream(join(packagesDir, tarball.filename)).pipe(response);
    return;
  }
  const entry = packages.find(({ manifest }) => path === manifest.name);
  if (!entry) {
    response.writeHead(404).end();
    return;
  }
  const { manifest, filename, integrity } = entry;
  response.writeHead(200, { 'Content-Type': 'application/json' });
  response.end(JSON.stringify({
    name: path,
    'dist-tags': { latest: manifest.version },
    versions: {
      [manifest.version]: { ...manifest, dist: { tarball: `${url}/tarballs/${filename}`, integrity } },
    },
  }));
});
await new Promise((ready, fail) => server.once('error', fail).listen(0, '127.0.0.1', ready));
const url = `http://127.0.0.1:${server.address().port}`;
const env = {
  ...process.env,
  PATH: `${bin}${delimiter}${process.env.PATH}`,
  npm_config_registry: url,
  npm_config_cache: join(workspace, 'cache'),
  npm_config_userconfig: join(workspace, 'npmrc'),
  npm_config_prefix: prefix,
};

try {
  const install = `npm install -g @ogobrecht/apc@${launcher.version} --ignore-scripts --no-audit --no-fund`;
  await run(`${install} --include=optional`);
  await access(join(bin, windows ? 'apc.cmd' : 'apc'));
  const version = await run('apc --version');
  assert.equal(version.stdout.trim(), `apc version ${launcher.version}`);
  assert.equal(version.stderr, '');

  await writeFile(join(workspace, 'apc.toml'), `version = 1
[pod]
name = 'packaging-smoke-test'
[services.web]
image = 'docker.io/library/busybox:latest'
[[commands]]
name = 'packaging-probe'
command = [${JSON.stringify(process.execPath)}, 'probe.cjs']
`);
  await writeFile(join(workspace, 'probe.cjs'), `
const fs = require('node:fs');
if (process.argv[2] === 'terminal') {
  const attached = [process.stdin, process.stdout, process.stderr].every((stream) => stream.isTTY);
  console.log(String(attached));
} else if (process.argv[2] === 'interrupt') {
  console.log(String(process.pid));
  setTimeout(() => process.exit(38), 15_000);
} else {
  console.log(JSON.stringify({ args: process.argv.slice(2), stdin: fs.readFileSync(0, 'utf8') }));
  console.error('probe stderr');
  process.exitCode = 37;
}
`);
  const command = 'apc --config apc.toml packaging-probe';
  const result = await run(`${command} "two words" --literal`, { input: 'probe input\n', status: 37 });
  assert.deepEqual(JSON.parse(result.stdout), { args: ['two words', '--literal'], stdin: 'probe input\n' });
  assert.match(result.stderr, /^probe stderr\r?\n$/);
  if (!windows) {
    await writeFile(join(workspace, 'terminal.py'), `
import errno
import os
import pty

pid, terminal = pty.fork()
if pid == 0:
    os.execvp('apc', ['apc', '--config', 'apc.toml', 'packaging-probe', 'terminal'])
try:
    while True:
        try:
            data = os.read(terminal, 4096)
        except OSError as error:
            if error.errno != errno.EIO:
                raise
            break
        if not data:
            break
        os.write(1, data)
finally:
    os.close(terminal)
_, status = os.waitpid(pid, 0)
raise SystemExit(os.waitstatus_to_exitcode(status))
`);
    assert.equal((await run('python3 terminal.py')).stdout.trim(), 'true');
    await checkInterrupt(env);
    await writeFile(join(workspace, 'spawn-fallback.cjs'), 'process.execve = undefined;\n');
    await checkInterrupt({
      ...env, NODE_OPTIONS: [env.NODE_OPTIONS, '--require=./spawn-fallback.cjs'].filter(Boolean).join(' '),
    });
  }

  const { stdout: modules } = await run('npm root -g');
  const installed = join(modules.trim(), '@ogobrecht', 'apc');
  const packagedReadme = await readFile(join(installed, 'README.md'), 'utf8');
  const projectReadme = await readFile(new URL('../README.md', import.meta.url), 'utf8');
  assert.equal(packagedReadme.replaceAll('\r\n', '\n'), projectReadme.replaceAll('\r\n', '\n'));

  const isolatedLauncher = join(workspace, launcher.bin.apc);
  await mkdir(dirname(isolatedLauncher), { recursive: true });
  await copyFile(join(installed, 'package.json'), join(workspace, 'package.json'));
  await copyFile(join(installed, launcher.bin.apc), isolatedLauncher);
  const missing = await run(`node ${launcher.bin.apc} --version`, { status: 1 });
  assert.match(missing.stderr, /executable package .* is missing.*--include=optional/);
  console.log(`npm install verified on ${process.platform}/${process.arch} for ${launcher.version}`);
} finally {
  await new Promise((done) => server.close(done));
  await rm(workspace, { recursive: true, force: true, maxRetries: 3 });
}

async function checkInterrupt(environment) {
  const child = spawn(join(bin, 'apc'), ['--config', 'apc.toml', 'packaging-probe', 'interrupt'], {
    cwd: workspace, env: environment, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let stderr = '';
  let probePID;
  child.stdout.setEncoding('utf8').on('data', (data) => {
    stdout += data;
    if (!probePID && /^\d+\n$/.test(stdout)) {
      probePID = Number(stdout.trim());
      child.kill('SIGINT');
    }
  });
  child.stderr.setEncoding('utf8').on('data', (data) => { stderr += data; });
  const deadline = setTimeout(() => child.kill('SIGKILL'), 10_000);
  try {
    const [status, signal] = await once(child, 'close');
    assert.ok(probePID, `Interrupt probe did not start: ${stderr}`);
    assert.deepEqual([status, signal], [1, null], stderr);
    assert.match(stderr, /context canceled/);
    assert.throws(() => process.kill(probePID, 0), { code: 'ESRCH' });
  } finally {
    clearTimeout(deadline);
  }
}

function run(command, { input, status = 0 } = {}) {
  return new Promise((done, fail) => {
    const child = exec(command, { cwd: workspace, env, timeout: 120_000 }, (error, stdout, stderr) => {
      if ((error?.code ?? 0) === status) done({ stdout, stderr });
      else fail(new Error(`${command} expected exit ${status}, got ${error?.code ?? error?.signal ?? 0}\n${stdout}${stderr}`));
    });
    child.stdin.on('error', fail);
    child.stdin.end(input);
  });
}
