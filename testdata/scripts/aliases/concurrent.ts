#!/usr/bin/env bun
import assert from 'node:assert/strict';

import { createAlias } from '../../../src/aliases.ts';

const [, , home, start] = process.argv;
assert.ok(home && start);
await Bun.sleep(Math.max(0, Number(start) - Date.now()));
console.log(createAlias(home)('tool', 'Read'));
