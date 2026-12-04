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
`;

export function openDB(path: string): DB {
  if (path !== ':memory:') mkdirSync(dirname(path), { recursive: true });
  const db = new DatabaseSync(path);
  db.exec(SCHEMA);
  return db;
}

export const now = (): string => new Date().toISOString();

export function audit(db: DB, actor: string, action: string, detail: unknown): void {
  db.prepare('INSERT INTO audit(actor, action, detail, time) VALUES (?,?,?,?)')
    .run(actor, action, JSON.stringify(detail), now());
}
