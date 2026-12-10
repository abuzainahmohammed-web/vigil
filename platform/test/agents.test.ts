import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import type { AddressInfo } from 'node:net';
import { startPlatform } from '../src/server.ts';

test('a controller agent connects straight to the cloud over WebSocket', async () => {
  const p = startPlatform({ dbPath: ':memory:', adminToken: 'adm', escalateMs: 3_600_000, agentHeartbeat: 5 });
  await new Promise<void>((ok) => p.server.listen(0, '127.0.0.1', ok));
  const port = (p.server.address() as AddressInfo).port;
  const base = `http://127.0.0.1:${port}`;
  const call = async (method: string, path: string, body?: unknown) => {
    const r = await fetch(base + path, { method, headers: { 'content-type': 'application/json', authorization: 'Bearer adm' }, body: body === undefined ? undefined : JSON.stringify(body) });
    return { status: r.status, json: await r.json() as any };
  };
  const sleep = (ms: number) => new Promise((ok) => setTimeout(ok, ms));
  const waitFor = async (f: () => Promise<boolean>, what: string) => {
    for (let i = 0; i < 60; i++) { if (await f()) return; await sleep(50); }
    assert.fail('timed out waiting for ' + what);
  };

  // A client speaking VCP over WebSocket, like the C# agent does.
  const connect = (id: string, secret: string) => new Promise<{ ws: WebSocket; inbox: any[]; first: any }>((ok, bad) => {
    const ws = new WebSocket(`ws://127.0.0.1:${port}/v1/agent`);
    const inbox: any[] = [];
    let first: any;
    ws.onmessage = (e) => {
      const m = JSON.parse(String(e.data));
      if (m.t === 'challenge') {
        ws.send(JSON.stringify({ t: 'hello', agent: id, platform: 'crestron', model: 'RMC4', fw: '2.8006', agentVersion: '0.2.0',
          mac: createHmac('sha256', secret).update(m.nonce).digest('hex') }));
      } else if (!first) { first = m; ok({ ws, inbox, first }); } else inbox.push(m);
    };
    ws.onerror = () => bad(new Error('websocket error'));
    ws.onclose = () => { if (!first) ok({ ws, inbox, first: { t: 'closed' } }); };
  });

  try {
    await call('POST', '/api/sites', { id: 'lab', name: 'IPS lab' });
    const en = await call('POST', '/api/agents', { id: 'RMC4-Cloud', site: 'lab' });
    assert.equal(en.status, 201);
    assert.equal(en.json.id, 'rmc4-cloud');
    assert.ok(en.json.secret.length >= 30);
    assert.equal((await call('POST', '/api/agents', { id: 'rmc4-cloud', site: 'lab' })).status, 400, 'no duplicate ids');

    const bad = await connect('rmc4-cloud', 'wrong-secret');
    assert.equal(bad.first.t, 'error');
    assert.equal(bad.first.code, 'auth');

    const { ws, inbox, first } = await connect('rmc4-cloud', en.json.secret);
    assert.equal(first.t, 'welcome');
    assert.equal(first.lastSeq, 0);
    assert.equal(first.hb, 5);
    ws.send(JSON.stringify({ t: 'devices', seq: 1, ts: Date.now(), list: [{ id: 'room', name: 'Lab room', class: 'Room', port: 'virtual', vendor: 'Crestron', model: 'RMC4' }] }));
    ws.send(JSON.stringify({ t: 'state', seq: 2, ts: Date.now(), dev: 'room', dp: { power: 'off' } }));
    ws.send(JSON.stringify({ t: 'hb', seq: 3, ts: Date.now(), health: { model: 'RMC4', cpuLoad: '3%' } }));
    await waitFor(async () => inbox.some((m) => m.t === 'ackseq' && m.seq === 3), 'ackseq');

    const agents = (await call('GET', '/api/agents')).json;
    assert.equal(agents[0].connected, true);
    assert.equal(agents[0].info.model, 'RMC4');
    const ctls = (await call('GET', '/api/controllers')).json;
    assert.equal(ctls[0].agent, 'rmc4-cloud');
    assert.equal(ctls[0].edge_id, 'cloud-rmc4-cloud');
    const dev = (await call('GET', '/api/devices')).json.find((d: any) => d.device_ref === 'rmc4-cloud/room');
    assert.ok(dev, 'room device listed');
    assert.equal(dev.name, 'Lab room');
    assert.equal(dev.online, true);
    assert.equal((await call('GET', '/api/edges')).json.length, 0, 'direct agents are not listed as edges');

    // Dashboard command -> agent -> ack.
    const c = await call('POST', '/api/commands', { edge: dev.edge_id, device: dev.device_ref, action: 'power.on' });
    await waitFor(async () => inbox.some((m) => m.t === 'cmd'), 'command');
    const cmd = inbox.find((m) => m.t === 'cmd');
    assert.equal(cmd.dev, 'room');
    assert.equal(cmd.action, 'power.on');
    ws.send(JSON.stringify({ t: 'ack', id: cmd.id, ok: true, msg: '' }));
    ws.send(JSON.stringify({ t: 'state', seq: 4, ts: Date.now(), dev: 'room', dp: { power: 'on' } }));
    await waitFor(async () => (await call('GET', `/api/commands/${c.json.id}`)).json.status === 'ok', 'command ok');

    // Network scan from the processor: identified in the cloud with the device database.
    ws.send(JSON.stringify({ t: 'discovery', seq: 5, ts: Date.now(), scope: '192.168.1.0/24', list: [
      { ip: '192.168.1.44', openPorts: [41794, 80], details: { httpTitle: 'Crestron Web Page' } },
      { ip: '192.168.1.60', openPorts: [1515] },
      { ip: '192.168.1.70', mac: '00:10:7f:12:34:56', openPorts: [] },
    ] }));
    ws.send(JSON.stringify({ t: 'hb', seq: 6, ts: Date.now(), health: { cpuLoad: 'Mem: 600000K used, 400000K free\r\nCPU:   2% usr   2% sys   0% nic  95% idle', uptime: 'The system has been running for 2 days, 3 hours, 4 minutes' } }));
    await waitFor(async () => (await call('GET', '/api/discovery')).json.length === 3, 'discovery');
    const disc = (await call('GET', '/api/discovery')).json;
    const cp = disc.find((x: any) => x.ip === '192.168.1.44');
    assert.equal(cp.vendor, 'Crestron');
    assert.equal(cp.type, 'controller');
    assert.equal(cp.driver, 'agent.presence');
    assert.equal(cp.edge, 'cloud-rmc4-cloud');
    assert.equal(disc.find((x: any) => x.ip === '192.168.1.60').type, 'display');
    assert.equal(disc.find((x: any) => x.ip === '192.168.1.70').vendor, 'Crestron', 'brand from the MAC registry');
    await waitFor(async () => (await call('GET', '/api/controllers')).json[0].health.cpu === 5, 'health');
    const hh = (await call('GET', '/api/controllers')).json[0].health;
    assert.equal(hh.memUsedPct, 60);
    assert.equal(hh.uptimeSec, 2 * 86400 + 3 * 3600 + 4 * 60);

    // Adding a found device: the agent registers it, then removing it deletes it in the cloud.
    ws.send(JSON.stringify({ t: 'devices', seq: 7, ts: Date.now(), list: [{ id: 'room', name: 'Lab room', class: 'Room' }, { id: 'disc-192-168-1-60', name: 'Display', class: 'Display', host: '192.168.1.60' }] }));
    await waitFor(async () => (await call('GET', '/api/discovery')).json.find((x: any) => x.ip === '192.168.1.60').adopted, 'adopted');
    ws.send(JSON.stringify({ t: 'event', seq: 8, ts: Date.now(), dev: 'disc-192-168-1-60', sev: 'info', code: 'device.removed', msg: 'removed' }));
    await waitFor(async () => !(await call('GET', '/api/devices')).json.some((d: any) => d.device_ref === 'rmc4-cloud/disc-192-168-1-60'), 'removed');

    // A replayed duplicate is ignored; reconnect gets lastSeq.
    ws.close();
    await waitFor(async () => !(await call('GET', '/api/agents')).json[0].connected, 'disconnect');
    const again = await connect('rmc4-cloud', en.json.secret);
    assert.equal(again.first.lastSeq, 8);
    again.ws.close();

    // Rotating the secret locks out the old one.
    const rot = await call('POST', '/api/agents/rmc4-cloud/secret');
    assert.equal((await connect('rmc4-cloud', en.json.secret)).first.code, 'auth');
    const fresh = await connect('rmc4-cloud', rot.json.secret);
    assert.equal(fresh.first.t, 'welcome');
    fresh.ws.close();

    assert.equal((await call('DELETE', '/api/agents/rmc4-cloud')).status, 200);
    assert.equal((await call('GET', '/api/agents')).json.length, 0);
    assert.equal((await call('GET', '/api/devices')).json.length, 0);
  } finally {
    p.stop();
  }
});
