// Direct cloud connection for controller agents (VCP v1 over WebSocket).
//
// A processor that is not on the same network as a VIGIL edge connects straight to the
// platform at  wss://<platform>/v1/agent . The messages are the VCP v1 messages
// (contracts/controller-protocol.md), one JSON object per WebSocket text message:
//
//   platform -> agent  {"t":"challenge","nonce":"<hex>","v":1}
//   agent -> platform  {"t":"hello","agent":"<id>","mac":"<hex HMAC-SHA256(secret, nonce)>",...}
//   platform -> agent  {"t":"welcome","session":"…","hb":30,"lastSeq":<n>}
//
// Each enrolled agent is stored in cloud_agents and has a stand-in edge row (kind 'agent',
// id "cloud-<agent>") so its devices, alerts and commands use the same tables and screens
// as devices reported by an edge. Only TLS (wss) reaches the platform from the internet:
// the lab tunnel and production load balancers terminate HTTPS in front of it.
import { createHash, createHmac, randomBytes, timingSafeEqual } from 'node:crypto';
import type { IncomingMessage, Server } from 'node:http';
import type { Duplex } from 'node:stream';
import { type DB, now } from './db.ts';
import { ingest } from './ingest.ts';
import type { IncomingRecord, Settings } from './alerts.ts';
import type { Found } from './classify.ts';

export const AGENT_PATH = '/v1/agent';
const MAX_MSG = 64 * 1024;
const GUID = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';

export const agentEdgeId = (agent: string): string => `cloud-${agent}`;

export function newAgentSecret(): string {
  return randomBytes(24).toString('base64url');
}

export function enrolAgent(db: DB, id: string, site: string): string {
  if (!/^[a-z0-9][a-z0-9._-]{1,47}$/.test(id)) throw new Error('agent id: 2-48 characters, lower-case letters, digits, dot, dash or underscore');
  if (!db.prepare('SELECT 1 FROM sites WHERE id = ?').get(site)) throw new Error(`no such site: ${site}`);
  if (db.prepare('SELECT 1 FROM cloud_agents WHERE id = ?').get(id)) throw new Error(`agent ${id} already exists`);
  if (db.prepare('SELECT 1 FROM edges WHERE id = ?').get(agentEdgeId(id))) throw new Error(`id ${agentEdgeId(id)} is already used by an edge`);
  const secret = newAgentSecret();
  const t = now();
  db.exec('BEGIN');
  try {
    db.prepare('INSERT INTO cloud_agents(id, site_id, secret, last_seq, created_at) VALUES (?,?,?,0,?)').run(id, site, secret, t);
    // token_hash 'agent' can never match a SHA-256 token hash, so nobody can sign in as this edge.
    db.prepare(`INSERT INTO edges(id, site_id, token_hash, created_at, kind, info) VALUES (?,?,'agent',?,'agent',?)`)
      .run(agentEdgeId(id), site, t, JSON.stringify({ direct: true, agent: id }));
    db.exec('COMMIT');
  } catch (e) { db.exec('ROLLBACK'); throw e; }
  return secret;
}

export function rotateAgentSecret(db: DB, id: string): string {
  const secret = newAgentSecret();
  const r = db.prepare('UPDATE cloud_agents SET secret = ? WHERE id = ?').run(secret, id);
  if (!r.changes) throw new Error(`no such agent: ${id}`);
  return secret;
}

export function removeAgent(db: DB, id: string): void {
  const edge = agentEdgeId(id);
  db.exec('BEGIN');
  try {
    for (const t of ['devices', 'controllers', 'commands', 'discovered']) db.prepare(`DELETE FROM ${t} WHERE edge_id = ?`).run(edge);
    db.prepare(`UPDATE alerts SET status = 'resolved', resolved_at = ?, updated_at = ? WHERE edge_id = ? AND status != 'resolved'`).run(now(), now(), edge);
    db.prepare('DELETE FROM edges WHERE id = ?').run(edge);
    db.prepare('DELETE FROM cloud_agents WHERE id = ?').run(id);
    db.exec('COMMIT');
  } catch (e) { db.exec('ROLLBACK'); throw e; }
}

interface Session {
  agent: string; edge: { id: string; site_id: string }; sock: Duplex;
  lastSeq: number; idle?: NodeJS.Timeout; sent: Map<string, number>;
}

