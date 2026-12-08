// Escalation: for every open, unacknowledged alert, each matching policy's levels fire in
// turn once the alert is older than the level's delay. Acknowledging stops escalation;
// resolving sends a "resolved" notice to everyone who was told about the alert.
import { type DB, now } from './db.ts';
import { sendMail, sendGraphMail, sendPush, generateVapid, type Graph, type Smtp, type Vapid } from './notify.ts';


export interface Step { afterMin: number; people: string[]; channels: ('push' | 'email')[] }

export function getSetting<T>(db: DB, key: string): T | undefined {
  const r = db.prepare('SELECT value FROM settings WHERE key = ?').get(key) as { value: string } | undefined;
  return r ? (JSON.parse(r.value) as T) : undefined;
}
export function setSetting(db: DB, key: string, value: unknown): void {
  db.prepare('INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value').run(key, JSON.stringify(value));
}

export function vapid(db: DB): Vapid {
  let v = getSetting<Vapid>(db, 'vapid');
  if (!v) { v = generateVapid('https://github.com/abuzainahmohammed-web/vigil'); setSetting(db, 'vapid', v); }
  return v;
}

interface AlertRow { id: number; site_id: string; edge_id: string; device: string | null; code: string; severity: string; message: string; status: string; opened_at: string; count: number }
interface PolicyRow { id: number; name: string; severity: string; site_id: string | null; rooms: string; steps: string; notify_resolved: number }
interface Person { id: string; name: string; email: string | null; active: number }

export type Sender = {
  push: (sub: { endpoint: string; p256dh: string; auth: string }, payload: unknown) => Promise<'ok' | 'gone' | string>;
  mail: (to: string, subject: string, text: string, html: string) => Promise<void>;
};

export function defaultSender(db: DB): Sender {
  return {
    push: (sub, payload) => sendPush(sub, payload, vapid(db)),
    mail: async (to, subject, text, html) => {
      const m = mailSettings(db);
      if (m.provider === 'm365' && m.method === 'graph') {
        if (!m.graph?.clientSecret) throw new Error('Microsoft 365 email is not finished (Escalation → Email)');
        return sendGraphMail(m.graph, to, subject, text, html);
      }
      if (!m.smtp?.host) throw new Error('email is not set up (Escalation → Email)');
      await sendMail(m.smtp, to, subject, text, html);
    },
  };
}

// Email settings: Microsoft 365 (Graph or SMTP), Gmail (app password) or any SMTP server.
export interface MailSettings { provider: 'm365' | 'gmail' | 'smtp'; method?: 'graph' | 'smtp'; smtp?: Smtp; graph?: Graph }
export function mailSettings(db: DB): MailSettings {
  const m = getSetting<MailSettings>(db, 'mail');
  if (m) return m;
  const legacy = getSetting<Smtp>(db, 'smtp');
  return { provider: 'smtp', method: 'smtp', smtp: legacy };
}

// Room of an alert's device ("Unassigned" when the device has none; system alerts have no room).
export function roomOf(db: DB, deviceId: string | null): string {
  if (!deviceId) return '';
  const d = db.prepare('SELECT room FROM devices WHERE id = ?').get(deviceId) as { room: string | null } | undefined;
  return d ? (d.room || 'Unassigned') : '';
}

function deviceName(db: DB, deviceId: string | null): string {
  if (!deviceId) return 'System';
  const d = db.prepare('SELECT name FROM devices WHERE id = ?').get(deviceId) as { name: string | null } | undefined;
  return d?.name || deviceId.split(':').pop() || deviceId;
}

