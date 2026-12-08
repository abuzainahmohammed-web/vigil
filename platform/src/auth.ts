// Team sign-in for the dashboard and the technician app.
//
//   - Each person has a username and a password (PBKDF2-SHA256). New people get a one-time
//     invite (link + QR code, 72 h) to choose their password, or an administrator sets a
//     temporary one that must be changed at first sign-in.
//   - A 6-digit PIN changes every week. It is pushed to the person's registered phones and
//     emailed. Signing in on a new device needs username + password + this week's PIN.
//   - Sessions last until the next PIN change (+ grace). Then the device asks only for the
//     new PIN (or the person taps the PIN notification) to stay signed in for another week.
import { createHash, pbkdf2Sync, randomBytes, randomInt, timingSafeEqual } from 'node:crypto';
import { type DB, now, audit } from './db.ts';
import { getSetting, type Sender } from './escalation.ts';

export interface Security {
  pinRequired: boolean;
  pinDay: number;      // 0 = Sunday … 6 = Saturday (local time)
  pinHour: number;     // local hour the PIN changes
  tzOffsetMin: number; // local time zone, minutes east of UTC (Gulf: 240 UAE, 180 KSA)
  graceHours: number;  // a session keeps working this long into the new week
  refreshDays: number; // how long a device may renew with a PIN alone
}
export const defaultSecurity: Security = { pinRequired: true, pinDay: 0, pinHour: 7, tzOffsetMin: 240, graceHours: 12, refreshDays: 30 };

export const security = (db: DB): Security => ({ ...defaultSecurity, ...(getSetting<Partial<Security>>(db, 'security') ?? {}) });

const sha = (s: string): string => createHash('sha256').update(s).digest('hex');
const DAY = 86_400_000;

// Week number: changes every pinDay at pinHour local time.
export function weekOf(s: Security, t = Date.now()): number {
  const local = t + s.tzOffsetMin * 60_000 - s.pinHour * 3_600_000;
  const d = Math.floor(local / DAY); // 1970-01-01 was a Thursday (weekday 4)
  return Math.floor((d + 4 - s.pinDay + 7) / 7);
}
export function weekStart(s: Security, week: number): number {
  const d = week * 7 - 4 + s.pinDay - 7;
  return d * DAY + s.pinHour * 3_600_000 - s.tzOffsetMin * 60_000;
}

// ---------- passwords ----------
const ITER = 210_000;
export function hashPassword(pw: string): string {
  const salt = randomBytes(16);
  return `pbkdf2-sha256$${ITER}$${salt.toString('base64')}$${pbkdf2Sync(pw, salt, ITER, 32, 'sha256').toString('base64')}`;
}
export function checkPassword(stored: string | null, pw: string): boolean {
  const p = (stored ?? '').split('$');
  if (p.length !== 4 || p[0] !== 'pbkdf2-sha256') { pbkdf2Sync(pw, 'x', ITER, 32, 'sha256'); return false; }
  const want = Buffer.from(p[3], 'base64');
  const got = pbkdf2Sync(pw, Buffer.from(p[2], 'base64'), Number(p[1]), want.length, 'sha256');
  return got.length === want.length && timingSafeEqual(got, want);
}
export function passwordProblem(pw: string, username: string): string | null {
  if (pw.length < 10) return 'use at least 10 characters';
  if (pw.toLowerCase().includes(username.toLowerCase())) return 'the password must not contain the username';
  if (!/[A-Za-z]/.test(pw) || !/[0-9]/.test(pw)) return 'use letters and at least one number';
  return null;
}
export function usernameFrom(name: string): string {
  const parts = name.toLowerCase().normalize('NFKD').replace(/[^\x20-\x7e]/g, '').replace(/[^a-z0-9 ]+/g, ' ').trim().split(/\s+/).filter(Boolean);
  return (parts.length > 1 ? `${parts[0]}.${parts[parts.length - 1]}` : parts[0] || 'user').slice(0, 32);
}

