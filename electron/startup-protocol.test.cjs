const assert = require('node:assert/strict');
const { test } = require('node:test');
const { parseStartupRecord } = require('./dist/startup-protocol');

const encode = record => `QINGQIU_STARTUP ${JSON.stringify(record)}`;

test('reads readiness and errors without display parameters', () => {
  assert.deepEqual(parseStartupRecord(encode({ code: 'ready' })), { code: 'ready' });
  const record = { code: 'timezone_unavailable', diagnostic: 'Invalid timezone file at /data/tz.txt' };
  assert.deepEqual(parseStartupRecord(encode(record)), { ...record, params: {} });
});

test('reads required versions and optional link targets', () => {
  const version = {
    code: 'database_too_new',
    diagnostic: 'Database version 0.2.1 is newer than application 0.2.0',
    params: { applicationVersion: '0.2.0', databaseVersion: '0.2.1' },
  };
  assert.deepEqual(parseStartupRecord(encode(version)), version);

  const link = {
    code: 'upgrade_symbolic_link',
    diagnostic: 'Symbolic link in upgrade path',
    params: { path: '/data/aos', relatedPath: '/original' },
  };
  assert.deepEqual(parseStartupRecord(encode(link)), link);
  const linkWithoutTarget = { ...link, params: { path: '/data/aos' } };
  assert.deepEqual(parseStartupRecord(encode(linkWithoutTarget)), linkWithoutTarget);
});

test('rejects malformed messages and ignores unknown parameters', () => {
  const diagnostic = 'Upgrade failed';
  for (const record of [
    { code: 'unrecognized_error', diagnostic },
    { code: 'database_too_new', diagnostic, params: { databaseVersion: '0.2.1' } },
    { code: 'upgrade_symbolic_link', diagnostic, params: { path: 12 } },
    { code: 'upgrade_symbolic_link', diagnostic, params: { path: '/link', relatedPath: null } },
    { code: 'upgrade_independent_mount', diagnostic, params: { path: '' } },
    { code: 'port_conflict' },
    { code: 'ready', diagnostic },
  ]) {
    assert.equal(parseStartupRecord(encode(record)), undefined, JSON.stringify(record));
  }
  assert.equal(parseStartupRecord('QINGQIU_STARTUP {'), undefined);
  assert.equal(parseStartupRecord('Backend diagnostic'), undefined);
  assert.deepEqual(parseStartupRecord(encode({
    code: 'timezone_unavailable', diagnostic, params: { path: '/data/tz.txt' },
  })), { code: 'timezone_unavailable', diagnostic, params: {} });
});
