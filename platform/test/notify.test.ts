import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer as netServer } from 'node:net';
import { createECDH, randomBytes, hkdfSync, createDecipheriv, createPublicKey, verify } from 'node:crypto';
import type { AddressInfo } from 'node:net';
import { encryptPush, generateVapid, vapidPublicFromPem, sendMail } from '../src/notify.ts';
import { startPlatform } from '../src/server.ts';
import { escalate, type Sender } from '../src/escalation.ts';

test('web push payload decrypts like a browser would (RFC 8291)', () => {
  const ua = createECDH('prime256v1'); ua.generateKeys();
  const auth = randomBytes(16);
  const sub = { p256dh: ua.getPublicKey().toString('base64url'), auth: auth.toString('base64url') };
  const msg = Buffer.from(JSON.stringify({ title: 'Critical · Wall display', body: 'offline' }));
  const rec = encryptPush(msg, sub);

  const salt = rec.subarray(0, 16);
  assert.equal(rec.readUInt32BE(16), 4096);
  const idlen = rec[20];
  const asPub = rec.subarray(21, 21 + idlen);
  const ct = rec.subarray(21 + idlen);
  const shared = ua.computeSecret(asPub);
  const ikm = Buffer.from(hkdfSync('sha256', shared, auth, Buffer.concat([Buffer.from('WebPush: info\0'), ua.getPublicKey(), asPub]), 32));
  const cek = Buffer.from(hkdfSync('sha256', ikm, salt, Buffer.from('Content-Encoding: aes128gcm\0'), 16));
  const nonce = Buffer.from(hkdfSync('sha256', ikm, salt, Buffer.from('Content-Encoding: nonce\0'), 12));
  const d = createDecipheriv('aes-128-gcm', cek, nonce);
  d.setAuthTag(ct.subarray(ct.length - 16));
  const plain = Buffer.concat([d.update(ct.subarray(0, ct.length - 16)), d.final()]);
  assert.equal(plain[plain.length - 1], 2);
  assert.deepEqual(plain.subarray(0, -1), msg);
});

test('VAPID keys are a matching P-256 pair', () => {
  const v = generateVapid('mailto:ops@pixora.test');
  assert.equal(Buffer.from(v.publicKey, 'base64url').length, 65);
  assert.equal(vapidPublicFromPem(v.privateKeyPem), v.publicKey);
  const pub = createPublicKey({ key: { kty: 'EC', crv: 'P-256', x: Buffer.from(v.publicKey, 'base64url').subarray(1, 33).toString('base64url'), y: Buffer.from(v.publicKey, 'base64url').subarray(33).toString('base64url') }, format: 'jwk' });
  assert.ok(pub);
  assert.ok(typeof verify === 'function');
});

test('email goes out over SMTP with AUTH LOGIN', async () => {
  const seen: string[] = [];
  let data = '';
  const srv = netServer((s) => {
    let inData = false, buf = '';
    s.write('220 fake ESMTP\r\n');
    s.on('data', (c) => {
      buf += c.toString();
      let i;
      while ((i = buf.indexOf('\r\n')) >= 0) {
        const line = buf.slice(0, i); buf = buf.slice(i + 2);
        if (inData) {
          if (line === '.') { inData = false; s.write('250 queued\r\n'); } else data += line + '\n';
          continue;
        }
        seen.push(line);
        if (line.startsWith('EHLO')) s.write('250-fake\r\n250 AUTH LOGIN\r\n');
        else if (line === 'AUTH LOGIN') s.write('334 VXNlcm5hbWU6\r\n');
        else if (seen.length === 3) s.write('334 UGFzc3dvcmQ6\r\n');
        else if (seen.length === 4) s.write('235 ok\r\n');
        else if (line === 'DATA') { inData = true; s.write('354 go\r\n'); }
        else if (line === 'QUIT') { s.write('221 bye\r\n'); s.end(); }
        else s.write('250 ok\r\n');
      }
    });
  });
  await new Promise<void>((ok) => srv.listen(0, '127.0.0.1', ok));
  const port = (srv.address() as AddressInfo).port;
  await sendMail({ host: '127.0.0.1', port, secure: false, user: 'vigil', pass: 's3cret', from: 'VIGIL <vigil@pixora.test>' },
    'tech@pixora.test', 'Critical · Wall display', 'plain body', '<b>html</b>');
  srv.close();
  assert.equal(Buffer.from(seen[2], 'base64').toString(), 'vigil');
  assert.equal(Buffer.from(seen[3], 'base64').toString(), 's3cret');
  assert.ok(seen.includes('MAIL FROM:<vigil@pixora.test>'));
  assert.ok(seen.includes('RCPT TO:<tech@pixora.test>'));
  assert.match(data, /multipart\/alternative/);

  // A server that is not there gives an error rather than hanging or crashing.
  await assert.rejects(sendMail({ host: '127.0.0.1', port, secure: false, user: '', pass: '', from: 'a@b.c' }, 'x@y.z', 's', 't'));
});

