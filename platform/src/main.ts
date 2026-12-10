// VIGIL platform command line.
//
//   node src/main.ts serve [--port 8443] [--data ./data]
//   node src/main.ts add-site <id> "<name>" [corporate|control-room|sovereign|education|residential]
//   node src/main.ts add-edge <edge-id> <site-id>          (prints the edge token once)
//   node src/main.ts add-agent <agent-id> <site-id>        (controller agent that connects
//                                                           straight to the cloud; prints its secret once)
//
// The admin token for the web app comes from VIGIL_ADMIN_TOKEN, or is generated on first
// run and saved to <data>/admin-token.txt.
import { existsSync, readFileSync, writeFileSync, mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { openDB, now } from './db.ts';
import { startPlatform, hashToken, newToken } from './server.ts';
import { enrolAgent, AGENT_PATH } from './agents.ts';

const args = process.argv.slice(2);
const flag = (name: string, def: string): string => {
  const i = args.indexOf('--' + name);
  return i >= 0 && args[i + 1] ? args[i + 1] : def;
};
const dataDir = flag('data', './data');
const dbPath = join(dataDir, 'vigil.db');

function adminToken(): string {
  if (process.env.VIGIL_ADMIN_TOKEN) return process.env.VIGIL_ADMIN_TOKEN;
  mkdirSync(dataDir, { recursive: true });
  const f = join(dataDir, 'admin-token.txt');
  if (existsSync(f)) return readFileSync(f, 'utf8').trim();
  const t = newToken();
  writeFileSync(f, t + '\n', { mode: 0o600 });
  console.log(`Created admin token in ${f}`);
  return t;
}

switch (args[0]) {
  case 'serve': {
    const port = Number(flag('port', '8443'));
    const host = flag('host', '0.0.0.0');
    const { server } = startPlatform({ dbPath, adminToken: adminToken() });
    server.listen(port, host, () => console.log(`VIGIL platform v0.4 on http://${host}:${port}  (data: ${dataDir})`));
    break;
  }
  case 'add-site': {
    const [, id, name, kind = 'corporate'] = args;
    if (!id || !name) throw new Error('usage: add-site <id> "<name>" [kind]');
    const db = openDB(dbPath);
    db.prepare('INSERT INTO sites(id, name, kind, created_at) VALUES (?,?,?,?)').run(id, name, kind, now());
    console.log(`site ${id} created (${kind})`);
    break;
  }
  case 'add-edge': {
    const [, id, site] = args;
    if (!id || !site) throw new Error('usage: add-edge <edge-id> <site-id>');
    const db = openDB(dbPath);
    const token = newToken();
    db.prepare('INSERT INTO edges(id, site_id, token_hash, created_at) VALUES (?,?,?,?)').run(id, site, hashToken(token), now());
    console.log(`edge ${id} enrolled on site ${site}\nedge token (shown once, put it in the edge config as uplink.token):\n${token}`);
    break;
  }
  case 'add-agent': {
    const [, id, site] = args;
    if (!id || !site) throw new Error('usage: add-agent <agent-id> <site-id>');
    const secret = enrolAgent(openDB(dbPath), id, site);
    console.log(`controller agent ${id} enrolled on site ${site}\nconnects to: wss://<platform address>${AGENT_PATH}\nagent secret (shown once, put it in /user/vigil/agent.json as Secret):\n${secret}`);
    break;
  }
  default:
    console.log('commands: serve | add-site | add-edge | add-agent   (see the header of src/main.ts)');
}
