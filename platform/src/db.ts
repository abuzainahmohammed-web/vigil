// Storage for the VIGIL platform v0.1: SQLite built into Node.js 22.
// Production target is PostgreSQL + TimescaleDB; this schema maps 1:1 onto it.
import { DatabaseSync } from 'node:sqlite';
import { mkdirSync } from 'node:fs';
import { dirname } from 'node:path';

export type DB = DatabaseSync;

const SCHEMA = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS sites (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT 'corporate',      -- corporate | control-room | sovereign | education | residential
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS edges (
  id TEXT PRIMARY KEY,
  site_id TEXT NOT NULL REFERENCES sites(id),
  token_hash TEXT NOT NULL,
  last_seen TEXT,
  version TEXT,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS devices (
  id TEXT PRIMARY KEY,                          -- "<edge>:<device>" or "<edge>:<agent>/<device>"
  edge_id TEXT NOT NULL REFERENCES edges(id),
  device_ref TEXT NOT NULL,                     -- id as the edge knows it
  source TEXT NOT NULL,                         -- driver | controller:<agent> | edge
  name TEXT, room TEXT, class TEXT, vendor TEXT, model TEXT,
  online INTEGER,                               -- 1 / 0 / NULL unknown
  points TEXT NOT NULL DEFAULT '{}',
  last_seen TEXT
);
CREATE INDEX IF NOT EXISTS devices_edge ON devices(edge_id);

CREATE TABLE IF NOT EXISTS controllers (
  id TEXT PRIMARY KEY,                          -- "<edge>:<agent>"
  edge_id TEXT NOT NULL REFERENCES edges(id),
  agent TEXT NOT NULL,
  connected INTEGER NOT NULL DEFAULT 0,
  health TEXT NOT NULL DEFAULT '{}',
  last_seen TEXT
);

CREATE TABLE IF NOT EXISTS records (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  edge_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  device TEXT,
  body TEXT NOT NULL,
  time TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS records_device_time ON records(device, time);

CREATE TABLE IF NOT EXISTS alerts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key TEXT NOT NULL,                            -- dedupe key: edge|device|code
  edge_id TEXT NOT NULL,
  site_id TEXT NOT NULL,
  device TEXT,
  code TEXT NOT NULL,
  severity TEXT NOT NULL,                       -- info | warning | critical
  message TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open',          -- open | acknowledged | resolved
  count INTEGER NOT NULL DEFAULT 1,
  opened_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  acked_by TEXT,
  resolved_at TEXT
);
CREATE INDEX IF NOT EXISTS alerts_key_status ON alerts(key, status);

CREATE TABLE IF NOT EXISTS commands (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  edge_id TEXT NOT NULL,
  device TEXT NOT NULL,                         -- device id as the edge knows it
  action TEXT NOT NULL,
  args TEXT NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'queued',        -- queued | sent | ok | failed | expired
  result TEXT,
  requested_by TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS commands_edge_status ON commands(edge_id, status);

CREATE TABLE IF NOT EXISTS discovered (
  edge_id TEXT NOT NULL,
  ip TEXT NOT NULL,
  body TEXT NOT NULL,                           -- the edge's Found record
  first_seen TEXT NOT NULL,
  last_seen TEXT NOT NULL,
  PRIMARY KEY (edge_id, ip)
);

CREATE TABLE IF NOT EXISTS audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  detail TEXT NOT NULL,
  time TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS people (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'technician',     -- technician | supervisor | manager | noc | admin
  department TEXT,
  email TEXT, phone TEXT,
  token_hash TEXT,
  active INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS push_subs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  person_id TEXT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
  endpoint TEXT NOT NULL UNIQUE,
  p256dh TEXT NOT NULL, auth TEXT NOT NULL,
  device TEXT, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS policies (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  severity TEXT NOT NULL DEFAULT 'critical',  -- critical | warning | any
  site_id TEXT,                                -- NULL = every site
  steps TEXT NOT NULL,                         -- [{"afterMin":0,"people":["omar"],"channels":["push","email"]}, ...]
  notify_resolved INTEGER NOT NULL DEFAULT 1,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS alert_notifications (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  alert_id INTEGER NOT NULL,
  policy_id INTEGER,
  level INTEGER NOT NULL,                      -- 0,1,2... ; -1 = resolved notice
  person_id TEXT NOT NULL,
  channel TEXT NOT NULL,
  status TEXT NOT NULL,                        -- sent | failed | skipped
  detail TEXT,
  time TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS alert_notif_alert ON alert_notifications(alert_id);
CREATE TABLE IF NOT EXISTS edge_pairings (
  code_hash TEXT PRIMARY KEY,
  site_id TEXT NOT NULL REFERENCES sites(id),
  created_by TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  used_at TEXT,
  edge_id TEXT
);
CREATE TABLE IF NOT EXISTS invites (
  code_hash TEXT PRIMARY KEY,
  person_id TEXT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
  created_by TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  used_at TEXT
);
CREATE TABLE IF NOT EXISTS sessions (
  id_hash TEXT PRIMARY KEY,                     -- hash of the bearer token
  refresh_hash TEXT NOT NULL,                   -- hash of the refresh secret kept on the device
  person_id TEXT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,                           -- app | web
  device TEXT,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,                     -- end of the PIN week (+ grace)
  refresh_until TEXT NOT NULL,                  -- renew with this week's PIN until then
  last_seen TEXT
);
CREATE INDEX IF NOT EXISTS sessions_person ON sessions(person_id);
CREATE TABLE IF NOT EXISTS weekly_pins (
  person_id TEXT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
  week INTEGER NOT NULL,
  pin_hash TEXT NOT NULL,
  sent_at TEXT NOT NULL,
  sent_to TEXT,
  PRIMARY KEY (person_id, week)
);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- Controller agents that connect straight to the cloud (no edge on their network).
-- The secret is kept because the platform must compute HMAC(secret, nonce) to check a login.
CREATE TABLE IF NOT EXISTS cloud_agents (
  id TEXT PRIMARY KEY,
  site_id TEXT NOT NULL REFERENCES sites(id),
  secret TEXT NOT NULL,
  last_seq INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
`;

export function openDB(path: string): DB {
  if (path !== ':memory:') mkdirSync(dirname(path), { recursive: true });
  const db = new DatabaseSync(path);
  db.exec(SCHEMA);
  // Column added in v0.4 (existing lab databases are migrated in place).
  const cols = (db.prepare('PRAGMA table_info(alerts)').all() as { name: string }[]).map((c) => c.name);
  if (!cols.includes('acked_at')) db.exec('ALTER TABLE alerts ADD COLUMN acked_at TEXT');
  const dcols = (db.prepare('PRAGMA table_info(devices)').all() as { name: string }[]).map((c) => c.name);
  if (!dcols.includes('host')) db.exec('ALTER TABLE devices ADD COLUMN host TEXT');
  if (!dcols.includes('driver')) db.exec('ALTER TABLE devices ADD COLUMN driver TEXT');
  if (!dcols.includes('type')) db.exec('ALTER TABLE devices ADD COLUMN type TEXT');
  if (!dcols.includes('mac')) db.exec('ALTER TABLE devices ADD COLUMN mac TEXT');
  const ecols = (db.prepare('PRAGMA table_info(edges)').all() as { name: string }[]).map((c) => c.name);
  const pcols = (db.prepare('PRAGMA table_info(people)').all() as { name: string }[]).map((c) => c.name);
  if (!pcols.includes('username')) { db.exec('ALTER TABLE people ADD COLUMN username TEXT'); db.exec('CREATE UNIQUE INDEX IF NOT EXISTS people_username ON people(username)'); }
  if (!pcols.includes('pass_hash')) db.exec('ALTER TABLE people ADD COLUMN pass_hash TEXT');
  if (!pcols.includes('must_change')) db.exec('ALTER TABLE people ADD COLUMN must_change INTEGER NOT NULL DEFAULT 0');
  if (!pcols.includes('last_login')) db.exec('ALTER TABLE people ADD COLUMN last_login TEXT');
  const polcols = (db.prepare('PRAGMA table_info(policies)').all() as { name: string }[]).map((c) => c.name);
  if (!polcols.includes('rooms')) db.exec(`ALTER TABLE policies ADD COLUMN rooms TEXT NOT NULL DEFAULT '[]'`);
  if (!ecols.includes('info')) db.exec(`ALTER TABLE edges ADD COLUMN info TEXT NOT NULL DEFAULT '{}'`);
  if (!ecols.includes('kind')) db.exec(`ALTER TABLE edges ADD COLUMN kind TEXT NOT NULL DEFAULT 'edge'`);
  return db;
}

export const now = (): string => new Date().toISOString();

export function audit(db: DB, actor: string, action: string, detail: unknown): void {
  db.prepare('INSERT INTO audit(actor, action, detail, time) VALUES (?,?,?,?)')
    .run(actor, action, JSON.stringify(detail), now());
}
