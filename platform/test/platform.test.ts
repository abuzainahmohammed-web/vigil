import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { AddressInfo } from 'node:net';
import { startPlatform } from '../src/server.ts';

const ADMIN = 'admin-test-token';

async function setup() {
  const p = startPlatform({ dbPath: ':memory:', adminToken: ADMIN });
  await new Promise<void>((ok) => p.server.listen(0, '127.0.0.1', ok));
  const base = `http://127.0.0.1:${(p.server.address() as AddressInfo).port}`;
  const call = async (method: string, path: string, token: string, body?: unknown) => {
    const r = await fetch(base + path, { method, headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body) });
    return { status: r.status, json: await r.json() as any };
  };
  return { p, call };
}

test('edge ingest, alerts, header colour, commands', async () => {
  const { p, call } = await setup();
  try {
    assert.equal((await call('GET', '/api/status', 'wrong')).status, 401);
    assert.equal((await call('POST', '/api/sites', ADMIN, { id: 'ruh-ops', name: 'Riyadh Operations Center', kind: 'control-room' })).status, 201);
    const edge = await call('POST', '/api/edges', ADMIN, { id: 'edge-ruh-01', site: 'ruh-ops' });
    assert.equal(edge.status, 201);
    const tok = edge.json.token as string;

    assert.equal((await call('POST', '/v1/ingest', 'bad', { edge: 'edge-ruh-01', records: [] })).status, 401);
    assert.equal((await call('POST', '/v1/ingest', tok, { edge: 'someone-else', records: [] })).status, 400);

    // Controller agent reports a serial display, health, then the projector goes offline.
    let r = await call('POST', '/v1/ingest', tok, { edge: 'edge-ruh-01', version: '0.1.1', records: [
      { kind: 'event', source: 'controller:rmc4-lab', code: 'agent.connected', severity: 'info', message: 'connected' },
      { kind: 'devices', source: 'controller:rmc4-lab', data: [{ id: 'display', name: 'Wall display', class: 'Display', vendor: 'Samsung' }] },
      { kind: 'state', source: 'controller:rmc4-lab', device: 'rmc4-lab/display', points: { power: 'on', input: 'hdmi2' } },
      { kind: 'health', source: 'controller:rmc4-lab', data: { cpuLoad: '12%' } },
      { kind: 'devices', source: 'driver', data: [{ id: 'proj-1', name: 'Hall projector', room: 'Hall', class: 'Projector', vendor: 'Generic (PJLink)' }] },
      { kind: 'state', source: 'driver', device: 'proj-1', points: { online: true, power: 'on', lightSourceHours: 19000 } },
    ] });
    assert.equal(r.json.accepted, 6);

    let st = await call('GET', '/api/status', ADMIN);
    assert.equal(st.json.header.level, 'amber', 'light source over threshold is a warning');

    const devices = (await call('GET', '/api/devices', ADMIN)).json as any[];
    const disp = devices.find((d) => d.id === 'edge-ruh-01:rmc4-lab/display');
    assert.equal(disp.name, 'Wall display');
    assert.equal(disp.points.input, 'hdmi2');
    assert.equal(disp.online, true, 'devices reported by a connected agent are online');
    const ctl = (await call('GET', '/api/controllers', ADMIN)).json as any[];
    assert.equal(ctl[0].connected, true);
    assert.equal(ctl[0].health.cpuLoad, '12%');

    // A critical event on a control-room site makes the header flash.
    await call('POST', '/v1/ingest', tok, { edge: 'edge-ruh-01', records: [
      { kind: 'event', source: 'controller:rmc4-lab', device: 'rmc4-lab/display', severity: 'critical', code: 'display.fault', message: 'Panel fault' },
    ] });
    st = await call('GET', '/api/status', ADMIN);
    assert.equal(st.json.header.level, 'flashing-red');

    const alerts = (await call('GET', '/api/alerts', ADMIN)).json as any[];
    assert.equal(alerts[0].severity, 'critical');
    await call('POST', `/api/alerts/${alerts[0].id}/ack`, ADMIN);
    st = await call('GET', '/api/status', ADMIN);
    assert.equal(st.json.header.level, 'red', 'acknowledged critical stops flashing but stays red');

    // Device comes back online after being offline: alert opens then resolves.
    await call('POST', '/v1/ingest', tok, { edge: 'edge-ruh-01', records: [{ kind: 'state', source: 'driver', device: 'proj-1', points: { online: false } }] });
    assert.ok(((await call('GET', '/api/alerts', ADMIN)).json as any[]).some((a) => a.code === 'device.offline'));
    await call('POST', '/v1/ingest', tok, { edge: 'edge-ruh-01', records: [{ kind: 'state', source: 'driver', device: 'proj-1', points: { online: true } }] });
    assert.ok(!((await call('GET', '/api/alerts', ADMIN)).json as any[]).some((a) => a.code === 'device.offline'));

    // Command round trip through the edge's poll.
    const q = await call('POST', '/api/commands', ADMIN, { edge: 'edge-ruh-01', device: 'rmc4-lab/display', action: 'power.off' });
    assert.equal(q.status, 202);
    const polled = await call('GET', '/v1/edge/commands?wait=1', tok);
    assert.equal(polled.json.commands.length, 1);
    assert.equal(polled.json.commands[0].action, 'power.off');
    await call('POST', `/v1/edge/commands/${polled.json.commands[0].id}/result`, tok, { ok: true, message: '' });
    const done = await call('GET', `/api/commands/${q.json.id}`, ADMIN);
    assert.equal(done.json.status, 'ok');
    assert.equal((await call('GET', '/v1/edge/commands?wait=0', tok)).json.commands.length, 0);

    // Discovery results are stored per edge and listed for the dashboard.
    await call('POST', '/v1/ingest', tok, { edge: 'edge-ruh-01', records: [{ kind: 'discovery', source: 'edge', data: [
      { ip: '192.168.1.102', kind: 'ControlProcessor', vendor: 'Crestron', driver: 'crestron.4series.network', openPorts: [41794], sources: ['tcp', 'arp'] },
      { ip: '192.168.1.50', kind: 'CCTVCamera', vendor: 'Hikvision', sources: ['onvif'] },
    ] }] });
    const disc = (await call('GET', '/api/discovery', ADMIN)).json as any[];
    assert.equal(disc.length, 2);
    assert.equal(disc.find((d) => d.ip === '192.168.1.102').driver, 'crestron.4series.network');
    assert.equal(disc.find((d) => d.ip === '192.168.1.102').adopted, false);
    await call('POST', '/v1/ingest', tok, { edge: 'edge-ruh-01', records: [{ kind: 'devices', source: 'driver', data: [{ id: 'disc-192-168-1-102', name: 'RMC4' }] }] });
    assert.equal(((await call('GET', '/api/discovery', ADMIN)).json as any[]).find((d) => d.ip === '192.168.1.102').adopted, true);

    const hist = await call('GET', `/api/devices/${encodeURIComponent('edge-ruh-01:proj-1')}/history`, ADMIN);
    assert.ok(hist.json.length >= 3);
  } finally {
    p.stop();
  }
});
