import tls from 'node:tls';

export const runtime = 'nodejs';
export const dynamic = 'force-dynamic';

// Fixed destination: this probe is intentionally not an open proxy.
function probeTLS() {
  return new Promise(resolve => {
    let settled = false;
    const socket = tls.connect({
      host: 'example.com', port: 443, servername: 'example.com',
      rejectUnauthorized: true, timeout: 8000,
    });
    const finish = result => {
      if (settled) return;
      settled = true;
      socket.destroy();
      resolve(result);
    };
    socket.on('secureConnect', () => {
      socket.write('HEAD / HTTP/1.0\r\nHost: example.com\r\nConnection: close\r\n\r\n');
    });
    socket.on('data', chunk => {
      const firstLine = chunk.toString('latin1').split('\r\n', 1)[0].slice(0, 120);
      finish({ ok: true, authorized: socket.authorized, firstLine });
    });
    socket.on('timeout', () => finish({ ok: false, error: 'timeout' }));
    socket.on('error', error => finish({ ok: false, error: String(error.message || error).slice(0, 200) }));
    socket.on('end', () => finish({ ok: false, error: 'closed before HTTP response' }));
  });
}

export async function GET() {
  const result = await probeTLS();
  return Response.json(result, { status: result.ok && result.authorized ? 200 : 502 });
}
