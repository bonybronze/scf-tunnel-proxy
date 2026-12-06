import http from 'node:http';
import { timingSafeEqual } from 'node:crypto';
import { pathToFileURL } from 'node:url';
import { WebSocketServer } from 'ws';
import { resolveTarget, connectTarget } from './target.js';

function authorized(request, token) {
  if (!token) return false;
  const supplied = request.headers['x-tunnel-token'] || '';
  const a = Buffer.from(Array.isArray(supplied) ? supplied[0] : supplied);
  const b = Buffer.from(token);
  return a.length === b.length && timingSafeEqual(a, b);
}

function rejectUpgrade(socket, status, message) {
  socket.end(`HTTP/1.1 ${status} ${message}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`);
}

function createTunnelServer(options = {}) {
  const resolve = options.resolveTarget || resolveTarget;
  const connect = options.connectTarget || connectTarget;
  const wss = new WebSocketServer({ noServer: true, maxPayload: 256 * 1024 });
  const server = http.createServer((request, response) => {
    if (request.url === '/health') {
      response.setHeader('Content-Type', 'application/json');
      response.end(JSON.stringify({ status: 'ok', protocol: 2 }));
      return;
    }
    response.statusCode = 426;
    response.end('WebSocket required');
  });

  server.on('upgrade', (request, socket, head) => {
    let url;
    try { url = new URL(request.url, 'http://localhost'); } catch { rejectUpgrade(socket, 400, 'Bad Request'); return; }
    if (url.pathname !== '/tunnel') { rejectUpgrade(socket, 404, 'Not Found'); return; }
    const token = process.env.CLOUD_PROXY_TOKEN || process.env.CLOUDPROXY_NODE_TOKEN || '';
    if (!authorized(request, token)) { rejectUpgrade(socket, 403, 'Forbidden'); return; }
    if (request.headers['x-tunnel-protocol'] !== '2') { rejectUpgrade(socket, 400, 'Protocol 2 required'); return; }

    wss.handleUpgrade(request, socket, head, ws => {
      bridge(ws, request, resolve, connect).catch(() => ws.close(1011));
    });
  });
  return server;
}

async function bridge(ws, request, resolve, connect) {
  let target;
  let ready = false;
  let closed = false;
  let clientEOF = false;
  let total = 0;
  let pending = 0;
  let chain = Promise.resolve();
  const maxBytes = 128 * 1024 * 1024;
  const account = size => {
    total += size;
    if (total > maxBytes) throw Error('connection traffic limit reached');
  };
  const close = (code = 1000) => {
    if (closed) return;
    closed = true;
    clearInterval(idleTimer);
    clearTimeout(lifeTimer);
    try { ws.close(code); } catch { /* closed */ }
    target?.destroy();
  };
  const idleTimer = setInterval(() => {
    if (Date.now() - lastActivity > 120000) close(1011);
  }, 5000);
  const lifeTimer = setTimeout(() => close(1011), 7200000);
  let lastActivity = Date.now();

  ws.on('close', () => close());
  ws.on('error', () => close(1011));
  ws.on('message', (data, isBinary) => {
    if (closed) return;
    if (!ready) { close(1011); return; }
    if (!isBinary && data.toString() !== 'EOF') { close(1003); return; }
    const bytes = isBinary ? data : Buffer.alloc(0);
    const size = bytes.byteLength;
    if (pending + size > 1024 * 1024) { close(1009); return; }
    pending += size;
    chain = chain.then(async () => {
      if (closed) return;
      lastActivity = Date.now();
      if (!isBinary) { clientEOF = true; target.end(); return; }
      if (clientEOF) throw Error('data after EOF');
      account(size);
      if (!target.write(bytes)) await new Promise((resolveDrain, rejectDrain) => {
        target.once('drain', resolveDrain);
        target.once('error', rejectDrain);
      });
    }).catch(() => close(1011)).finally(() => { pending -= size; });
  });

  try {
    const destination = await resolve(request.headers['x-tunnel-target']);
    target = await connect(destination);
    ws.send(JSON.stringify({ ok: true }));
    ready = true;
    target.on('data', chunk => {
      if (closed) return;
      try { account(chunk.byteLength); } catch { close(1009); return; }
      lastActivity = Date.now();
      if (ws.bufferedAmount > 1024 * 1024) target.pause();
      ws.send(chunk, { binary: true }, () => {
        if (!closed && ws.bufferedAmount <= 1024 * 1024) target.resume();
      });
    });
    target.on('end', () => { if (!closed) ws.send('EOF'); });
    target.on('error', () => close(1011));
    target.on('close', () => close());
  } catch (error) {
    if (!closed) {
      try { ws.send(JSON.stringify({ ok: false, error: 'target', detail: String(error?.message || 'target connection failed').slice(0, 256) })); } catch { /* closed */ }
    }
    close(1000);
  }
}

const server = createTunnelServer();
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const port = Number(process.env.PORT || process.env._FAAS_RUNTIME_PORT || 9000);
  server.listen(port, '0.0.0.0');
}

export { createTunnelServer, bridge };
export default server;
