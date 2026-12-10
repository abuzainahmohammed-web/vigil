// Alert engine v0.1: turns incoming records into open/resolved alerts, and
// computes the system status header (spec: "Live stream monitoring and the status header").
import { type DB, now } from './db.ts';

export type Severity = 'info' | 'warning' | 'critical';

export interface Settings {
  lightSourceWarnHours: number;     // warn when a projector/LED light source passes this
  edgeSilentMinutes: number;        // edge counts as lost after this long with no data
  offlineCriticalMinutes: number;   // device offline alert escalates to critical after this
}

export const defaultSettings: Settings = {
  lightSourceWarnHours: 18000,
  edgeSilentMinutes: 5,
  offlineCriticalMinutes: 15,
};

interface AlertInput {
  edge: string; site: string; device?: string; code: string; severity: Severity; message: string;
}

const rank: Record<string, number> = { info: 1, warning: 2, critical: 3 };

export function openAlert(db: DB, a: AlertInput): void {
  const key = `${a.edge}|${a.device ?? ''}|${a.code}`;
  const existing = db.prepare(`SELECT id, severity FROM alerts WHERE key = ? AND status != 'resolved'`).get(key) as
    { id: number; severity: string } | undefined;
  const t = now();
  if (existing) {
    const sev = rank[a.severity] > rank[existing.severity] ? a.severity : existing.severity;
    db.prepare('UPDATE alerts SET count = count + 1, updated_at = ?, message = ?, severity = ? WHERE id = ?')
      .run(t, a.message, sev, existing.id);
    return;
  }
  db.prepare(`INSERT INTO alerts(key, edge_id, site_id, device, code, severity, message, opened_at, updated_at)
              VALUES (?,?,?,?,?,?,?,?,?)`)
    .run(key, a.edge, a.site, a.device ?? null, a.code, a.severity, a.message, t, t);
}

export function resolveAlert(db: DB, edge: string, device: string | undefined, code: string): void {
  const key = `${edge}|${device ?? ''}|${code}`;
  db.prepare(`UPDATE alerts SET status = 'resolved', resolved_at = ?, updated_at = ? WHERE key = ? AND status != 'resolved'`)
    .run(now(), now(), key);
}

export interface IncomingRecord {
  kind: string; source?: string; device?: string; points?: Record<string, unknown>;
  severity?: string; code?: string; message?: string; data?: unknown; time?: string; replay?: boolean;
}

// Rules applied to every record as it arrives.
export function applyRules(db: DB, s: Settings, edge: string, site: string, deviceId: string | undefined, r: IncomingRecord): void {
  if (r.kind === 'state' && r.points && deviceId) {
    const p = r.points;
    if (p.online === false) {
      openAlert(db, { edge, site, device: deviceId, code: 'device.offline', severity: 'warning', message: 'Device is not responding' });
    } else if (p.online === true) {
      resolveAlert(db, edge, deviceId, 'device.offline');
    }
    if (typeof p.lightSourceHours === 'number') {
      if (p.lightSourceHours >= s.lightSourceWarnHours) {
        openAlert(db, { edge, site, device: deviceId, code: 'lightsource.hours', severity: 'warning',
          message: `Light source at ${p.lightSourceHours} h (threshold ${s.lightSourceWarnHours} h): plan service` });
      } else {
        resolveAlert(db, edge, deviceId, 'lightsource.hours');
      }
    }
    if (p.streamState === 'down') {
      openAlert(db, { edge, site, device: deviceId, code: 'stream.down', severity: 'critical', message: 'Stream is down' });
    } else if (p.streamState === 'degraded') {
      openAlert(db, { edge, site, device: deviceId, code: 'stream.degraded', severity: 'warning', message: 'Stream is degraded' });
    } else if (p.streamState === 'live' || p.streamState === 'idle') {
      resolveAlert(db, edge, deviceId, 'stream.down');
      resolveAlert(db, edge, deviceId, 'stream.degraded');
    }
  }

  if (r.kind === 'event' && r.code) {
    const agent = r.source?.startsWith('controller:') ? r.source.slice('controller:'.length) : undefined;
    if (r.code === 'agent.disconnected' && agent) {
      openAlert(db, { edge, site, device: `${edge}:${agent}`, code: 'agent.disconnected', severity: 'warning',
        message: 'Control processor agent disconnected' });
    } else if (r.code === 'agent.connected' && agent) {
      resolveAlert(db, edge, `${edge}:${agent}`, 'agent.disconnected');
    } else if (r.code === 'device.offline') {
      // already covered by the state rule
    } else if (r.severity === 'warning' || r.severity === 'critical') {
      openAlert(db, { edge, site, device: deviceId, code: r.code, severity: r.severity, message: r.message ?? r.code });
    }
  }
}

