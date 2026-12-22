// Ingest: stores records from an edge, keeps the device registry current, and runs alert rules.
import { type DB, now } from './db.ts';
import { applyRules, resolveAlert, type IncomingRecord, type Settings } from './alerts.ts';
import { normalizeHealth } from './health.ts';
import { classify, type Found } from './classify.ts';

export interface Batch { edge: string; version?: string; records: IncomingRecord[] }

interface DeviceMeta { id: string; name?: string; room?: string; class?: string; vendor?: string; model?: string; host?: string; port?: string; driver?: string; type?: string; mac?: string }

export function ingest(db: DB, s: Settings, edge: { id: string; site_id: string }, batch: Batch): number {
  const t = now();
  db.exec('BEGIN');
  try {
    db.prepare('UPDATE edges SET last_seen = ?, version = COALESCE(?, version) WHERE id = ?').run(t, batch.version ?? null, edge.id);
    resolveAlert(db, edge.id, edge.id, 'edge.silent');

    const insertRecord = db.prepare('INSERT INTO records(edge_id, kind, device, body, time) VALUES (?,?,?,?,?)');
    for (const r of batch.records) {
      const time = r.time ?? t;
      const deviceId = r.device ? `${edge.id}:${r.device}` : undefined;
      insertRecord.run(edge.id, r.kind, deviceId ?? null, JSON.stringify(r), time);

      switch (r.kind) {
        case 'state':
          if (deviceId && r.device) upsertState(db, edge.id, deviceId, r.device, r.source ?? 'driver', r.points ?? {}, time);
          break;
        case 'devices':
          upsertMeta(db, edge.id, r.source ?? 'driver', (r.data as DeviceMeta[]) ?? []);
          break;
        case 'discovery': {
          // The cloud identifies every result itself, with the latest device database.
          const agent = !!r.source?.startsWith('controller:');
          const list = Array.isArray(r.data) ? (r.data as Found[]) : [];
          const up = db.prepare(`INSERT INTO discovered(edge_id, ip, body, first_seen, last_seen) VALUES (?,?,?,?,?)
            ON CONFLICT(edge_id, ip) DO UPDATE SET body = excluded.body, last_seen = excluded.last_seen`);
          for (const f of list.slice(0, 2048)) {
            if (!f || typeof f.ip !== 'string') continue;
            up.run(edge.id, f.ip, JSON.stringify(classify({ ...f, seenAt: f.seenAt ?? time }, { agent })), time, time);
          }
          break;
        }
        case 'health':
          if (r.source === 'edge') {
            db.prepare('UPDATE edges SET info = ? WHERE id = ?').run(JSON.stringify(r.data ?? {}), edge.id);
          }
          if (r.source?.startsWith('controller:')) {
            const agent = r.source.slice('controller:'.length);
            upsertController(db, edge.id, agent, { health: normalizeHealth(r.data as Record<string, unknown>), connected: 1, lastSeen: time });
          }
          break;
        case 'event':
          if ((r.source === 'edge' || r.source?.startsWith('controller:')) && r.code === 'device.removed' && deviceId) {
            db.prepare('DELETE FROM devices WHERE id = ?').run(deviceId);
            db.prepare(`UPDATE alerts SET status = 'resolved', resolved_at = ?, updated_at = ? WHERE device = ? AND status != 'resolved'`).run(time, time, deviceId);
            db.prepare('DELETE FROM records WHERE device = ? AND kind != ?').run(deviceId, 'event');
          }
          if (r.source?.startsWith('controller:')) {
            const agent = r.source.slice('controller:'.length);
            if (r.code === 'agent.connected') upsertController(db, edge.id, agent, { connected: 1, lastSeen: time });
            if (r.code === 'agent.disconnected') {
              upsertController(db, edge.id, agent, { connected: 0, lastSeen: time });
              // Without the agent, the state of its devices is unknown, not offline.
              db.prepare('UPDATE devices SET online = NULL WHERE edge_id = ? AND source = ?').run(edge.id, r.source);
            }
          }
          break;
      }
      applyRules(db, s, edge.id, edge.site_id, deviceId, r);
    }
    db.exec('COMMIT');
  } catch (e) {
    db.exec('ROLLBACK');
    throw e;
  }
  return batch.records.length;
}

