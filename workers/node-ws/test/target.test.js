const test = require('node:test');
const assert = require('node:assert/strict');
const { parseTarget, publicAddress, resolveTarget } = require('../src/target');

test('target syntax and public address policy', async () => {
  assert.deepEqual(parseTarget('Example.COM:443'), { hostname: 'example.com', port: 443 });
  assert.deepEqual(parseTarget('[2606:4700::1111]:443'), { hostname: '2606:4700::1111', port: 443 });
  for (const target of ['localhost:80', 'example.com', 'example.com:0', 'example.com:65536', 'example.com:80/path']) {
    assert.throws(() => parseTarget(target));
  }
  for (const ip of ['127.0.0.1', '10.0.0.1', '169.254.169.254', '100.64.0.1', '192.168.1.1', '192.0.2.1', '198.18.0.1', '203.0.113.1', '224.0.0.1', '::1', 'fd00::1', 'fe80::1', '2001:db8::1', '::ffff:127.0.0.1']) {
    assert.equal(publicAddress(ip), false, ip);
  }
  for (const ip of ['8.8.8.8', '192.0.0.9', '192.0.0.10', '2606:4700::1111']) {
    assert.equal(publicAddress(ip), true, ip);
  }
  await assert.rejects(resolveTarget('127.0.0.1:80'));
});
