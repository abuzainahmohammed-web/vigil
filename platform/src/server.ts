// VIGIL platform v0.1: HTTP server for edges (/v1/...) and for the web app (/api/...).
import { createServer, type IncomingMessage, type ServerResponse, type Server } from 'node:http';
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { type DB, openDB, now, audit } from './db.ts';
import { defaultSettings, evaluate, headerStatus, type Settings } from './alerts.ts';
import { ingest, type Batch } from './ingest.ts';
import { escalate, defaultSender, vapid, getSetting, setSetting, mailSettings, type MailSettings, type Sender, type Step } from './escalation.ts';
import { security, weekOf, hashPassword, checkPassword, passwordProblem, usernameFrom, createInvite, findInvite, issuePin, checkPin, weeklyPins, newSession, sessionPerson, renew, locked, failed, cleared, sha, type Security } from './auth.ts';
import { type Smtp, type Graph } from './notify.ts';
import { attachAgents, enrolAgent, rotateAgentSecret, removeAgent, AGENT_PATH } from './agents.ts';
import { classify } from './classify.ts';

export interface Options { dbPath: string; adminToken: string; settings?: Partial<Settings>; sender?: Sender; escalateMs?: number; agentHeartbeat?: number }

export interface Actor { id: string; name: string; role: string; username?: string; mustChange?: boolean }
const MANAGERS = new Set(['admin', 'manager', 'supervisor']);

export const hashToken = (t: string): string => createHash('sha256').update(t).digest('hex');
export const newToken = (): string => randomBytes(24).toString('base64url');

const WEB = (f: string) => fileURLToPath(new URL('../web/' + f, import.meta.url));
const STATIC: Record<string, [string, string]> = {
  '/': ['index.html', 'text/html; charset=utf-8'],
  '/index.html': ['index.html', 'text/html; charset=utf-8'],
  '/tech': ['tech.html', 'text/html; charset=utf-8'],
  '/sw.js': ['sw.js', 'text/javascript; charset=utf-8'],
  '/manifest.webmanifest': ['manifest.webmanifest', 'application/manifest+json'],
  '/icon.svg': ['icon.svg', 'image/svg+xml'],
  // PNG icons: Android shows notification and home-screen icons only as PNG (SVG gives a white box).
  '/icon-192.png': ['icon-192.png', 'image/png'],
  '/icon-512.png': ['icon-512.png', 'image/png'],
  '/icon-maskable-512.png': ['icon-maskable-512.png', 'image/png'],
  '/badge-96.png': ['badge-96.png', 'image/png'],
  '/devices.js': ['devices.js', 'text/javascript; charset=utf-8'],
  '/qr.js': ['qr.js', 'text/javascript; charset=utf-8'],
};
const MAX_BODY = 8 * 1024 * 1024;

class HttpError extends Error {
  status: number;
  constructor(status: number, message: string) { super(message); this.status = status; }
}