export interface AgentHub { stop(): void; connected(): string[] }

export function attachAgents(server: Server, db: DB, s: Settings, opts: { heartbeat?: number } = {}): AgentHub {
  const hb = opts.heartbeat ?? 30;
  const sessions = new Map<string, Session>();
  const failures = new Map<string, number[]>();

  server.on('upgrade', (req: IncomingMessage, sock: Duplex) => {
    const path = new URL(req.url ?? '/', 'http://local').pathname;
    const key = req.headers['sec-websocket-key'];
    if (path !== AGENT_PATH || String(req.headers.upgrade).toLowerCase() !== 'websocket' || typeof key !== 'string') {
      sock.end('HTTP/1.1 404 Not Found\r\nconnection: close\r\ncontent-length: 0\r\n\r\n');
      return;
    }
    const ip = String(req.headers['cf-connecting-ip'] ?? req.headers['x-forwarded-for'] ?? req.socket.remoteAddress ?? '').split(',')[0].trim();
    const recent = (failures.get(ip) ?? []).filter((t) => t > Date.now() - 15 * 60_000);
    if (recent.length >= 10) {
      sock.end('HTTP/1.1 429 Too Many Requests\r\nconnection: close\r\ncontent-length: 0\r\n\r\n');
      return;
    }
    const accept = createHash('sha1').update(key + GUID).digest('base64');
    sock.write(`HTTP/1.1 101 Switching Protocols\r\nupgrade: websocket\r\nconnection: Upgrade\r\nsec-websocket-accept: ${accept}\r\n\r\n`);
    if (sock instanceof Object && 'setNoDelay' in sock) (sock as unknown as { setNoDelay(v: boolean): void }).setNoDelay(true);
    run(sock, ip);
  });

  function run(sock: Duplex, ip: string): void {
    const nonce = randomBytes(16).toString('hex');
    let session: Session | undefined;
    let closed = false;
    const helloTimer = setTimeout(() => close(1008), 15_000);
    const reader = frameReader(sock, (text) => {
      for (const line of text.split('\n')) {
        if (!line.trim()) continue;
        let m: Record<string, unknown>;
        try { m = JSON.parse(line); } catch { return close(1007); }
        if (!session) hello(m);
        else onMessage(session, m);
      }
    }, () => close(1000));

    function close(code: number): void {
      if (closed) return;
      closed = true;
      clearTimeout(helloTimer);
      reader.stop();
      try { sock.write(frame(0x8, Buffer.from([code >> 8, code & 255]))); } catch { /* gone */ }
      sock.end();
      setTimeout(() => sock.destroy(), 1000).unref();
      if (session) {
        clearTimeout(session.idle);
        if (sessions.get(session.agent) === session) {
          sessions.delete(session.agent);
          record(session, { kind: 'event', source: `controller:${session.agent}`, severity: 'warning', code: 'agent.disconnected', message: 'controller agent connection to the cloud lost' });
          for (const id of session.sent.values()) {
            db.prepare(`UPDATE commands SET status = 'failed', result = 'controller disconnected', updated_at = ? WHERE id = ? AND status = 'sent'`).run(now(), id);
          }
        }
      }
    }
    sock.on('close', () => close(1006));
    sock.on('error', () => close(1006));

    sendJSON(sock, { t: 'challenge', nonce, v: 1 });

    function hello(m: Record<string, unknown>): void {
      const id = String(m.agent ?? '');
      const row = m.t === 'hello' ? db.prepare('SELECT * FROM cloud_agents WHERE id = ?').get(id) as { id: string; site_id: string; secret: string; last_seq: number } | undefined : undefined;
      const want = row ? createHmac('sha256', row.secret).update(nonce).digest('hex') : '';
      const got = String(m.mac ?? '');
      if (!row || got.length !== want.length || !timingSafeEqual(Buffer.from(got), Buffer.from(want))) {
        failures.set(ip, [...(failures.get(ip) ?? []).filter((t) => t > Date.now() - 15 * 60_000), Date.now()]);
        sendJSON(sock, { t: 'error', code: 'auth' });
        if (row) {
          ingestSafe({ id: agentEdgeId(id), site_id: row.site_id }, [{ kind: 'event', source: `controller:${id}`, severity: 'warning', code: 'agent.auth_failed', message: `controller agent failed authentication from ${ip}` }]);
        }
        return close(1008);
      }
      clearTimeout(helloTimer);
      const old = sessions.get(id);
      session = { agent: id, edge: { id: agentEdgeId(id), site_id: row.site_id }, sock, lastSeq: row.last_seq, sent: new Map() };
      sessions.set(id, session);
      if (old) old.sock.destroy(); // a newer session replaces the old one
      const info = { direct: true, agent: id, platform: m.platform, model: m.model, firmware: m.fw, agentVersion: m.agentVersion, ip };
      db.prepare('UPDATE edges SET info = ?, version = ? WHERE id = ?').run(JSON.stringify(info), String(m.agentVersion ?? ''), session.edge.id);
      sendJSON(sock, { t: 'welcome', session: nonce.slice(0, 12), hb, lastSeq: row.last_seq });
      record(session, { kind: 'event', source: `controller:${id}`, severity: 'info', code: 'agent.connected', message: `${m.platform ?? ''} ${m.model ?? ''} connected to the cloud (agent ${m.agentVersion ?? '?'})`.trim() });
      bump(session);
    }

    function bump(sess: Session): void {
      clearTimeout(sess.idle);
      sess.idle = setTimeout(() => close(1001), hb * 3 * 1000);
    }

    function onMessage(sess: Session, m: Record<string, unknown>): void {
      bump(sess);
      const seq = Number(m.seq ?? 0);
      if (seq > 0 && seq <= sess.lastSeq) return; // already stored before a reconnect
      if (seq > sess.lastSeq) sess.lastSeq = seq;
      const src = `controller:${sess.agent}`;
      const time = typeof m.ts === 'number' && m.ts > 0 ? new Date(m.ts).toISOString() : now();
      const replay = m.replay === true || undefined;
      switch (m.t) {
        case 'hb':
          record(sess, { kind: 'health', source: src, data: m.health ?? {}, time, replay });
          sendJSON(sess.sock, { t: 'ackseq', seq: sess.lastSeq });
          break;
        case 'devices':
          record(sess, { kind: 'devices', source: src, data: Array.isArray(m.list) ? m.list : [], time, replay });
          break;
        case 'state':
          record(sess, { kind: 'state', source: src, device: `${sess.agent}/${m.dev}`, points: (m.dp ?? {}) as Record<string, unknown>, time, replay });
          break;
        case 'event': {
          const sev = ['info', 'warning', 'critical'].includes(String(m.sev)) ? String(m.sev) : 'info';
          record(sess, { kind: 'event', source: src, device: `${sess.agent}/${m.dev}`, severity: sev, code: String(m.code ?? 'agent.event'), message: String(m.msg ?? ''), time, replay });
          break;
        }
        case 'ack': {
          const id = sess.sent.get(String(m.id));
          sess.sent.delete(String(m.id));
          if (id !== undefined) {
            db.prepare(`UPDATE commands SET status = ?, result = ?, updated_at = ? WHERE id = ?`).run(m.ok === true ? 'ok' : 'failed', String(m.msg ?? ''), now(), id);
          }
          break;
        }
        case 'discovery': {
          // A network scan made by the processor: identify each address with the device database.
          const list = (Array.isArray(m.list) ? m.list : []) as Found[];
          const found = list.filter((f) => f && typeof f.ip === 'string').slice(0, 1024)
            .map((f) => ({ ...f, sources: [`${sess.agent} scan`], seenAt: time })); // identified by ingest
          record(sess, { kind: 'discovery', source: src, data: found, time });
          record(sess, { kind: 'event', source: src, severity: 'info', code: 'discovery.completed',
            message: `${sess.agent} scanned ${String(m.scope ?? 'its network')}: ${found.length} devices found`, time });
          break;
        }
        case 'pong':
          break;
      }
      if (seq > 0) db.prepare('UPDATE cloud_agents SET last_seq = MAX(last_seq, ?) WHERE id = ?').run(seq, sess.agent);
    }
  }

  function record(sess: Session, r: IncomingRecord): void {
    ingestSafe(sess.edge, [r]);
  }

  function ingestSafe(edge: { id: string; site_id: string }, records: IncomingRecord[]): void {
    try { ingest(db, s, edge, { edge: edge.id, records }); } catch (e) { console.error('agent ingest:', e); }
  }

  // Commands queued from the dashboard for a direct agent go out over its WebSocket.
  const cmdTimer = setInterval(() => {
    for (const sess of sessions.values()) {
      const rows = db.prepare(`SELECT id, device, action, args FROM commands WHERE edge_id = ? AND status = 'queued' ORDER BY id LIMIT 20`)
        .all(sess.edge.id) as { id: number; device: string; action: string; args: string }[];
      for (const r of rows) {
        const dev = r.device.startsWith(sess.agent + '/') ? r.device.slice(sess.agent.length + 1) : r.device;
        const key = `p${r.id}`;
        sess.sent.set(key, r.id);
        db.prepare(`UPDATE commands SET status = 'sent', updated_at = ? WHERE id = ?`).run(now(), r.id);
        sendJSON(sess.sock, { t: 'cmd', id: key, dev, action: r.action, args: JSON.parse(r.args || '{}') });
      }
    }
  }, 500);
  // Keeps proxies and tunnels from closing a quiet connection.
  const pingTimer = setInterval(() => { for (const sess of sessions.values()) safeWrite(sess.sock, frame(0x9, Buffer.alloc(0))); }, 25_000);

  return {
    stop() {
      clearInterval(cmdTimer); clearInterval(pingTimer);
      for (const sess of sessions.values()) sess.sock.destroy();
      sessions.clear();
    },
    connected: () => [...sessions.keys()],
  };
}

