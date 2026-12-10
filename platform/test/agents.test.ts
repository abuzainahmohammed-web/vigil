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

    // A replayed duplicate is ignored; reconnect gets lastSeq.
    ws.close();
    await waitFor(async () => !(await call('GET', '/api/agents')).json[0].connected, 'disconnect');
    const again = await connect('rmc4-cloud', en.json.secret);
    assert.equal(again.first.lastSeq, 4);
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