export function startPlatform(opts: Options): { server: Server; db: DB; stop: () => void } {
  const db = openDB(opts.dbPath);
  const s: Settings = { ...defaultSettings, ...opts.settings };
  const sender = opts.sender ?? defaultSender(db);
  let lastSeenUrl = '';
  const pairTries = new Map<string, number[]>();
  vapid(db);
  const timer = setInterval(() => { try { evaluate(db, s); } catch (e) { console.error('evaluate:', e); } }, 30_000);
  const escTimer = setInterval(() => {
    escalate(db, sender).catch((e) => console.error('escalate:', e));
    weeklyPins(db, sender).catch((e) => console.error('weekly PINs:', e));
  }, opts.escalateMs ?? 20_000);

  const server = createServer((req, res) => {
    handle(req, res).catch((e: unknown) => {
      const status = e instanceof HttpError ? e.status : 500;
      if (status === 500) console.error(e);
      send(res, status, { error: e instanceof Error ? e.message : 'error' });
    });
  });

  async function handle(req: IncomingMessage, res: ServerResponse): Promise<void> {
    const url = new URL(req.url ?? '/', 'http://local');
    const path = url.pathname;
    const m = req.method ?? 'GET';

    if (m === 'GET' && STATIC[path]) {
      const [file, type] = STATIC[path];
      const h: Record<string, string> = { 'content-type': type, 'cache-control': 'no-store' };
      if (path === '/sw.js') h['service-worker-allowed'] = '/';
      res.writeHead(200, h);
      res.end(readFileSync(WEB(file)));
      return;
    }
    if (m === 'GET' && path === '/healthz') return send(res, 200, { ok: true, time: now() });

    // ---------- edge pairing (no token yet: the one-time code is the credential) ----------
    if (m === 'POST' && path === '/v1/pair') {
      const ip = String(req.headers['cf-connecting-ip'] ?? req.socket.remoteAddress ?? '');
      const recent = (pairTries.get(ip) ?? []).filter((t) => Date.now() - t < 10 * 60_000);
      if (recent.length >= 10) throw new HttpError(429, 'too many pairing attempts: wait 10 minutes');
      pairTries.set(ip, [...recent, Date.now()]);
      const b = (await body(req)) as { code?: string; edgeId?: string; hostname?: string; version?: string; os?: string };
      const code = String(b.code ?? '').toUpperCase().replace(/[^A-Z0-9]/g, '');
      const row = db.prepare('SELECT p.*, s.name site_name FROM edge_pairings p JOIN sites s ON s.id = p.site_id WHERE p.code_hash = ?').get(hashToken(code)) as
        { code_hash: string; site_id: string; site_name: string; expires_at: string; used_at: string | null } | undefined;
      if (!row || row.used_at || row.expires_at < now()) throw new HttpError(403, 'this pairing code is not valid or has expired: make a new one in the dashboard');
      let id = String(b.edgeId ?? '').toLowerCase().replace(/[^a-z0-9._-]/g, '').slice(0, 60) || 'edge-' + randomBytes(3).toString('hex');
      const existing = db.prepare('SELECT site_id FROM edges WHERE id = ?').get(id) as { site_id: string } | undefined;
      const token = newToken();
      if (existing && existing.site_id === row.site_id) {
        db.prepare('UPDATE edges SET token_hash = ? WHERE id = ?').run(hashToken(token), id); // same PC re-paired: new token
      } else {
        if (existing) id = `${id}-${randomBytes(2).toString('hex')}`;
        db.prepare('INSERT INTO edges(id, site_id, token_hash, created_at) VALUES (?,?,?,?)').run(id, row.site_id, hashToken(token), now());
      }
      db.prepare('UPDATE edges SET version = ?, info = ? WHERE id = ?').run(b.version ?? null, JSON.stringify({ hostname: b.hostname, os: b.os, version: b.version }), id);
      db.prepare('UPDATE edge_pairings SET used_at = ?, edge_id = ? WHERE code_hash = ?').run(now(), id, row.code_hash);
      audit(db, 'pairing', 'edge.pair', { edge: id, site: row.site_id, hostname: b.hostname, ip });
      return send(res, 200, { edge: id, token, site: row.site_id, siteName: row.site_name });
    }

    // ---------- edge endpoints ----------
    if (path.startsWith('/v1/')) {
      const edge = edgeAuth(req);
      if (m === 'POST' && path === '/v1/ingest') {
        const batch = (await body(req)) as Batch;
        if (batch.edge !== edge.id || !Array.isArray(batch.records)) throw new HttpError(400, 'edge id mismatch or no records');
        return send(res, 200, { accepted: ingest(db, s, edge, batch) });
      }
      if (m === 'GET' && path === '/v1/edge/commands') {
        const wait = Math.min(Number(url.searchParams.get('wait') ?? 0), 25);
        db.prepare('UPDATE edges SET last_seen = ? WHERE id = ?').run(now(), edge.id);
        return send(res, 200, { commands: await takeCommands(edge.id, wait * 1000) });
      }
      const r = path.match(/^\/v1\/edge\/commands\/(\d+)\/result$/);
      if (m === 'POST' && r) {
        const b = (await body(req)) as { ok?: boolean; message?: string };
        db.prepare(`UPDATE commands SET status = ?, result = ?, updated_at = ? WHERE id = ? AND edge_id = ?`)
          .run(b.ok ? 'ok' : 'failed', b.message ?? '', now(), Number(r[1]), edge.id);
        return send(res, 200, { ok: true });
      }
      throw new HttpError(404, 'not found');
    }

    // ---------- web app / integrations API ----------
    if (path.startsWith('/api/')) {
      // Remember the public address people reach us on (e.g. the HTTPS tunnel), for links in notifications.
      const host = String(req.headers['x-forwarded-host'] ?? req.headers.host ?? '');
      if (host && !/^(localhost|127\.|\[::1\]|0\.0\.0\.0)/.test(host) && (req.headers['cf-visitor'] || req.headers['x-forwarded-proto'] === 'https')) {
        const seen = `https://${host}`;
        if (seen !== lastSeenUrl) { lastSeenUrl = seen; setSetting(db, 'seenUrl', seen); }
      }
      const pub = await authPublic(m, path, req);
      if (pub !== undefined) return send(res, pub[0], pub[1]);
      const who = auth(req);
      const actor = who.id;
      const manager = () => { if (!MANAGERS.has(who.role)) throw new HttpError(403, 'needs a supervisor, manager or admin'); };
      const r2 = await apiExtra(m, path, url, req, who, manager);
      if (r2 !== undefined) return send(res, r2[0], r2[1]);
      if (m === 'GET' && path === '/api/status') {
        const site = url.searchParams.get('site') ?? undefined;
        const devices = db.prepare(`SELECT COUNT(*) total, SUM(online = 1) online FROM devices`).get() as { total: number; online: number };
        const edges = db.prepare(`SELECT COUNT(*) total, SUM(last_seen > ?) live FROM edges WHERE kind = 'edge'`)
          .get(new Date(Date.now() - s.edgeSilentMinutes * 60_000).toISOString()) as { total: number; live: number };
        return send(res, 200, { header: headerStatus(db, site), devices, edges, time: now() });
      }
      if (m === 'GET' && path === '/api/sites') return send(res, 200, db.prepare('SELECT * FROM sites ORDER BY name').all());
      if (m === 'POST' && path === '/api/sites') {
        manager();
        const b = (await body(req)) as { id?: string; name?: string; kind?: string };
        if (!b.id || !b.name) throw new HttpError(400, 'id and name are required');
        db.prepare('INSERT INTO sites(id, name, kind, created_at) VALUES (?,?,?,?)').run(b.id, b.name, b.kind ?? 'corporate', now());
        audit(db, actor, 'site.create', b);
        return send(res, 201, { id: b.id });
      }
      if (m === 'GET' && path === '/api/edges') {
        const rows = db.prepare(`SELECT e.id, e.site_id, s.name site_name, e.last_seen, e.version, e.created_at, e.info FROM edges e LEFT JOIN sites s ON s.id = e.site_id WHERE e.kind = 'edge' ORDER BY e.id`).all() as Record<string, unknown>[];
        return send(res, 200, rows.map((r) => ({ ...r, info: JSON.parse(String(r.info || '{}')) })));
      }
      if (m === 'GET' && path === '/api/agents') {
        const rows = db.prepare(`SELECT a.id, a.site_id, s.name site_name, a.created_at, e.last_seen, e.info, c.connected, c.health
          FROM cloud_agents a LEFT JOIN sites s ON s.id = a.site_id LEFT JOIN edges e ON e.id = 'cloud-' || a.id
          LEFT JOIN controllers c ON c.id = 'cloud-' || a.id || ':' || a.id ORDER BY a.id`).all() as Record<string, unknown>[];
        const live = new Set(hub.connected());
        return send(res, 200, rows.map((r) => ({ ...r, info: JSON.parse(String(r.info || '{}')), health: JSON.parse(String(r.health || '{}')), connected: live.has(String(r.id)) })));
      }
      if (m === 'POST' && path === '/api/agents') {
        manager();
        const b = (await body(req)) as { id?: string; site?: string };
        if (!b.id || !b.site) throw new HttpError(400, 'id and site are required');
        let secret: string;
        try { secret = enrolAgent(db, b.id.trim().toLowerCase(), b.site); } catch (e) { throw new HttpError(400, (e as Error).message); }
        audit(db, actor, 'agent.enrol', { id: b.id, site: b.site });
        return send(res, 201, { id: b.id.trim().toLowerCase(), secret, path: AGENT_PATH, url: lastSeenUrl ? lastSeenUrl.replace(/^http/, 'ws') + AGENT_PATH : '' });
      }
      const ag = path.match(/^\/api\/agents\/([a-z0-9._-]+)(\/secret)?$/);
      if (ag && m === 'POST' && ag[2]) {
        manager();
        let secret: string;
        try { secret = rotateAgentSecret(db, ag[1]); } catch (e) { throw new HttpError(404, (e as Error).message); }
        audit(db, actor, 'agent.secret_rotate', { id: ag[1] });
        return send(res, 200, { id: ag[1], secret });
      }
      if (ag && m === 'DELETE' && !ag[2]) {
        manager();
        removeAgent(db, ag[1]);
        audit(db, actor, 'agent.remove', { id: ag[1] });
        return send(res, 200, { ok: true });
      }
      if (m === 'POST' && path === '/api/edges/pairing') {
        manager();
        const b = (await body(req)) as { site?: string; siteName?: string; kind?: string };
        let site = b.site;
        if (!site && b.siteName) {
          site = b.siteName.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '').slice(0, 40) || 'site';
          if (!db.prepare('SELECT 1 FROM sites WHERE id = ?').get(site)) {
            db.prepare('INSERT INTO sites(id, name, kind, created_at) VALUES (?,?,?,?)').run(site, b.siteName, b.kind ?? 'corporate', now());
            audit(db, actor, 'site.create', { id: site, name: b.siteName });
          }
        }
        if (!site || !db.prepare('SELECT 1 FROM sites WHERE id = ?').get(site)) throw new HttpError(400, 'choose a site');
        const A = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789';
        const raw = Array.from(randomBytes(8), (x) => A[x % A.length]).join('');
        const expires = new Date(Date.now() + 24 * 3600_000).toISOString();
        db.prepare('INSERT INTO edge_pairings(code_hash, site_id, created_by, expires_at) VALUES (?,?,?,?)').run(hashToken(raw), site, actor, expires);
        audit(db, actor, 'edge.pairing_code', { site });
        return send(res, 201, { code: raw.slice(0, 4) + '-' + raw.slice(4), site, expiresAt: expires });
      }
      const ed = path.match(/^\/api\/edges\/([a-z0-9._-]+)$/);
      if (m === 'DELETE' && ed) {
        manager();
        const id = ed[1];
        db.exec('BEGIN');
        try {
          db.prepare('DELETE FROM devices WHERE edge_id = ?').run(id);
          db.prepare('DELETE FROM controllers WHERE edge_id = ?').run(id);
          db.prepare('DELETE FROM discovered WHERE edge_id = ?').run(id);
          db.prepare('DELETE FROM commands WHERE edge_id = ?').run(id);
          db.prepare(`UPDATE alerts SET status = 'resolved', resolved_at = ?, updated_at = ? WHERE edge_id = ? AND status != 'resolved'`).run(now(), now(), id);
          db.prepare('DELETE FROM edges WHERE id = ?').run(id);
          db.exec('COMMIT');
        } catch (e) { db.exec('ROLLBACK'); throw e; }
        audit(db, actor, 'edge.remove', { id });
        return send(res, 200, { ok: true });
      }
      if (m === 'POST' && path === '/api/edges') {
        manager();
        const b = (await body(req)) as { id?: string; site?: string };
        if (!b.id || !b.site) throw new HttpError(400, 'id and site are required');
        const token = newToken();
        db.prepare('INSERT INTO edges(id, site_id, token_hash, created_at) VALUES (?,?,?,?)').run(b.id, b.site, hashToken(token), now());
        audit(db, actor, 'edge.create', { id: b.id, site: b.site });
        return send(res, 201, { id: b.id, token, note: 'Shown once. Put it in the edge config as uplink.token.' });
      }
      if (m === 'GET' && path === '/api/devices') {
        const rows = db.prepare(`SELECT d.*, e.site_id FROM devices d JOIN edges e ON e.id = d.edge_id ORDER BY d.room, d.name, d.id`).all() as
          Record<string, unknown>[];
        return send(res, 200, rows.map((r) => ({ ...r, points: JSON.parse(String(r.points)), online: r.online === null ? null : r.online === 1 })));
      }
      const hist = path.match(/^\/api\/devices\/(.+)\/history$/);
      if (m === 'GET' && hist) {
        const limit = Math.min(Number(url.searchParams.get('limit') ?? 100), 1000);
        const rows = db.prepare('SELECT kind, body, time FROM records WHERE device = ? ORDER BY time DESC LIMIT ?')
          .all(decodeURIComponent(hist[1]), limit) as { kind: string; body: string; time: string }[];
        return send(res, 200, rows.map((r) => ({ ...r, body: JSON.parse(r.body) })));
      }
      if (m === 'GET' && path === '/api/discovery') {
        // Identified again on every read, so database improvements show without a new scan.
        const rows = db.prepare(`SELECT d.edge_id, d.ip, d.body, d.first_seen, d.last_seen, e.site_id, s.name AS site_name, e.kind,
            (SELECT v.id FROM devices v WHERE v.edge_id = d.edge_id AND (v.device_ref LIKE '%disc-' || replace(d.ip, '.', '-') OR v.host = d.ip
               OR (v.mac IS NOT NULL AND v.mac = upper(json_extract(d.body, '$.mac')))) LIMIT 1) AS adopted
          FROM discovered d LEFT JOIN edges e ON e.id = d.edge_id LEFT JOIN sites s ON s.id = e.site_id
          ORDER BY s.name, d.edge_id, d.last_seen DESC`).all() as Record<string, unknown>[];
        return send(res, 200, rows.map((r) => ({
          ...classify(JSON.parse(String(r.body)), { agent: r.kind === 'agent' }), edge: r.edge_id, site: r.site_id, siteName: r.site_name ?? r.site_id,
          via: r.kind === 'agent' ? String(r.edge_id).replace(/^cloud-/, '') : r.edge_id, firstSeen: r.first_seen, lastSeen: r.last_seen,
          adopted: !!r.adopted, adoptedAs: r.adopted ?? undefined,
        })));
      }
      if (m === 'GET' && path === '/api/controllers') {
        const rows = db.prepare('SELECT * FROM controllers ORDER BY id').all() as Record<string, unknown>[];
        return send(res, 200, rows.map((r) => ({ ...r, connected: r.connected === 1, health: JSON.parse(String(r.health)) })));
      }
      if (m === 'GET' && path === '/api/alerts') {
        const status = url.searchParams.get('status') ?? 'active';
        const sql = status === 'all' ? 'SELECT * FROM alerts ORDER BY updated_at DESC LIMIT 500'
          : `SELECT * FROM alerts WHERE status != 'resolved' ORDER BY CASE severity WHEN 'critical' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END, opened_at`;
        return send(res, 200, db.prepare(sql).all());
      }
      const al = path.match(/^\/api\/alerts\/(\d+)\/(ack|resolve)$/);
      if (m === 'POST' && al) {
        if (al[2] === 'ack') {
          db.prepare(`UPDATE alerts SET status = 'acknowledged', acked_by = ?, acked_at = ?, updated_at = ? WHERE id = ? AND status = 'open'`).run(who.name, now(), now(), Number(al[1]));
        } else {
          db.prepare(`UPDATE alerts SET status = 'resolved', resolved_at = ?, updated_at = ? WHERE id = ?`).run(now(), now(), Number(al[1]));
        }
        audit(db, actor, `alert.${al[2]}`, { id: Number(al[1]) });
        return send(res, 200, { ok: true });
      }
      if (m === 'POST' && path === '/api/commands') {
        const b = (await body(req)) as { edge?: string; device?: string; action?: string; args?: Record<string, unknown> };
        if (!b.edge || !b.device || !b.action) throw new HttpError(400, 'edge, device and action are required');
        const t = now();
        const r = db.prepare(`INSERT INTO commands(edge_id, device, action, args, requested_by, created_at, updated_at) VALUES (?,?,?,?,?,?,?)`)
          .run(b.edge, b.device, b.action, JSON.stringify(b.args ?? {}), actor, t, t);
        audit(db, actor, 'command.queue', b);
        return send(res, 202, { id: Number(r.lastInsertRowid), status: 'queued' });
      }
      const cm = path.match(/^\/api\/commands\/(\d+)$/);
      if (m === 'GET' && cm) {
        const row = db.prepare('SELECT * FROM commands WHERE id = ?').get(Number(cm[1]));
        if (!row) throw new HttpError(404, 'no such command');
        return send(res, 200, row);
      }
      throw new HttpError(404, 'not found');
    }
    throw new HttpError(404, 'not found');
  }

  function edgeAuth(req: IncomingMessage): { id: string; site_id: string } {
    const tok = bearer(req);
    const row = tok ? db.prepare('SELECT id, site_id FROM edges WHERE token_hash = ?').get(hashToken(tok)) as { id: string; site_id: string } | undefined : undefined;
    if (!row) throw new HttpError(401, 'unknown edge token');
    return row;
  }

  function auth(req: IncomingMessage): Actor {
    const tok = bearer(req);
    if (!tok) throw new HttpError(401, 'sign in required');
    const a = Buffer.from(hashToken(tok)), b = Buffer.from(hashToken(opts.adminToken));
    if (timingSafeEqual(a, b)) return { id: 'admin', name: 'Administrator', role: 'admin' };
    const p = sessionPerson(db, tok);
    if (!p) throw new HttpError(401, 'sign in required');
    if (p.session_expired) throw new HttpError(401, 'pin_renew'); // the device renews with this week's PIN
    return { id: p.id, name: p.name, role: p.role, username: p.username ?? undefined, mustChange: p.must_change === 1 };
  }

  // Sign-in endpoints that work without a session.
  async function authPublic(m: string, path: string, req: IncomingMessage): Promise<[number, unknown] | undefined> {
    const ip = String(req.headers['cf-connecting-ip'] ?? req.socket.remoteAddress ?? '');
    const device = String(req.headers['user-agent'] ?? '').slice(0, 160);
    if (m === 'GET' && path === '/api/auth/config') return [200, { pinRequired: security(db).pinRequired }];
    if (m === 'POST' && path === '/api/auth/login') {
      const b = (await body(req)) as { username?: string; password?: string; pin?: string; kind?: string };
      const u = String(b.username ?? '').trim().toLowerCase();
      const keys = [`u:${u}`, `ip:${ip}`];
      if (locked(keys)) throw new HttpError(429, 'too many attempts: wait 15 minutes');
      const p = db.prepare('SELECT * FROM people WHERE username = ? AND active = 1').get(u) as never as Parameters<typeof newSession>[1] | undefined;
      if (!p || !checkPassword(p.pass_hash, String(b.password ?? ''))) { failed(keys); throw new HttpError(401, 'wrong username or password'); }
      if (security(db).pinRequired) {
        if (!b.pin) {
          const has = db.prepare('SELECT 1 FROM weekly_pins WHERE person_id = ? AND week = ?').get(p.id, weekOf(security(db)));
          if (!has) await issuePin(db, sender, p, 'requested');
          return [200, { pinNeeded: true }];
        }
        if (!checkPin(db, p.id, String(b.pin))) { failed(keys); throw new HttpError(401, 'wrong PIN: use the newest PIN sent to your phone or email'); }
      }
      cleared(keys);
      audit(db, p.id, 'auth.login', { ip, kind: b.kind });
      return [200, newSession(db, p, String(b.kind ?? 'web'), device)];
    }
    if (m === 'POST' && path === '/api/auth/pin') {
      const b = (await body(req)) as { username?: string };
      const u = String(b.username ?? '').trim().toLowerCase();
      const keys = [`pin:${u}`, `pinip:${ip}`];
      if (locked(keys)) throw new HttpError(429, 'a PIN was sent several times already: wait 15 minutes');
      failed(keys); // counts requests, not failures
      const p = db.prepare('SELECT * FROM people WHERE username = ? AND active = 1 AND pass_hash IS NOT NULL').get(u) as never as Parameters<typeof issuePin>[2] | undefined;
      if (p) await issuePin(db, sender, p, 'requested');
      return [200, { ok: true, note: 'If the username exists, the PIN was sent to its registered phones and email.' }];
    }
    const inv = path.match(/^\/api\/auth\/invite\/([A-Za-z0-9_-]{10,64})$/);
    if (m === 'GET' && inv) {
      const i = findInvite(db, inv[1]);
      if (!i) throw new HttpError(404, 'this invitation is not valid any more: ask for a new one');
      return [200, { name: i.name, username: i.username }];
    }
    if (m === 'POST' && path === '/api/auth/accept') {
      const b = (await body(req)) as { code?: string; password?: string; kind?: string };
      const i = findInvite(db, String(b.code ?? ''));
      if (!i) throw new HttpError(404, 'this invitation is not valid any more: ask for a new one');
      const problem = passwordProblem(String(b.password ?? ''), i.username);
      if (problem) throw new HttpError(400, problem);
      db.prepare('UPDATE people SET pass_hash = ?, must_change = 0 WHERE id = ?').run(hashPassword(String(b.password)), i.person_id);
      db.prepare('UPDATE invites SET used_at = ? WHERE person_id = ? AND used_at IS NULL').run(now(), i.person_id);
      const p = db.prepare('SELECT * FROM people WHERE id = ?').get(i.person_id) as never as Parameters<typeof newSession>[1];
      audit(db, p.id, 'auth.invite_accepted', { ip });
      // The invite proves who this is: show this week's PIN once, so the person can also sign in
      // inside the installed app (iPhone keeps Home Screen apps separate from Safari).
      const issued = security(db).pinRequired ? await issuePin(db, sender, p, 'invite') : null;
      return [200, { ...newSession(db, p, String(b.kind ?? 'app'), device), pin: issued?.pin }];
    }
    if (m === 'POST' && path === '/api/auth/renew') {
      const b = (await body(req)) as { refresh?: string; pin?: string };
      const keys = [`renew:${ip}`];
      if (locked(keys)) throw new HttpError(429, 'too many attempts: wait 15 minutes');
      const r = renew(db, String(b.refresh ?? ''), String(b.pin ?? ''), device);
      if (r === 'expired') throw new HttpError(401, 'signed out: sign in again');
      if (r === 'pin') { failed(keys); throw new HttpError(401, 'wrong PIN'); }
      return [200, r];
    }
    return undefined;
  }

  // People, escalation policies, notification settings, push, statistics.
  async function apiExtra(m: string, path: string, url: URL, req: IncomingMessage, who: Actor, manager: () => void): Promise<[number, unknown] | undefined> {
    if (m === 'GET' && path === '/api/me') return [200, who];
    if (m === 'POST' && path === '/api/auth/password') {
      if (who.id === 'admin') throw new HttpError(400, 'the administrator token has no password');
      const b = (await body(req)) as { current?: string; password?: string };
      const p = db.prepare('SELECT * FROM people WHERE id = ?').get(who.id) as { pass_hash: string; username: string };
      if (!checkPassword(p.pass_hash, String(b.current ?? ''))) throw new HttpError(400, 'the current password is not right');
      const problem = passwordProblem(String(b.password ?? ''), p.username);
      if (problem) throw new HttpError(400, problem);
      db.prepare('UPDATE people SET pass_hash = ?, must_change = 0 WHERE id = ?').run(hashPassword(String(b.password)), who.id);
      audit(db, who.id, 'auth.password_changed', {});
      return [200, { ok: true }];
    }
    if (m === 'POST' && path === '/api/auth/logout') {
      const tok = bearer(req);
      if (tok) db.prepare('DELETE FROM sessions WHERE id_hash = ?').run(sha(tok));
      return [200, { ok: true }];
    }
    if (who.mustChange) throw new HttpError(403, 'must_change_password');
    if (m === 'GET' && path === '/api/people') {
      const week = weekOf(security(db));
      const rows = db.prepare(`SELECT p.id, p.name, p.username, p.role, p.department, p.email, p.phone, p.active, p.created_at, p.last_login, p.must_change,
        (p.pass_hash IS NOT NULL) AS has_password,
        (SELECT COUNT(*) FROM push_subs s WHERE s.person_id = p.id) AS phones,
        (SELECT COUNT(*) FROM sessions x WHERE x.person_id = p.id AND x.refresh_until > ?) AS sessions,
        (SELECT w.sent_at FROM weekly_pins w WHERE w.person_id = p.id AND w.week = ?) AS pin_sent,
        (SELECT w.sent_to FROM weekly_pins w WHERE w.person_id = p.id AND w.week = ?) AS pin_to,
        (SELECT i.expires_at FROM invites i WHERE i.person_id = p.id AND i.used_at IS NULL AND i.expires_at > ?) AS invite_until
        FROM people p ORDER BY p.name`).all(now(), week, week, now());
      return [200, rows];
    }
    if (m === 'POST' && path === '/api/people') {
      manager();
      const b = (await body(req)) as { name?: string; username?: string; role?: string; department?: string; email?: string; phone?: string; password?: string };
      if (!b.name) throw new HttpError(400, 'name is required');
      const role = b.role ?? 'technician';
      if (!['technician', 'supervisor', 'manager', 'noc', 'admin'].includes(role)) throw new HttpError(400, 'unknown role');
      let username = String(b.username || usernameFrom(b.name)).trim().toLowerCase();
      if (!/^[a-z0-9][a-z0-9._-]{1,31}$/.test(username)) throw new HttpError(400, 'username: 2–32 letters, digits, dot, dash or underscore');
      if (db.prepare('SELECT 1 FROM people WHERE username = ?').get(username)) {
        if (b.username) throw new HttpError(409, `username ${username} is taken`);
        let n = 2; while (db.prepare('SELECT 1 FROM people WHERE username = ?').get(`${username}${n}`)) n++;
        username = `${username}${n}`;
      }
      let id = username.replace(/[^a-z0-9]+/g, '-');
      if (db.prepare('SELECT 1 FROM people WHERE id = ?').get(id)) id = `${id}-${randomBytes(2).toString('hex')}`;
      let passHash: string | null = null;
      if (b.password) {
        if (!b.email && security(db).pinRequired) throw new HttpError(400, 'a person with a set password needs an email address for the weekly PIN: add one, or use an invite (QR code) instead');
        const problem = passwordProblem(b.password, username);
        if (problem) throw new HttpError(400, problem);
        passHash = hashPassword(b.password);
      }
      db.prepare('INSERT INTO people(id, name, username, role, department, email, phone, pass_hash, must_change, created_at) VALUES (?,?,?,?,?,?,?,?,?,?)')
        .run(id, b.name, username, role, b.department || null, b.email || null, b.phone || null, passHash, passHash ? 1 : 0, now());
      audit(db, who.id, 'person.create', { id, username, name: b.name, role });
      const out: Record<string, unknown> = { id, username };
      if (!passHash) out.invite = createInvite(db, id, who.id);
      return [201, out];
    }
    const pp = path.match(/^\/api\/people\/([a-z0-9-]+)(?:\/(invite|password|signout|pin|invite-email))?$/);
    if (pp && (m === 'PUT' || m === 'DELETE' || m === 'POST')) {
      manager();
      const id = pp[1];
      const person = db.prepare('SELECT * FROM people WHERE id = ?').get(id) as { id: string; name: string; username: string; email: string | null; active: number; pass_hash: string | null; must_change: number; role: string } | undefined;
      if (!person) throw new HttpError(404, 'no such person');
      if (m === 'DELETE') { db.prepare('DELETE FROM people WHERE id = ?').run(id); audit(db, who.id, 'person.delete', { id }); return [200, { ok: true }]; }
      if (m === 'POST' && pp[2] === 'invite') {
        const inv = createInvite(db, id, who.id);
        audit(db, who.id, 'person.invite', { id });
        return [200, inv];
      }
      if (m === 'POST' && pp[2] === 'invite-email') {
        const b = (await body(req)) as { link?: string };
        if (!person.email) throw new HttpError(400, `${person.name} has no email address`);
        if (!String(b.link ?? '').includes('#invite=')) throw new HttpError(400, 'invite link missing');
        await sender.mail(person.email, 'You are invited to VIGIL',
          `Hello ${person.name},\n\nOpen this link on your phone to set your VIGIL password (username ${person.username}). It works once and expires in 72 hours:\n${b.link}\n`,
          `<div style="font-family:Segoe UI,Arial,sans-serif"><p>Hello ${escHtml(person.name)},</p><p>You have been added to VIGIL. Your username is <b>${escHtml(person.username)}</b>.</p>
           <p><a href="${escHtml(String(b.link))}" style="background:#1D4ED8;color:#fff;padding:10px 16px;border-radius:8px;text-decoration:none">Set my password</a></p>
           <p style="color:#64748B;font-size:12px">Open it on your phone to install the VIGIL app. The link works once and expires in 72 hours.</p></div>`);
        audit(db, who.id, 'person.invite_email', { id });
        return [200, { ok: true }];
      }
      if (m === 'POST' && pp[2] === 'password') {
        const b = (await body(req)) as { password?: string };
        const problem = passwordProblem(String(b.password ?? ''), person.username);
        if (problem) throw new HttpError(400, problem);
        db.prepare('UPDATE people SET pass_hash = ?, must_change = 1 WHERE id = ?').run(hashPassword(String(b.password)), id);
        db.prepare('DELETE FROM sessions WHERE person_id = ?').run(id);
        audit(db, who.id, 'person.password_set', { id });
        return [200, { ok: true }];
      }
      if (m === 'POST' && pp[2] === 'signout') {
        db.prepare('DELETE FROM sessions WHERE person_id = ?').run(id);
        db.prepare('DELETE FROM push_subs WHERE person_id = ?').run(id);
        audit(db, who.id, 'person.signout_all', { id });
        return [200, { ok: true }];
      }
      if (m === 'POST' && pp[2] === 'pin') {
        if (!person.pass_hash) throw new HttpError(400, `${person.name} has not set a password yet`);
        const { to } = await issuePin(db, sender, person, 'requested');
        return [200, { sentTo: to }];
      }
      const b = (await body(req)) as Record<string, unknown>;
      for (const k of ['name', 'role', 'department', 'email', 'phone', 'active']) {
        if (k in b) db.prepare(`UPDATE people SET ${k} = ? WHERE id = ?`).run(k === 'active' ? (b[k] ? 1 : 0) : (b[k] as string | null), id);
      }
      if (b.active === false) db.prepare('DELETE FROM sessions WHERE person_id = ?').run(id);
      audit(db, who.id, 'person.update', { id, ...b });
      return [200, { ok: true }];
    }
    if (m === 'GET' && path === '/api/rooms') {
      return [200, (db.prepare(`SELECT COALESCE(NULLIF(room, ''), 'Unassigned') room, COUNT(*) n FROM devices GROUP BY 1 ORDER BY 1`).all())];
    }
    if (m === 'GET' && path === '/api/settings/security') return [200, security(db)];
    if (m === 'PUT' && path === '/api/settings/security') {
      if (who.role !== 'admin' && who.role !== 'manager') throw new HttpError(403, 'needs a manager or admin');
      const b = (await body(req)) as Partial<Security>;
      const cur = security(db);
      const n: Security = { ...cur };
      if (typeof b.pinRequired === 'boolean') n.pinRequired = b.pinRequired;
      if (b.pinDay !== undefined) n.pinDay = Math.min(6, Math.max(0, Math.floor(Number(b.pinDay))));
      if (b.pinHour !== undefined) n.pinHour = Math.min(23, Math.max(0, Math.floor(Number(b.pinHour))));
      if (b.tzOffsetMin !== undefined) n.tzOffsetMin = Math.min(840, Math.max(-720, Math.floor(Number(b.tzOffsetMin))));
      setSetting(db, 'security', n);
      audit(db, who.id, 'settings.security', n);
      return [200, n];
    }
    if (m === 'GET' && path === '/api/policies') {
      const rows = db.prepare('SELECT * FROM policies ORDER BY id').all() as Record<string, unknown>[];
      return [200, rows.map((r) => ({ ...r, steps: JSON.parse(String(r.steps)), rooms: JSON.parse(String(r.rooms || '[]')), enabled: r.enabled === 1, notify_resolved: r.notify_resolved === 1 }))];
    }
    const pol = path.match(/^\/api\/policies(?:\/(\d+))?$/);
    if (pol && (m === 'POST' || m === 'PUT' || m === 'DELETE')) {
      manager();
      if (m === 'DELETE' && pol[1]) { db.prepare('DELETE FROM policies WHERE id = ?').run(Number(pol[1])); audit(db, who.id, 'policy.delete', { id: pol[1] }); return [200, { ok: true }]; }
      const b = (await body(req)) as { name?: string; severity?: string; site_id?: string | null; rooms?: string[]; steps?: Step[]; notify_resolved?: boolean; enabled?: boolean };
      if (!b.name || !Array.isArray(b.steps) || !b.steps.length) throw new HttpError(400, 'name and at least one level are required');
      if (!['critical', 'warning', 'any'].includes(b.severity ?? 'critical')) throw new HttpError(400, 'severity must be critical, warning or any');
      const steps = b.steps.map((st) => ({ afterMin: Math.max(0, Number(st.afterMin) || 0), people: (st.people ?? []).map(String),
        channels: (st.channels ?? []).filter((c) => c === 'push' || c === 'email') }));
      steps.sort((x, y) => x.afterMin - y.afterMin);
      const rooms = Array.isArray(b.rooms) ? [...new Set(b.rooms.map(String).filter(Boolean))].slice(0, 200) : [];
      const vals = [b.name, b.severity ?? 'critical', b.site_id || null, JSON.stringify(rooms), JSON.stringify(steps), b.notify_resolved === false ? 0 : 1, b.enabled === false ? 0 : 1];
      if (pol[1]) {
        db.prepare('UPDATE policies SET name=?, severity=?, site_id=?, rooms=?, steps=?, notify_resolved=?, enabled=? WHERE id=?').run(...vals, Number(pol[1]));
        audit(db, who.id, 'policy.update', { id: pol[1], ...b });
        return [200, { id: Number(pol[1]) }];
      }
      const r = db.prepare('INSERT INTO policies(name, severity, site_id, rooms, steps, notify_resolved, enabled, created_at) VALUES (?,?,?,?,?,?,?,?)').run(...vals, now());
      audit(db, who.id, 'policy.create', b);
      return [201, { id: Number(r.lastInsertRowid) }];
    }
    if (m === 'GET' && path === '/api/settings/notifications') {
      const ms = mailSettings(db);
      const mask = (v?: string) => (v ? '••••••' : '');
      return [200, { mail: { ...ms, smtp: ms.smtp ? { ...ms.smtp, pass: mask(ms.smtp.pass) } : undefined, graph: ms.graph ? { ...ms.graph, clientSecret: mask(ms.graph.clientSecret) } : undefined },
        publicUrl: getSetting<string>(db, 'publicUrl') ?? '', seenUrl: getSetting<string>(db, 'seenUrl') ?? '', vapidPublicKey: vapid(db).publicKey }];
    }
    if (m === 'PUT' && path === '/api/settings/notifications') {
      manager();
      const b = (await body(req)) as { mail?: Partial<MailSettings>; publicUrl?: string };
      if (b.mail) {
        const old = mailSettings(db);
        const provider = (['m365', 'gmail', 'smtp'] as const).find((x) => x === b.mail!.provider) ?? old.provider;
        const n: MailSettings = { provider, method: provider === 'm365' ? (b.mail.method === 'smtp' ? 'smtp' : 'graph') : 'smtp' };
        if (n.method === 'smtp') {
          const sm = { ...old.smtp, ...b.mail.smtp } as Smtp;
          if (!b.mail.smtp?.pass || b.mail.smtp.pass === '••••••') sm.pass = old.smtp?.pass ?? '';
          if (provider === 'gmail') Object.assign(sm, { host: 'smtp.gmail.com', port: 587, secure: false });
          if (provider === 'm365') Object.assign(sm, { host: 'smtp.office365.com', port: 587, secure: false });
          sm.port = Number(sm.port) || 587;
          sm.secure = sm.port === 465 ? true : !!sm.secure;
          if (!sm.from || (provider !== 'smtp' && !b.mail.smtp?.from)) sm.from = sm.user;
          n.smtp = sm;
        } else {
          const g = { ...old.graph, ...b.mail.graph } as Graph;
          if (!b.mail.graph?.clientSecret || b.mail.graph.clientSecret === '••••••') g.clientSecret = old.graph?.clientSecret ?? '';
          n.graph = g;
        }
        setSetting(db, 'mail', n);
      }
      if (typeof b.publicUrl === 'string') setSetting(db, 'publicUrl', b.publicUrl.replace(/\/+$/, ''));
      audit(db, who.id, 'settings.notifications', { provider: b.mail?.provider, publicUrl: b.publicUrl });
      return [200, { ok: true }];
    }
    if (m === 'POST' && path === '/api/settings/test') {
      const b = (await body(req)) as { person?: string; channel?: 'push' | 'email' };
      const pid = b.person ?? who.id;
      const p = db.prepare('SELECT * FROM people WHERE id = ?').get(pid) as { id: string; email: string | null } | undefined;
      if (!p) throw new HttpError(404, 'no such person');
      const results: string[] = [];
      if (b.channel !== 'push') {
        if (!p.email) results.push('email: no address');
        else {
          try { await sender.mail(p.email, '[VIGIL] Test notification', 'This is a test from VIGIL.', '<p>This is a <b>test</b> from VIGIL. Email alerts work.</p>'); results.push(`email: sent to ${p.email}`); }
          catch (e) { results.push('email: ' + (e instanceof Error ? e.message : String(e))); }
        }
      }
      if (b.channel !== 'email') {
        const subs = db.prepare('SELECT * FROM push_subs WHERE person_id = ?').all(pid) as { id: number; endpoint: string; p256dh: string; auth: string }[];
        if (!subs.length) results.push('push: no phone registered yet');
        for (const sub of subs) {
          const r = await sender.push(sub, { title: 'VIGIL test', body: 'Push notifications work on this phone.', url: '/tech', tag: 'test' });
          if (r === 'gone') db.prepare('DELETE FROM push_subs WHERE id = ?').run(sub.id);
          results.push(`push: ${r}`);
        }
      }
      return [200, { results }];
    }
    if (m === 'GET' && path === '/api/push/vapid') return [200, { publicKey: vapid(db).publicKey }];
    if (m === 'POST' && path === '/api/push/subscribe') {
      if (who.id === 'admin') throw new HttpError(400, 'sign in to the technician app with a personal token to receive push');
      const b = (await body(req)) as { endpoint?: string; keys?: { p256dh?: string; auth?: string }; device?: string };
      if (!b.endpoint?.startsWith('https://') || !b.keys?.p256dh || !b.keys?.auth) throw new HttpError(400, 'invalid subscription');
      db.prepare(`INSERT INTO push_subs(person_id, endpoint, p256dh, auth, device, created_at) VALUES (?,?,?,?,?,?)
        ON CONFLICT(endpoint) DO UPDATE SET person_id = excluded.person_id, p256dh = excluded.p256dh, auth = excluded.auth`)
        .run(who.id, b.endpoint, b.keys.p256dh, b.keys.auth, b.device ?? '', now());
      audit(db, who.id, 'push.subscribe', { device: b.device });
      return [201, { ok: true }];
    }
    if (m === 'POST' && path === '/api/push/unsubscribe') {
      const b = (await body(req)) as { endpoint?: string };
      db.prepare('DELETE FROM push_subs WHERE endpoint = ? AND person_id = ?').run(b.endpoint ?? '', who.id);
      return [200, { ok: true }];
    }
    if (m === 'GET' && path === '/api/notifications') {
      const alert = url.searchParams.get('alert');
      const rows = alert
        ? db.prepare('SELECT n.*, p.name person FROM alert_notifications n LEFT JOIN people p ON p.id = n.person_id WHERE alert_id = ? ORDER BY n.id').all(Number(alert))
        : db.prepare('SELECT n.*, p.name person FROM alert_notifications n LEFT JOIN people p ON p.id = n.person_id ORDER BY n.id DESC LIMIT 200').all();
      return [200, rows];
    }
    if (m === 'GET' && path === '/api/stats') {
      const since = new Date(Date.now() - 24 * 3600_000).toISOString();
      const opened = db.prepare('SELECT opened_at, severity FROM alerts WHERE opened_at > ?').all(since) as { opened_at: string; severity: string }[];
      const hours = Array.from({ length: 24 }, () => ({ critical: 0, warning: 0, info: 0 }));
      for (const a of opened) {
        const h = 23 - Math.floor((Date.now() - Date.parse(a.opened_at)) / 3600_000);
        if (h >= 0 && h < 24) hours[h][a.severity as 'critical'] = (hours[h][a.severity as 'critical'] ?? 0) + 1;
      }
      const classes = db.prepare(`SELECT COALESCE(class, 'Other') class, COUNT(*) total, SUM(online = 1) online, SUM(online = 0) offline FROM devices GROUP BY 1 ORDER BY 2 DESC`).all();
      const rooms = db.prepare(`SELECT COALESCE(room, 'Unassigned') room, COUNT(*) total, SUM(online = 1) online, SUM(online = 0) offline FROM devices GROUP BY 1 ORDER BY 1`).all();
      const mtta = db.prepare(`SELECT AVG((julianday(acked_at) - julianday(opened_at)) * 1440) m FROM alerts WHERE acked_at IS NOT NULL AND opened_at > ?`).get(new Date(Date.now() - 30 * 86400_000).toISOString()) as { m: number | null };
      const mttr = db.prepare(`SELECT AVG((julianday(resolved_at) - julianday(opened_at)) * 1440) m FROM alerts WHERE resolved_at IS NOT NULL AND opened_at > ?`).get(new Date(Date.now() - 30 * 86400_000).toISOString()) as { m: number | null };
      const notif = db.prepare(`SELECT channel, status, COUNT(*) n FROM alert_notifications WHERE time > ? GROUP BY 1, 2`).all(since);
      const discovered = (db.prepare('SELECT COUNT(*) n FROM discovered').get() as { n: number }).n;
      return [200, { hours, classes, rooms, mttaMin: mtta.m, mttrMin: mttr.m, notifications24h: notif, discovered }];
    }
    if (m === 'GET' && path === '/api/audit') {
      if (!MANAGERS.has(who.role)) throw new HttpError(403, 'needs a supervisor, manager or admin');
      return [200, db.prepare('SELECT * FROM audit ORDER BY id DESC LIMIT 200').all()];
    }
    return undefined;
  }

  async function takeCommands(edge: string, waitMs: number): Promise<unknown[]> {
    const deadline = Date.now() + waitMs;
    for (;;) {
      const rows = db.prepare(`SELECT id, device, action, args FROM commands WHERE edge_id = ? AND status = 'queued' ORDER BY id LIMIT 20`)
        .all(edge) as { id: number; device: string; action: string; args: string }[];
      if (rows.length || Date.now() >= deadline) {
        const mark = db.prepare(`UPDATE commands SET status = 'sent', updated_at = ? WHERE id = ?`);
        for (const r of rows) mark.run(now(), r.id);
        return rows.map((r) => ({ ...r, args: JSON.parse(r.args) }));
      }
      await new Promise((ok) => setTimeout(ok, 300));
    }
  }

  const hub = attachAgents(server, db, s, { heartbeat: opts.agentHeartbeat });
  return { server, db, stop: () => { clearInterval(timer); clearInterval(escTimer); hub.stop(); server.close(); db.close(); } };
}

const escHtml = (v: string) => v.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!));

function bearer(req: IncomingMessage): string | undefined {
  const h = req.headers.authorization;
  return h?.startsWith('Bearer ') ? h.slice(7) : undefined;
}

async function body(req: IncomingMessage): Promise<unknown> {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const c of req) {
    size += (c as Buffer).length;
    if (size > MAX_BODY) throw new HttpError(413, 'body too large');
    chunks.push(c as Buffer);
  }
  try { return JSON.parse(Buffer.concat(chunks).toString('utf8') || '{}'); }
  catch { throw new HttpError(400, 'invalid JSON'); }
}

function send(res: ServerResponse, status: number, v: unknown): void {
  if (res.headersSent) return;
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(v));
}