// Time-based rules, run every 30 s: silent edges, long outages.
export function evaluate(db: DB, s: Settings): void {
  const silentBefore = new Date(Date.now() - s.edgeSilentMinutes * 60_000).toISOString();
  const silent = db.prepare('SELECT id, site_id, last_seen, kind FROM edges WHERE last_seen IS NOT NULL AND last_seen < ?')
    .all(silentBefore) as { id: string; site_id: string; last_seen: string; kind: string }[];
  for (const e of silent) {
    openAlert(db, { edge: e.id, site: e.site_id, device: e.id, code: 'edge.silent', severity: 'critical',
      message: e.kind === 'agent'
        ? `No data from control processor ${e.id.replace(/^cloud-/, '')} since ${e.last_seen}: it is offline or cannot reach the cloud`
        : `No data from edge since ${e.last_seen}: site may be offline (edge keeps monitoring and will catch up)` });
  }
  const escalateBefore = new Date(Date.now() - s.offlineCriticalMinutes * 60_000).toISOString();
  db.prepare(`UPDATE alerts SET severity = 'critical', updated_at = ?
              WHERE code = 'device.offline' AND status != 'resolved' AND severity = 'warning' AND opened_at < ?`)
    .run(now(), escalateBefore);
  db.prepare(`UPDATE commands SET status = 'expired', updated_at = ? WHERE status IN ('queued','sent') AND created_at < ?`)
    .run(now(), new Date(Date.now() - 10 * 60_000).toISOString());
}

export interface HeaderStatus {
  level: 'green' | 'blue' | 'amber' | 'red' | 'flashing-red';
  label: string; critical: number; warning: number; info: number; acknowledged: number;
}

// Highest open severity sets the colour; critical on a control-room or sovereign site flashes.
export function headerStatus(db: DB, siteId?: string): HeaderStatus {
  const where = siteId ? `AND a.site_id = ?` : '';
  const args = siteId ? [siteId] : [];
  const rows = db.prepare(`SELECT a.severity, a.status, s.kind FROM alerts a JOIN sites s ON s.id = a.site_id
                           WHERE a.status != 'resolved' ${where}`).all(...args) as
    { severity: string; status: string; kind: string }[];
  const count = (sev: string) => rows.filter((r) => r.severity === sev).length;
  const critical = count('critical'), warning = count('warning'), info = count('info');
  const acknowledged = rows.filter((r) => r.status === 'acknowledged').length;
  const flashing = rows.some((r) => r.severity === 'critical' && r.status === 'open' && (r.kind === 'control-room' || r.kind === 'sovereign'));
  let level: HeaderStatus['level'] = 'green', label = 'All clear';
  if (info) { level = 'blue'; label = 'Info only'; }
  if (warning) { level = 'amber'; label = 'Attention'; }
  if (critical) { level = 'red'; label = 'Critical'; }
  if (flashing) { level = 'flashing-red'; label = 'Critical on a control room'; }
  return { level, label, critical, warning, info, acknowledged };
}
