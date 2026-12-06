import dns from 'node:dns/promises';
import net from 'node:net';
import ipaddr from 'ipaddr.js';

function parseTarget(raw) {
  const match = /^\[([^\]]+)\]:(\d+)$/.exec(raw || '') || /^([^:]+):(\d+)$/.exec(raw || '');
  if (!match || /[\s/@?#%]/.test(match[1])) throw Error('invalid target host:port');
  const hostname = match[1].toLowerCase();
  const port = Number(match[2]);
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw Error('invalid target port');
  if (hostname === 'localhost' || hostname.endsWith('.localhost') || hostname.endsWith('.local')) throw Error('private/local target');
  return { hostname, port };
}

function publicAddress(host) {
  const address = ipaddr.parse(host);
  if (address.kind() === 'ipv6' && address.isIPv4MappedAddress()) {
    return publicAddress(address.toIPv4Address().toString());
  }
  if (host === '192.0.0.9' || host === '192.0.0.10') return true;
  if (['unspecified', 'loopback', 'linkLocal', 'private', 'uniqueLocal', 'broadcast', 'carrierGradeNat', 'multicast', 'reserved'].includes(address.range())) return false;
  if (address.kind() === 'ipv6') {
    for (const [prefix, bits] of [['100::', 64], ['2001:db8::', 32], ['2001:2::', 48], ['2001:10::', 28], ['2001:20::', 28]]) {
      if (address.match(ipaddr.parse(prefix), bits)) return false;
    }
  }
  return true;
}

async function resolveTarget(raw) {
  const { hostname, port } = parseTarget(raw);
  const addresses = net.isIP(hostname) ? [{ address: hostname, family: net.isIP(hostname) }] : await dns.lookup(hostname, { all: true, verbatim: true });
  if (!addresses.length || addresses.some(item => !publicAddress(item.address))) throw Error('target address is not public');
  return { hostname, port, addresses };
}

async function connectTarget(target, network = 'ipv4') {
  const resolved = typeof target === 'string' ? await resolveTarget(target) : target;
  if (!resolved || !Array.isArray(resolved.addresses) || !Number.isInteger(resolved.port)) throw Error('invalid resolved target');
  const addresses = [...resolved.addresses].sort((a, b) => a.family - b.family);
  const selected = network === 'ipv6' ? addresses.find(item => item.family === 6) : addresses.find(item => item.family === 4);
  if (!selected) throw Error(`no ${network} route to target`);
  const socket = net.connect({ host: selected.address, port: resolved.port, family: selected.family, timeout: 8000 });
  socket.on('timeout', () => socket.destroy(Error('target connection timeout')));
  await new Promise((resolve, reject) => {
    const cleanup = () => { socket.off('connect', connected); socket.off('error', failed); };
    const connected = () => { cleanup(); resolve(); };
    const failed = error => { cleanup(); reject(error); };
    socket.once('connect', connected);
    socket.once('error', failed);
  });
  socket.setTimeout(0);
  return socket;
}

export { parseTarget, publicAddress, resolveTarget, connectTarget };
