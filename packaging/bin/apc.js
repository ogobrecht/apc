#!/usr/bin/env node

import { spawn } from 'node:child_process';
import { createRequire } from 'node:module';
import { constants } from 'node:os';

const require = createRequire(import.meta.url);
const { name, optionalDependencies } = require('../package.json');

const { platform, arch } = process;
const packageName = `${name}-${platform}-${arch}`;
if (!Object.hasOwn(optionalDependencies, packageName)) {
  console.error(`APC has no npm executable for ${platform}/${arch}.`);
  process.exit(1);
}

let binary;
try {
  binary = require.resolve(`${packageName}/${platform === 'win32' ? 'apc.exe' : 'apc'}`);
} catch (error) {
  if (error.code !== 'MODULE_NOT_FOUND') throw error;
  console.error(`APC executable package ${packageName} is missing. Reinstall @ogobrecht/apc with optional dependencies enabled (--include=optional).`);
  process.exit(1);
}

const args = process.argv.slice(2);
if (platform !== 'win32' && typeof process.execve === 'function') {
  try {
    process.execve(binary, [binary, ...args], process.env);
  } catch (error) {
    console.error(`Could not start APC: ${error.message}`);
    process.exit(1);
  }
}

const child = spawn(binary, args, { stdio: 'inherit' });
const handlers = new Map();
for (const signal of platform === 'win32' ? ['SIGINT', 'SIGBREAK'] : ['SIGINT', 'SIGTERM', 'SIGHUP']) {
  // The Windows console sends Ctrl+C and Ctrl+Break to both processes.
  const handler = () => {
    if (platform !== 'win32') child.kill(signal);
  };
  handlers.set(signal, handler);
  process.on(signal, handler);
}
child.once('error', (error) => {
  console.error(`Could not start APC: ${error.message}`);
  process.exitCode = 1;
});
child.once('close', (status, signal) => {
  for (const [name, handler] of handlers) process.off(name, handler);
  process.exitCode = status ?? (signal ? 128 + constants.signals[signal] : 1);
});