function upsertState(db: DB, edge: string, id: string, ref: string, source: string, points: Record<string, unknown>, time: string): void {
  const row = db.prepare('SELECT points FROM devices WHERE id = ?').get(id) as { points: string } | undefined;
  const merged = { ...(row ? JSON.parse(row.points) : {}), ...points };
  // Devices behind a control processor count as online while its agent reports them.
  const online = typeof points.online === 'boolean' ? (points.online ? 1 : 0) : (source.startsWith('controller:') ? 1 : null);
  if (row) {
    db.prepare('UPDATE devices SET points = ?, last_seen = ?, online = COALESCE(?, online) WHERE id = ?')
      .run(JSON.stringify(merged), time, online, id);
  } else {
    db.prepare(`INSERT INTO devices(id, edge_id, device_ref, source, points, last_seen, online) VALUES (?,?,?,?,?,?,?)`)
      .run(id, edge, ref, source, JSON.stringify(merged), time, online ?? (source.startsWith('controller:') ? 1 : null));
  }
}

export function normMac(m?: string): string | null {
  const h = String(m ?? '').toUpperCase().replace(/[^0-9A-F]/g, '');
  return h.length === 12 ? h.match(/../g)!.join(':') : null;
}

function upsertMeta(db: DB, edge: string, source: string, list: DeviceMeta[]): void {
  const agent = source.startsWith('controller:') ? source.slice('controller:'.length) : undefined;
  for (const d of list) {
    if (!d?.id) continue;
    const ref = agent ? `${agent}/${d.id}` : d.id;
    const id = `${edge}:${ref}`;
    const exists = db.prepare('SELECT 1 FROM devices WHERE id = ?').get(id);
    if (exists) {
      db.prepare('UPDATE devices SET name = ?, room = ?, class = ?, vendor = ?, model = ?, host = COALESCE(?, host), driver = COALESCE(?, driver), type = COALESCE(?, type), mac = COALESCE(?, mac) WHERE id = ?')
        .run(d.name ?? null, d.room ?? null, d.class ?? null, d.vendor ?? null, d.model ?? null, d.host || d.port || null, d.driver || null, d.type || null, normMac(d.mac), id);
    } else {
      db.prepare(`INSERT INTO devices(id, edge_id, device_ref, source, name, room, class, vendor, model, host, driver, type, mac) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`)
        .run(id, edge, ref, source, d.name ?? null, d.room ?? null, d.class ?? null, d.vendor ?? null, d.model ?? null, d.host || d.port || null, d.driver || null, d.type || null, normMac(d.mac));
    }
  }
}

function upsertController(db: DB, edge: string, agent: string, v: { health?: unknown; connected?: number; lastSeen: string }): void {
  const id = `${edge}:${agent}`;
  const exists = db.prepare('SELECT 1 FROM controllers WHERE id = ?').get(id);
  if (!exists) {
    db.prepare('INSERT INTO controllers(id, edge_id, agent, connected, health, last_seen) VALUES (?,?,?,?,?,?)')
      .run(id, edge, agent, v.connected ?? 1, JSON.stringify(v.health ?? {}), v.lastSeen);
    return;
  }
  if (v.health !== undefined) db.prepare('UPDATE controllers SET health = ? WHERE id = ?').run(JSON.stringify(v.health), id);
  if (v.connected !== undefined) db.prepare('UPDATE controllers SET connected = ? WHERE id = ?').run(v.connected, id);
  db.prepare('UPDATE controllers SET last_seen = ? WHERE id = ?').run(v.lastSeen, id);
}
