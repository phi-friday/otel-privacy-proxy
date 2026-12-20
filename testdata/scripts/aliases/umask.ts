#!/usr/bin/env bun
import assert from 'node:assert/strict';

import { createAlias } from '../../../src/aliases.ts';

const home = process.argv[2];
assert.ok(home);
process.umask(0o400);
console.log(createAlias(home)('tool', 'Read'));
assert.equal(process.umask(), 0o400);
