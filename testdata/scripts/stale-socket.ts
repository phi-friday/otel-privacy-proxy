#!/usr/bin/env bun
import assert from 'node:assert/strict';
import { createServer } from 'node:net';

const socketPath = process.argv[2];
assert.ok(socketPath);
createServer().listen(socketPath, () => process.exit(0));