test('escalation levels, acknowledge stops it, resolved notice', async () => {
  const sent: { kind: string; to: string; title: string }[] = [];
  const sender: Sender = {
    push: async (sub, payload) => { sent.push({ kind: 'push', to: sub.endpoint, title: (payload as { title: string }).title }); return 'ok'; },
    mail: async (to, subject) => { sent.push({ kind: 'email', to, title: subject }); },
  };
  const ADMIN = 'adm';
  const p = startPlatform({ dbPath: ':memory:', adminToken: ADMIN, sender, escalateMs: 3_600_000 });
  await new Promise<void>((ok) => p.server.listen(0, '127.0.0.1', ok));
  const base = `http://127.0.0.1:${(p.server.address() as AddressInfo).port}`;
  const call = async (method: string, path: string, token: string, body?: unknown) => {
    const h: Record<string, string> = { 'content-type': 'application/json' };
    if (token) h.authorization = `Bearer ${token}`;
    const r = await fetch(base + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
    return { status: r.status, json: await r.json() as any };
  };
  try {
    await call('POST', '/api/sites', ADMIN, { id: 's1', name: 'Showroom', kind: 'corporate' });
    const tok = (await call('POST', '/api/edges', ADMIN, { id: 'e1', site: 's1' })).json.token;
    const join = async (body: unknown) => {
      const c = await call('POST', '/api/people', ADMIN, body);
      assert.equal(c.status, 201);
      const a = await call('POST', '/api/auth/accept', null as unknown as string, { code: c.json.invite.code, password: 'Strong-pass-123' });
      assert.equal(a.status, 200);
      return { status: c.status, json: { ...c.json, token: a.json.token } };
    };
    const omar = await join({ name: 'Omar', role: 'technician', email: 'omar@pixora.test' });
    assert.equal(omar.status, 201);
    const sup = await join({ name: 'Lina', role: 'supervisor', email: 'lina@pixora.test' });
    // Technicians cannot change policies; their token works for reading and for push.
    assert.equal((await call('POST', '/api/policies', omar.json.token, { name: 'x', steps: [{ afterMin: 0, people: [], channels: [] }] })).status, 403);
    assert.equal((await call('GET', '/api/me', omar.json.token)).json.role, 'technician');
    assert.equal((await call('POST', '/api/push/subscribe', omar.json.token, { endpoint: 'https://push.example/omar', keys: { p256dh: 'k', auth: 'a' } })).status, 201);
    assert.ok(sent.some((x) => x.title.includes('PIN')), 'accepting an invite sends the first PIN');
    sent.length = 0;

    assert.equal((await call('POST', '/api/policies', sup.json.token, { name: 'Critical AV', severity: 'critical', steps: [
      { afterMin: 0, people: ['omar'], channels: ['push', 'email'] },
      { afterMin: 15, people: ['lina'], channels: ['email'] },
    ] })).status, 201);

    await call('POST', '/v1/ingest', tok, { edge: 'e1', records: [
      { kind: 'devices', source: 'driver', data: [{ id: 'd1', name: 'Wall display', class: 'Display' }] },
      { kind: 'event', source: 'driver', device: 'd1', code: 'device.fault', severity: 'critical', message: 'Panel fault' },
    ] });
    assert.equal(await escalate(p.db, sender), 1);
    assert.deepEqual(sent.map((s) => s.kind).sort(), ['email', 'push']);
    assert.equal(await escalate(p.db, sender), 0, 'a level fires once');

    // Age the alert past level 2.
    p.db.prepare('UPDATE alerts SET opened_at = ?').run(new Date(Date.now() - 16 * 60_000).toISOString());
    assert.equal(await escalate(p.db, sender), 1);
    assert.equal(sent.at(-1)!.to, 'lina@pixora.test');

    const alert = (await call('GET', '/api/alerts', ADMIN)).json[0];
    const log = (await call('GET', `/api/notifications?alert=${alert.id}`, ADMIN)).json;
    assert.equal(log.length, 3);

    // A second alert, acknowledged in the app before level 2: no more escalation.
    await call('POST', '/v1/ingest', tok, { edge: 'e1', records: [
      { kind: 'event', source: 'driver', device: 'd1', code: 'device.lamp', severity: 'critical', message: 'Lamp failed' }] });
    await escalate(p.db, sender);
    const a2 = (await call('GET', '/api/alerts', ADMIN)).json.find((a: any) => a.code === 'device.lamp');
    assert.equal((await call('POST', `/api/alerts/${a2.id}/ack`, omar.json.token)).status, 200);
    p.db.prepare('UPDATE alerts SET opened_at = ? WHERE id = ?').run(new Date(Date.now() - 30 * 60_000).toISOString(), a2.id);
    const before = sent.length;
    assert.equal(await escalate(p.db, sender), 0);
    assert.equal(sent.length, before);
    assert.equal((await call('GET', '/api/alerts?status=all', ADMIN)).json.find((a: any) => a.id === a2.id).acked_by, 'Omar');

    // Resolving tells the people who were reached.
    await call('POST', `/api/alerts/${alert.id}/resolve`, ADMIN);
    assert.equal(await escalate(p.db, sender), 2);
    assert.ok(sent.slice(-3).some((s) => s.title.includes('Resolved')));

    const st = (await call('GET', '/api/stats', ADMIN)).json;
    assert.equal(st.hours.length, 24);
    assert.ok(st.mttaMin !== null);
    const ns = (await call('GET', '/api/settings/notifications', ADMIN)).json;
    assert.equal(Buffer.from(ns.vapidPublicKey, 'base64url').length, 65);
    await call('PUT', '/api/settings/notifications', ADMIN, { mail: { provider: 'smtp', smtp: { host: 'smtp.x', port: 587, user: 'u', pass: 'p', from: 'a@b.c' } } });
    assert.equal((await call('GET', '/api/settings/notifications', ADMIN)).json.mail.smtp.pass, '••••••');
    await call('PUT', '/api/settings/notifications', ADMIN, { mail: { provider: 'smtp', smtp: { host: 'smtp.y', pass: '••••••' } } });
    const mail = JSON.parse((p.db.prepare(`SELECT value FROM settings WHERE key = 'mail'`).get() as { value: string }).value);
    assert.equal(mail.smtp.pass, 'p', 'masked password keeps the stored one');
    assert.equal(mail.smtp.host, 'smtp.y');
    await call('PUT', '/api/settings/notifications', ADMIN, { mail: { provider: 'gmail', smtp: { user: 'ops@gmail.com', pass: 'abcd efgh ijkl mnop' } } });
    const gm = JSON.parse((p.db.prepare(`SELECT value FROM settings WHERE key = 'mail'`).get() as { value: string }).value);
    assert.deepEqual([gm.smtp.host, gm.smtp.port, gm.smtp.from], ['smtp.gmail.com', 587, 'ops@gmail.com']);
    await call('PUT', '/api/settings/notifications', ADMIN, { mail: { provider: 'm365', method: 'graph', graph: { tenant: 'contoso.onmicrosoft.com', clientId: 'cid', clientSecret: 'sec', from: 'vigil@contoso.com' } } });
    assert.equal((await call('GET', '/api/settings/notifications', ADMIN)).json.mail.graph.clientSecret, '••••••');
  } finally {
    p.stop();
  }
});

test('Microsoft 365 email goes through Graph with an app token', async () => {
  const { sendGraphMail } = await import('../src/notify.ts');
  const calls: { url: string; body: string; auth?: string }[] = [];
  const real = globalThis.fetch;
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    calls.push({ url: String(url), body: String(init.body), auth: (init.headers as Record<string, string>)?.authorization });
    if (String(url).includes('/oauth2/v2.0/token')) return new Response(JSON.stringify({ access_token: 'tok-1', expires_in: 3600 }), { status: 200 });
    return new Response(null, { status: 202 });
  }) as typeof fetch;
  try {
    const g = { tenant: 'contoso.onmicrosoft.com', clientId: 'cid', clientSecret: 'sec', from: 'vigil@contoso.com' };
    await sendGraphMail(g, 'tech@contoso.com', 'Critical', 'text', '<b>html</b>');
    await sendGraphMail(g, 'tech@contoso.com', 'Again', 'text');
    assert.equal(calls.filter((c) => c.url.includes('token')).length, 1, 'token is reused');
    assert.match(calls[0].body, /grant_type=client_credentials/);
    assert.equal(calls[1].url, 'https://graph.microsoft.com/v1.0/users/vigil%40contoso.com/sendMail');
    assert.equal(calls[1].auth, 'Bearer tok-1');
    assert.equal(JSON.parse(calls[1].body).message.toRecipients[0].emailAddress.address, 'tech@contoso.com');
  } finally {
    globalThis.fetch = real;
  }
});
