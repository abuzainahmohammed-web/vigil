import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { AddressInfo } from 'node:net';
import { startPlatform } from '../src/server.ts';

test('pairing code enrols an edge once; removal and device.removed clean up', async () => {
  const p = startPlatform({ dbPath: ':memory:', adminToken: 'adm', escalateMs: 3_600_000 });
  await new Promise<void>((ok) => p.server.listen(0, '127.0.0.1', ok));
  const base = `http://127.0.0.1:${(p.server.address() as AddressInfo).port}`;
  const call = async (method: string, path: string, token: string | null, body?: unknown) => {
    const h: Record<string, string> = { 'content-type': 'application/json' };
    if (token) h.authorization = `Bearer ${token}`;
    const r = await fetch(base + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
    return { status: r.status, json: await r.json() as any };
  };
  try {
    const pc = await call('POST', '/api/edges/pairing', 'adm', { siteName: 'Riyadh HQ', kind: 'corporate' });
    assert.equal(pc.status, 201);
    assert.match(pc.json.code, /^[A-Z2-9]{4}-[A-Z2-9]{4}$/);
    assert.equal((await call('POST', '/v1/pair', null, { code: 'WRONG-CODE' })).status, 403);
    const r = await call('POST', '/v1/pair', null, { code: pc.json.code.toLowerCase(), edgeId: 'edge-office-pc', hostname: 'OFFICE-PC', version: '0.5.0' });
    assert.equal(r.status, 200);
    assert.equal(r.json.edge, 'edge-office-pc');
    assert.equal(r.json.siteName, 'Riyadh HQ');
    assert.equal((await call('POST', '/v1/pair', null, { code: pc.json.code })).status, 403, 'a code works once');

    const tok = r.json.token;
    await call('POST', '/v1/ingest', tok, { edge: 'edge-office-pc', records: [
      { kind: 'devices', source: 'driver', data: [{ id: 'd1', name: 'Display', host: '10.0.0.5', driver: 'generic.presence' }] },
      { kind: 'state', source: 'driver', device: 'd1', points: { online: false } },
      { kind: 'event', source: 'driver', device: 'd1', code: 'device.offline', severity: 'warning', message: 'down' },
      { kind: 'health', source: 'edge', data: { hostname: 'OFFICE-PC', ips: ['10.0.0.2'], devices: 1 } },
    ] });
    const edges = (await call('GET', '/api/edges', 'adm')).json;
    assert.equal(edges[0].info.hostname, 'OFFICE-PC');
    assert.equal((await call('GET', '/api/devices', 'adm')).json[0].host, '10.0.0.5');

    await call('POST', '/v1/ingest', tok, { edge: 'edge-office-pc', records: [
      { kind: 'event', source: 'edge', device: 'd1', code: 'device.removed', severity: 'info', message: 'removed' }] });
    assert.equal((await call('GET', '/api/devices', 'adm')).json.length, 0);
    assert.equal((await call('GET', '/api/alerts', 'adm')).json.length, 0);

    // Same PC pairs again with a new code: same id, new token, old token stops working.
    const pc2 = await call('POST', '/api/edges/pairing', 'adm', { site: 'riyadh-hq' });
    const r2 = await call('POST', '/v1/pair', null, { code: pc2.json.code, edgeId: 'edge-office-pc' });
    assert.equal(r2.json.edge, 'edge-office-pc');
    assert.equal((await call('POST', '/v1/ingest', tok, { edge: 'edge-office-pc', records: [] })).status, 401);

    assert.equal((await call('DELETE', '/api/edges/edge-office-pc', 'adm')).status, 200);
    assert.equal((await call('POST', '/v1/ingest', r2.json.token, { edge: 'edge-office-pc', records: [] })).status, 401);
  } finally {
    p.stop();
  }
});
