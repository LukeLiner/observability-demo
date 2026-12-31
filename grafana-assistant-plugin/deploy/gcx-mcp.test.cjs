const { test } = require('node:test');
const assert = require('node:assert/strict');
const { validateRunArgs, validateApiPath, DeniedError } = require('./gcx-mcp.cjs');

test('dashboard lists are compact by default and preserve explicit filters', () => {
  const args = validateRunArgs(['dashboards', 'list']);
  assert.equal(args[2], '--jq');
  assert.match(args[3], /metadata\.name/);
  const filtered = ['dashboards', 'list', '--jq', '.items | length'];
  assert.deepEqual(validateRunArgs(filtered), [...filtered, '--agent']);
});

test('read-only positionals are supported', () => {
  for (const args of [['dashboards', 'get', 'my-uid'], ['metrics', 'query', 'up', '--datasource', 'prometheus']]) {
    assert.deepEqual(validateRunArgs(args), [...args, '--agent']);
  }
  for (const args of [['dashboards', 'delete', 'my-uid'], ['dashboards', 'get', 'my-uid', '--config', '/tmp/x']]) {
    assert.throws(() => validateRunArgs(args), DeniedError);
  }
  assert.throws(() => validateApiPath('https://example.com/api/health'), DeniedError);
});
