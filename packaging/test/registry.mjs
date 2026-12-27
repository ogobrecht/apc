import childProcess from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { syncBuiltinESMExports } from 'node:module';
import { basename } from 'node:path';

const stateFile = process.env.APC_TEST_REGISTRY;
const state = JSON.parse(readFileSync(stateFile, 'utf8'));
const launcher = '@ogobrecht/apc';
const platformNames = Object.keys(state.artifacts).filter((name) => name !== launcher);
const visible = new Set();

globalThis.fetch = async (url) => {
  const { origin, pathname } = new URL(url);
  if (origin !== 'https://registry.npmjs.org') throw new Error(`Unexpected registry: ${origin}`);
  const [, encodedName, version] = pathname.split('/');
  const name = decodeURIComponent(encodedName);
  if (name === launcher && version === 'latest') {
    return state.latest ? Response.json({ version: state.latest }) : new Response(null, { status: 404 });
  }
  if (version !== '0.3.1' || !Object.hasOwn(state.artifacts, name)) {
    throw new Error(`Unexpected registry lookup: ${pathname}`);
  }
  if (state.scanPlatformsTogether && name !== launcher && !platformNames.every((key) => state.published[key])) {
    return new Response(null, { status: 404 });
  }
  const integrity = state.published[name];
  if (integrity) visible.add(name);
  return integrity ? Response.json({ dist: { integrity } }) : new Response(null, { status: 404 });
};

childProcess.execFileSync = (command, args) => {
  if (command === 'gh' && args[0] === 'release' && args[1] === 'view' && args[2] === 'v0.3.1') {
    return JSON.stringify({ tagName: args[2], isDraft: false, isPrerelease: false, publishedAt: '2026-01-01T00:00:00Z' });
  }
  if (command === 'npm' && args[0] === 'publish') {
    const name = Object.keys(state.artifacts).find((key) => state.artifacts[key].filename === basename(args[1]));
    if (!name) throw new Error(`Unexpected publication: ${args[1]}`);
    if (state.publications.length === state.failAfter) throw new Error(`Simulated publish failure for ${name}`);
    if (state.published[name]) throw new Error(`Duplicate publication: ${name}`);
    if (state.scanPlatformsTogether && name === launcher && !platformNames.every((key) => visible.has(key))) {
      throw new Error('Launcher published before all platform packages became visible');
    }
    state.published[name] = state.artifacts[name].integrity;
    state.publications.push(name);
    writeFileSync(stateFile, JSON.stringify(state));
    return;
  }
  throw new Error(`Unexpected command: ${command} ${args.join(' ')}`);
};
syncBuiltinESMExports();