// ---------- invites ----------
export function createInvite(db: DB, personId: string, actor: string): { code: string; expiresAt: string } {
  const code = randomBytes(18).toString('base64url');
  const expiresAt = new Date(Date.now() + 72 * 3_600_000).toISOString();
  db.prepare('DELETE FROM invites WHERE person_id = ?').run(personId);
  db.prepare('INSERT INTO invites(code_hash, person_id, created_by, expires_at) VALUES (?,?,?,?)').run(sha(code), personId, actor, expiresAt);
  return { code, expiresAt };
}
export function findInvite(db: DB, code: string): { person_id: string; name: string; username: string } | undefined {
  return db.prepare(`SELECT i.person_id, p.name, p.username FROM invites i JOIN people p ON p.id = i.person_id
    WHERE i.code_hash = ? AND i.used_at IS NULL AND i.expires_at > ? AND p.active = 1`).get(sha(code), now()) as never;
}

// ---------- weekly PIN ----------
interface PersonRow { id: string; name: string; username: string | null; email: string | null; active: number; pass_hash: string | null; must_change: number; role: string }

// Makes and sends this week's PIN (a new one replaces an earlier one for the same week).
export async function issuePin(db: DB, send: Sender, p: PersonRow, reason: 'weekly' | 'requested' | 'invite'): Promise<{ to: string[]; pin: string }> {
  const s = security(db);
  const week = weekOf(s);
  const pin = String(randomInt(0, 1_000_000)).padStart(6, '0');
  const until = new Date(weekStart(s, week + 1)).toISOString().slice(0, 16).replace('T', ' ');
  const to: string[] = [];
  const subs = db.prepare('SELECT id, endpoint, p256dh, auth FROM push_subs WHERE person_id = ?').all(p.id) as { id: number; endpoint: string; p256dh: string; auth: string }[];
  for (const sub of subs) {
    const r = await send.push(sub, { title: `VIGIL PIN: ${pin}`, body: `Your sign-in PIN until ${until} UTC. Tap to stay signed in on this phone.`, url: `/tech#pin=${pin}`, tag: 'vigil-pin', severity: 'info', pin });
    if (r === 'gone') db.prepare('DELETE FROM push_subs WHERE id = ?').run(sub.id);
    if (r === 'ok') to.push('phone');
  }
  if (p.email) {
    try {
      await send.mail(p.email, 'Your VIGIL PIN for this week',
        `Hello ${p.name},\n\nYour VIGIL sign-in PIN is ${pin}.\nIt is valid until ${until} UTC.\n\nVIGIL asks for it when you sign in on a new device, and once a week to keep you signed in.\nIf you did not expect this, tell your VIGIL administrator.`,
        `<div style="font-family:Segoe UI,Arial,sans-serif"><p>Hello ${esc(p.name)},</p><p>Your VIGIL sign-in PIN is</p>
         <p style="font:700 32px/1 Consolas,monospace;letter-spacing:8px;color:#1D4ED8">${pin}</p><p>Valid until ${until} UTC.</p>
         <p style="color:#64748B;font-size:12px">VIGIL asks for it when you sign in on a new device, and once a week to keep you signed in. If you did not expect this email, tell your VIGIL administrator.</p></div>`);
      to.push('email');
    } catch { /* email not set up: the phone is enough */ }
  }
  db.prepare(`INSERT INTO weekly_pins(person_id, week, pin_hash, sent_at, sent_to) VALUES (?,?,?,?,?)
    ON CONFLICT(person_id, week) DO UPDATE SET pin_hash = excluded.pin_hash, sent_at = excluded.sent_at, sent_to = excluded.sent_to`)
    .run(p.id, week, sha(`${p.id}:${pin}`), now(), to.join(','));
  audit(db, 'system', 'pin.issue', { person: p.id, week, reason, to });
  return { to, pin };
}

export function checkPin(db: DB, personId: string, pin: string): boolean {
  const s = security(db);
  const row = db.prepare('SELECT pin_hash FROM weekly_pins WHERE person_id = ? AND week = ?').get(personId, weekOf(s)) as { pin_hash: string } | undefined;
  if (!row) return false;
  const a = Buffer.from(row.pin_hash), b = Buffer.from(sha(`${personId}:${String(pin).replace(/\D/g, '')}`));
  return a.length === b.length && timingSafeEqual(a, b);
}