async function notifyPerson(db: DB, send: Sender, a: AlertRow, policyId: number | null, level: number, p: Person, channels: string[], resolved: boolean): Promise<void> {
  const base = getSetting<string>(db, 'publicUrl') || getSetting<string>(db, 'seenUrl') || '';
  const name = deviceName(db, a.device);
  const site = (db.prepare('SELECT name FROM sites WHERE id = ?').get(a.site_id) as { name: string } | undefined)?.name ?? a.site_id;
  const title = resolved ? `Resolved · ${name}` : `${a.severity.toUpperCase()}${level > 0 ? ` · level ${level + 1}` : ''} · ${name}`;
  const body = resolved ? `${a.message} (${site}) is resolved.` : `${a.message} · ${site}`;
  const url = `${base}/tech#alert-${a.id}`;
  const log = (channel: string, status: string, detail = '') =>
    db.prepare('INSERT INTO alert_notifications(alert_id, policy_id, level, person_id, channel, status, detail, time) VALUES (?,?,?,?,?,?,?,?)')
      .run(a.id, policyId, resolved ? -1 : level, p.id, channel, status, detail, now());

  for (const ch of channels) {
    if (ch === 'push') {
      const subs = db.prepare('SELECT id, endpoint, p256dh, auth FROM push_subs WHERE person_id = ?').all(p.id) as { id: number; endpoint: string; p256dh: string; auth: string }[];
      if (!subs.length) { log('push', 'skipped', 'no phone registered in the technician app'); continue; }
      for (const s of subs) {
        const r = await send.push(s, { title, body, url, alertId: a.id, severity: resolved ? 'resolved' : a.severity, tag: `alert-${a.id}` });
        if (r === 'gone') db.prepare('DELETE FROM push_subs WHERE id = ?').run(s.id);
        log('push', r === 'ok' ? 'sent' : 'failed', r === 'ok' ? '' : r);
      }
    } else if (ch === 'email') {
      if (!p.email) { log('email', 'skipped', 'no email address'); continue; }
      try {
        const html = `<div style="font-family:Segoe UI,Arial,sans-serif"><h2 style="margin:0 0 8px;color:${resolved ? '#166534' : a.severity === 'critical' ? '#991B1B' : '#92400E'}">${esc(title)}</h2>
          <p>${esc(body)}</p><p>Opened ${esc(a.opened_at)} · seen ${a.count} time(s)</p>
          ${base ? `<p><a href="${esc(url)}" style="background:#1D4ED8;color:#fff;padding:10px 16px;border-radius:8px;text-decoration:none">Open in VIGIL</a></p>` : ''}
          <p style="color:#64748B;font-size:12px">VIGIL by Pixora · escalation level ${level + 1}</p></div>`;
        await send.mail(p.email, `[VIGIL] ${title}`, `${title}\n${body}\n${url}`, html);
        log('email', 'sent');
      } catch (e) {
        log('email', 'failed', e instanceof Error ? e.message : String(e));
      }
    }
  }
}

const esc = (s: string) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!));

let running = false;

// Runs every 20 s. Returns the number of notifications attempted.
export async function escalate(db: DB, send: Sender): Promise<number> {
  if (running) return 0;
  running = true;
  let count = 0;
  try {
    const policies = db.prepare('SELECT * FROM policies WHERE enabled = 1').all() as unknown as PolicyRow[];
    if (!policies.length) return 0;
    const people = new Map((db.prepare('SELECT id, name, email, active FROM people').all() as unknown as Person[]).map((p) => [p.id, p]));
    const open = db.prepare(`SELECT * FROM alerts WHERE status = 'open'`).all() as unknown as AlertRow[];
    for (const a of open) {
      const ageMin = (Date.now() - Date.parse(a.opened_at)) / 60_000;
      for (const pol of policies) {
        if (pol.severity !== 'any' && pol.severity !== a.severity) continue;
        if (pol.site_id && pol.site_id !== a.site_id) continue;
        const rooms = JSON.parse(pol.rooms || '[]') as string[];
        if (rooms.length && !rooms.includes(roomOf(db, a.device))) continue;
        const steps = JSON.parse(pol.steps) as Step[];
        for (let lvl = 0; lvl < steps.length; lvl++) {
          const st = steps[lvl];
          if (ageMin < st.afterMin) break;
          const done = db.prepare('SELECT 1 FROM alert_notifications WHERE alert_id = ? AND policy_id = ? AND level = ? LIMIT 1').get(a.id, pol.id, lvl);
          if (done) continue;
          for (const pid of st.people) {
            const p = people.get(pid);
            if (!p || !p.active) continue;
            await notifyPerson(db, send, a, pol.id, lvl, p, st.channels, false);
            count++;
          }
        }
      }
    }
    // Resolved notices: alerts resolved since they were escalated, not yet announced.
    const resolved = db.prepare(`SELECT a.* FROM alerts a WHERE a.status = 'resolved'
      AND EXISTS (SELECT 1 FROM alert_notifications n WHERE n.alert_id = a.id AND n.level >= 0)
      AND NOT EXISTS (SELECT 1 FROM alert_notifications n WHERE n.alert_id = a.id AND n.level = -1)`).all() as unknown as AlertRow[];
    for (const a of resolved) {
      const who = db.prepare(`SELECT DISTINCT n.person_id, n.policy_id FROM alert_notifications n WHERE n.alert_id = ? AND n.level >= 0 AND n.status = 'sent'`).all(a.id) as { person_id: string; policy_id: number }[];
      if (!who.length) {
        db.prepare('INSERT INTO alert_notifications(alert_id, policy_id, level, person_id, channel, status, detail, time) VALUES (?,?,?,?,?,?,?,?)').run(a.id, null, -1, '-', '-', 'skipped', 'nobody was reached', now());
        continue;
      }
      for (const w of who) {
        const pol = policies.find((p) => p.id === w.policy_id);
        const p = people.get(w.person_id);
        if (!p || (pol && !pol.notify_resolved)) continue;
        await notifyPerson(db, send, a, w.policy_id, -1, p, ['push', 'email'], true);
        count++;
      }
    }
  } finally {
    running = false;
  }
  return count;
}
