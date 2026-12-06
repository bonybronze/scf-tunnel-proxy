const test = require('node:test');
const assert = require('node:assert/strict');
const net = require('node:net');
const { once } = require('node:events');
const WebSocket = require('ws');
const { createTunnelServer } = require('../src/index');

test('protocol 2 authenticates and bridges binary TCP bytes and EOF', async t => {
  process.env.CLOUD_PROXY_TOKEN = 'test-token';
  t.after(() => { delete process.env.CLOUD_PROXY_TOKEN; });
  const echo = net.createServer(socket => socket.pipe(socket));
  echo.listen(0, '127.0.0.1');
  await once(echo, 'listening');
  t.after(() => echo.close());
  const server = createTunnelServer({
    resolveTarget: async () => ({ address: '127.0.0.1', family: 4 }),
    connectTarget: async () => net.connect({ host: '127.0.0.1', port: echo.address().port }),
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => server.close());
  const ws = new WebSocket(`ws://127.0.0.1:${server.address().port}/tunnel`, {
    headers: { 'X-Tunnel-Token': 'test-token', 'X-Tunnel-Protocol': '2', 'X-Tunnel-Target': 'example.com:443' },
  });
  t.after(() => ws.terminate());
  const ack = JSON.parse((await once(ws, 'message'))[0].toString());
  assert.equal(ack.ok, true);
  const payload = Buffer.from([0, 1, 2, 255]);
  ws.send(payload);
  assert.deepEqual((await once(ws, 'message'))[0], payload);
  ws.send('EOF');
  const eof = (await once(ws, 'message'))[0].toString();
  assert.equal(eof, 'EOF');
});

test('wrong token and invalid target never create an upstream socket', async t => {
  process.env.CLOUD_PROXY_TOKEN = 'test-token';
  t.after(() => { delete process.env.CLOUD_PROXY_TOKEN; });
  let calls = 0;
  const server = createTunnelServer({ connectTarget: async () => { calls++; throw Error('must not dial'); } });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => server.close());
  const url = `ws://127.0.0.1:${server.address().port}/tunnel`;
  await assert.rejects(new Promise((resolve, reject) => {
    const ws = new WebSocket(url, { headers: { 'X-Tunnel-Protocol': '2' } });
    ws.on('error', reject);
    ws.on('open', resolve);
  }));
  const ws = new WebSocket(url, { headers: { 'X-Tunnel-Token': 'test-token', 'X-Tunnel-Protocol': '2', 'X-Tunnel-Target': '127.0.0.1:80' } });
  const ack = JSON.parse((await once(ws, 'message'))[0].toString());
  assert.equal(ack.ok, false);
  assert.equal(calls, 0);
  ws.close();
});