// ---------- minimal WebSocket framing (RFC 6455), server side ----------

function sendJSON(sock: Duplex, v: unknown): void {
  safeWrite(sock, frame(0x1, Buffer.from(JSON.stringify(v), 'utf8')));
}

function safeWrite(sock: Duplex, b: Buffer): void {
  if (!sock.destroyed && sock.writable) sock.write(b);
}

export function frame(op: number, payload: Buffer): Buffer {
  const n = payload.length;
  const head = n < 126 ? Buffer.from([0x80 | op, n])
    : n < 65536 ? Buffer.from([0x80 | op, 126, n >> 8, n & 255])
    : (() => { const h = Buffer.alloc(10); h[0] = 0x80 | op; h[1] = 127; h.writeBigUInt64BE(BigInt(n), 2); return h; })();
  return Buffer.concat([head, payload]);
}

function frameReader(sock: Duplex, onText: (t: string) => void, onClose: () => void): { stop(): void } {
  let buf = Buffer.alloc(0);
  let parts: Buffer[] = [];
  let partLen = 0;
  let stopped = false;
  const onData = (chunk: Buffer) => {
    if (stopped) return;
    buf = Buffer.concat([buf, chunk]);
    for (;;) {
      if (stopped || buf.length < 2) return;
      const fin = (buf[0] & 0x80) !== 0, op = buf[0] & 0x0f, masked = (buf[1] & 0x80) !== 0;
      let len = buf[1] & 0x7f, off = 2;
      if (len === 126) { if (buf.length < 4) return; len = buf.readUInt16BE(2); off = 4; }
      else if (len === 127) { if (buf.length < 10) return; const big = buf.readBigUInt64BE(2); if (big > BigInt(MAX_MSG)) return fail(); len = Number(big); off = 10; }
      if (!masked || len > MAX_MSG) return fail(); // clients must mask (RFC 6455 5.1)
      if (buf.length < off + 4 + len) return;
      const mask = buf.subarray(off, off + 4);
      const data = Buffer.from(buf.subarray(off + 4, off + 4 + len));
      for (let i = 0; i < data.length; i++) data[i] ^= mask[i & 3];
      buf = buf.subarray(off + 4 + len);
      if (op === 0x8) { stopped = true; return onClose(); }
      if (op === 0x9) { safeWrite(sock, frame(0xA, data)); continue; }
      if (op === 0xA) continue;
      if (op === 0x1 || op === 0x2 || op === 0x0) {
        parts.push(data); partLen += data.length;
        if (partLen > MAX_MSG) return fail();
        if (fin) { const text = Buffer.concat(parts).toString('utf8'); parts = []; partLen = 0; onText(text); }
        continue;
      }
      return fail();
    }
  };
  const fail = () => { stopped = true; onClose(); };
  sock.on('data', onData);
  return { stop() { stopped = true; sock.off('data', onData); } };
}
