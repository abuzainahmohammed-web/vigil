// VIGIL platform v0.1: HTTP server for edges (/v1/...) and for the web app (/api/...).
import { createServer, type IncomingMessage, type ServerResponse, type Server } from 'node:http';
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { type DB, openDB, now, audit } from './db.ts';
import { defaultSettings, evaluate, headerStatus, type Settings } from './alerts.ts';
import { ingest, type Batch } from './ingest.ts';

export interface Options { dbPath: string; adminToken: string; settings?: Partial<Settings> }

export const hashToken = (t: string): string => createHash('sha256').update(t).digest('hex');
export const newToken = (): string => randomBytes(24).toString('base64url');

const INDEX = fileURLToPath(new URL('../web/index.html', import.meta.url));
const MAX_BODY = 8 * 1024 * 1024;

class HttpError extends Error {
  status: number;
  constructor(status: number, message: string) { super(message); this.status = status; }
}

export function startPlatform(opts: Options): { server: Server; db: DB; stop: () => void } {
  const db = openDB(opts.dbPath);
  const s: Settings = { ...defaultSettings, ...opts.settings };
  const timer = setInterval(() => { try { evaluate(db, s); } catch (e) { console.error('evaluate:', e); } }, 30_000);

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

    if (m === 'GET' && (path === '/' || path === '/index.html')) {
      res.writeHead(200, { 'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-store' });
      res.end(readFileSync(INDEX));
      return;
    }
    if (m === 'GET' && path === '/healthz') return send(res, 200, { ok: true, time: now() });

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
      const actor = adminAuth(req);
      if (m === 'GET' && path === '/api/status') {
        const site = url.searchParams.get('site') ?? undefined;
        const devices = db.prepare(`SELECT COUNT(*) total, SUM(online = 1) online FROM devices`).get() as { total: number; online: number };
        const edges = db.prepare(`SELECT COUNT(*) total, SUM(last_seen > ?) live FROM edges`)
          .get(new Date(Date.now() - s.edgeSilentMinutes * 60_000).toISOString()) as { total: number; live: number };
        return send(res, 200, { header: headerStatus(db, site), devices, edges, time: now() });
      }
      if (m === 'GET' && path === '/api/sites') return send(res, 200, db.prepare('SELECT * FROM sites ORDER BY name').all());
      if (m === 'POST' && path === '/api/sites') {
        const b = (await body(req)) as { id?: string; name?: string; kind?: string };
        if (!b.id || !b.name) throw new HttpError(400, 'id and name are required');
        db.prepare('INSERT INTO sites(id, name, kind, created_at) VALUES (?,?,?,?)').run(b.id, b.name, b.kind ?? 'corporate', now());
        audit(db, actor, 'site.create', b);
        return send(res, 201, { id: b.id });
      }
      if (m === 'GET' && path === '/api/edges') {
        return send(res, 200, db.prepare('SELECT id, site_id, last_seen, version, created_at FROM edges ORDER BY id').all());
      }
      if (m === 'POST' && path === '/api/edges') {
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
        const rows = db.prepare(`SELECT d.edge_id, d.ip, d.body, d.first_seen, d.last_seen,
            (SELECT COUNT(*) FROM devices v WHERE v.edge_id = d.edge_id AND v.device_ref = 'disc-' || replace(d.ip, '.', '-')) AS adopted
          FROM discovered d ORDER BY d.edge_id, d.last_seen DESC`).all() as Record<string, unknown>[];
        return send(res, 200, rows.map((r) => ({ ...JSON.parse(String(r.body)), edge: r.edge_id, firstSeen: r.first_seen, lastSeen: r.last_seen, adopted: Number(r.adopted) > 0 })));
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
          db.prepare(`UPDATE alerts SET status = 'acknowledged', acked_by = ?, updated_at = ? WHERE id = ? AND status = 'open'`).run(actor, now(), Number(al[1]));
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

  function adminAuth(req: IncomingMessage): string {
    const tok = bearer(req);
    const a = Buffer.from(hashToken(tok ?? '')), b = Buffer.from(hashToken(opts.adminToken));
    if (!tok || !timingSafeEqual(a, b)) throw new HttpError(401, 'admin token required');
    return 'admin';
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

  return { server, db, stop: () => { clearInterval(timer); server.close(); db.close(); } };
}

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
