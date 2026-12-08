import { test } from 'node:test';
import assert from 'node:assert/strict';
import type { AddressInfo } from 'node:net';
import { startPlatform } from '../src/server.ts';
import { weekOf, weekStart, defaultSecurity, usernameFrom } from '../src/auth.ts';
import type { Sender } from '../src/escalation.ts';

test('week numbers change on Sunday 07:00 Gulf time', () => {
  const s = defaultSecurity; // Sunday, 07:00, UTC+4
  const sunBefore = Date.parse('2026-12-13T02:59:00Z'); // Sunday 06:59 in Dubai
  const sunAfter = Date.parse('2026-12-13T03:00:00Z');  // Sunday 07:00 in Dubai
  assert.equal(weekOf(s, sunAfter), weekOf(s, sunBefore) + 1);
  assert.equal(weekStart(s, weekOf(s, sunAfter)), sunAfter);
  const ksa = { ...s, tzOffsetMin: 180, pinDay: 1 }; // Monday 07:00 Riyadh
  const mon = Date.parse('2026-12-14T04:00:00Z');
  assert.equal(weekStart(ksa, weekOf(ksa, mon)), mon);
  assert.equal(usernameFrom('Omar Al Haddad'), 'omar.haddad');
});

test('invite, password, weekly PIN, renew with PIN, lockout', async () => {
  const pins: string[] = [];
  const sender: Sender = {
    push: async (_s, p) => { const pin = (p as { pin?: string }).pin; if (pin) pins.push(pin); return 'ok'; },
    mail: async (_to, _subj, text) => { const m = text.match(/PIN is (\d{6})/); if (m) pins.push(m[1]); },
  };
  const p = startPlatform({ dbPath: ':memory:', adminToken: 'adm', sender, escalateMs: 3_600_000 });
  await new Promise<void>((ok) => p.server.listen(0, '127.0.0.1', ok));
  const base = `http://127.0.0.1:${(p.server.address() as AddressInfo).port}`;
  const call = async (method: string, path: string, token: string | null, body?: unknown) => {
    const h: Record<string, string> = { 'content-type': 'application/json' };
    if (token) h.authorization = `Bearer ${token}`;
    const r = await fetch(base + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
    return { status: r.status, json: await r.json() as any };
  };
  try {
    const c = await call('POST', '/api/people', 'adm', { name: 'Omar Haddad', role: 'technician', email: 'omar@ips.test' });
    assert.equal(c.json.username, 'omar.haddad');
    assert.equal((await call('GET', `/api/auth/invite/${c.json.invite.code}`, null)).json.username, 'omar.haddad');
    assert.equal((await call('POST', '/api/auth/accept', null, { code: c.json.invite.code, password: 'short' })).status, 400);
    const acc = await call('POST', '/api/auth/accept', null, { code: c.json.invite.code, password: 'Field-tech-2026' });
    assert.equal(acc.status, 200);
    assert.equal((await call('POST', '/api/auth/accept', null, { code: c.json.invite.code, password: 'Field-tech-2026' })).status, 404, 'invite works once');
    assert.equal((await call('GET', '/api/me', acc.json.token)).json.name, 'Omar Haddad');

    // New device: password alone asks for the PIN and sends it.
    const step1 = await call('POST', '/api/auth/login', null, { username: 'Omar.Haddad', password: 'Field-tech-2026' });
    assert.equal(step1.json.pinNeeded, true);
    assert.equal(pins.length, 1, 'PIN emailed (no phone registered yet)');
    assert.equal((await call('POST', '/api/auth/login', null, { username: 'omar.haddad', password: 'Field-tech-2026', pin: '000000' === pins[0] ? '111111' : '000000' })).status, 401);
    const ok = await call('POST', '/api/auth/login', null, { username: 'omar.haddad', password: 'Field-tech-2026', pin: pins[0], kind: 'web' });
    assert.equal(ok.status, 200);
    assert.ok(ok.json.token && ok.json.refresh);

    // When the week ends the session asks for the new PIN; renew with the refresh secret + PIN.
    p.db.prepare('UPDATE sessions SET expires_at = ?').run('2000-01-01T00:00:00Z');
    const exp = await call('GET', '/api/me', ok.json.token);
    assert.equal(exp.status, 401);
    assert.equal(exp.json.error, 'pin_renew');
    assert.equal((await call('POST', '/api/auth/renew', null, { refresh: ok.json.refresh, pin: '999999' === pins[0] ? '888888' : '999999' })).status, 401);
    const rn = await call('POST', '/api/auth/renew', null, { refresh: ok.json.refresh, pin: pins[0] });
    assert.equal(rn.status, 200);
    assert.equal((await call('GET', '/api/me', rn.json.token)).status, 200);
    assert.equal((await call('POST', '/api/auth/renew', null, { refresh: ok.json.refresh, pin: pins[0] })).status, 401, 'refresh secret is single-use');

    // Admin-set temporary password must be changed first.
    assert.equal((await call('POST', '/api/people', 'adm', { name: 'No Mail', password: 'Temp-pass-4455' })).status, 400);
    const t = await call('POST', '/api/people', 'adm', { name: 'Lina Saleh', role: 'supervisor', email: 'lina@ips.test', password: 'Temp-pass-4455' });
    assert.equal(t.json.invite, undefined);
    const l1 = await call('POST', '/api/auth/login', null, { username: 'lina.saleh', password: 'Temp-pass-4455' });
    assert.equal(l1.json.pinNeeded, true);
    const l2 = await call('POST', '/api/auth/login', null, { username: 'lina.saleh', password: 'Temp-pass-4455', pin: pins.at(-1) });
    assert.equal(l2.json.person.mustChange, true);
    assert.equal((await call('GET', '/api/people', l2.json.token)).status, 403);
    assert.equal((await call('POST', '/api/auth/password', l2.json.token, { current: 'Temp-pass-4455', password: 'Lina-own-pass-9' })).status, 200);
    assert.equal((await call('GET', '/api/people', l2.json.token)).status, 200);

    // Lockout after repeated wrong passwords.
    for (let i = 0; i < 5; i++) await call('POST', '/api/auth/login', null, { username: 'omar.haddad', password: 'nope-nope-1' });
    assert.equal((await call('POST', '/api/auth/login', null, { username: 'omar.haddad', password: 'Field-tech-2026' })).status, 429);

    const people = (await call('GET', '/api/people', 'adm')).json;
    assert.ok(people.find((x: any) => x.username === 'omar.haddad').pin_sent);
  } finally {
    p.stop();
  }
});