let lastWeekRun = -1;
// Run from the 20-second loop: when a new week starts, every person who can sign in gets a PIN.
export async function weeklyPins(db: DB, send: Sender): Promise<number> {
  const s = security(db);
  if (!s.pinRequired) return 0;
  const week = weekOf(s);
  if (week === lastWeekRun) return 0;
  const due = db.prepare(`SELECT p.* FROM people p WHERE p.active = 1 AND p.pass_hash IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM weekly_pins w WHERE w.person_id = p.id AND w.week = ?)`).all(week) as unknown as PersonRow[];
  for (const p of due) await issuePin(db, send, p, 'weekly');
  lastWeekRun = week;
  return due.length;
}

// ---------- sessions ----------
export interface SessionOut { token: string; refresh: string; expiresAt: string; person: { id: string; name: string; role: string; username: string | null; mustChange: boolean } }

export function newSession(db: DB, p: PersonRow, kind: string, device: string): SessionOut {
  const s = security(db);
  const token = randomBytes(32).toString('base64url');
  const refresh = randomBytes(32).toString('base64url');
  const expiresAt = new Date(s.pinRequired ? weekStart(s, weekOf(s) + 1) + s.graceHours * 3_600_000 : Date.now() + 7 * DAY).toISOString();
  db.prepare(`INSERT INTO sessions(id_hash, refresh_hash, person_id, kind, device, created_at, expires_at, refresh_until, last_seen) VALUES (?,?,?,?,?,?,?,?,?)`)
    .run(sha(token), sha(refresh), p.id, kind === 'web' ? 'web' : 'app', device.slice(0, 160), now(), expiresAt, new Date(Date.now() + s.refreshDays * DAY).toISOString(), now());
  db.prepare('UPDATE people SET last_login = ? WHERE id = ?').run(now(), p.id);
  return { token, refresh, expiresAt, person: { id: p.id, name: p.name, role: p.role, username: p.username, mustChange: p.must_change === 1 } };
}

export function sessionPerson(db: DB, token: string): (PersonRow & { session_expired: boolean }) | undefined {
  const row = db.prepare(`SELECT p.*, s.expires_at FROM sessions s JOIN people p ON p.id = s.person_id WHERE s.id_hash = ? AND p.active = 1`).get(sha(token)) as (PersonRow & { expires_at: string }) | undefined;
  if (!row) return undefined;
  db.prepare('UPDATE sessions SET last_seen = ? WHERE id_hash = ?').run(now(), sha(token));
  return { ...row, session_expired: row.expires_at < now() };
}

// Renews a device for the new week with the PIN alone (old token and refresh are replaced).
export function renew(db: DB, refresh: string, pin: string, device: string): SessionOut | 'pin' | 'expired' {
  const row = db.prepare(`SELECT s.id_hash, s.kind, s.refresh_until, p.* FROM sessions s JOIN people p ON p.id = s.person_id WHERE s.refresh_hash = ? AND p.active = 1`).get(sha(refresh)) as (PersonRow & { id_hash: string; kind: string; refresh_until: string }) | undefined;
  if (!row || row.refresh_until < now()) return 'expired';
  if (security(db).pinRequired && !checkPin(db, row.id, pin)) return 'pin';
  db.prepare('DELETE FROM sessions WHERE id_hash = ?').run(row.id_hash);
  return newSession(db, row, row.kind, device);
}

// Failed attempts per username and per address: 5 in 15 minutes locks for 15 minutes.
const fails = new Map<string, number[]>();
export function locked(keys: string[]): boolean {
  return keys.some((k) => (fails.get(k) ?? []).filter((t) => Date.now() - t < 15 * 60_000).length >= 5);
}
export function failed(keys: string[]): void {
  for (const k of keys) fails.set(k, [...(fails.get(k) ?? []).filter((t) => Date.now() - t < 15 * 60_000), Date.now()]);
}
export function cleared(keys: string[]): void { for (const k of keys) fails.delete(k); }

const esc = (s: string) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!));
export { sha };
