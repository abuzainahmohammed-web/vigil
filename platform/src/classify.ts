// Identifies devices found by a controller agent's network scan, with the same device
// database the edge uses (contracts/device-db.json, copied here by scripts/sync-shared.sh)
// and the IEEE OUI registry (oui.txt.gz, BSD-2, see OUI-NOTICE.txt).
// A TypeScript port of edge/internal/discovery/classify.go for the fields an agent can report.
import { readFileSync } from 'node:fs';
import { gunzipSync } from 'node:zlib';
import { fileURLToPath } from 'node:url';

const here = (f: string) => fileURLToPath(new URL(f, import.meta.url));

interface Brand { brand: string; match: string; type: string; group: string; re: RegExp }
interface Rule {
  type: string; ports?: number[]; brand?: string; notBrand?: string; noPorts?: boolean;
  services?: string; text?: string; notText?: string; svc?: RegExp; txt?: RegExp; notTxt?: RegExp;
}
interface DB { types: Record<string, string>; brands: Brand[]; rules: Rule[]; groups: Record<string, string>; oui: Map<string, string> }

let cache: DB | undefined;
function db(): DB {
  if (cache) return cache;
  const raw = JSON.parse(readFileSync(here('./device-db.json'), 'utf8'));
  const ci = (s?: string) => (s ? new RegExp(s, 'i') : undefined);
  const oui = new Map<string, string>();
  try {
    for (const line of gunzipSync(readFileSync(here('./oui.txt.gz'))).toString('utf8').split('\n')) {
      const tab = line.indexOf('\t');
      if (tab > 0) oui.set(line.slice(0, tab), line.slice(tab + 1).trim());
    }
  } catch { /* without the registry, brands come from names and ports only */ }
  cache = {
    types: raw.types ?? {},
    groups: raw.groups ?? {},
    brands: (raw.brands ?? []).map((b: Brand) => ({ ...b, re: new RegExp(b.match, 'i') })),
    rules: (raw.rules ?? []).map((r: Rule) => ({ ...r, svc: ci(r.services), txt: ci(r.text), notTxt: ci(r.notText) })),
    oui,
  };
  return cache;
}

export function macVendor(mac?: string): string {
  const h = String(mac ?? '').toUpperCase().replace(/[:.-]/g, '');
  if (h.length < 6) return '';
  for (const n of [9, 7, 6]) {
    const v = db().oui.get(h.slice(0, n));
    if (v) return v;
  }
  return '';
}

const GROUP_OF: Record<string, string> = {
  display: 'Displays', videowall: 'Displays', projector: 'Displays', controller: 'Control & AV', videobar: 'Conferencing',
  camera: 'Security', ptz: 'Conferencing', nvr: 'Security', switch: 'Network', router: 'Network', ap: 'Network',
  dsp: 'Audio', amp: 'Audio', speaker: 'Audio', microphone: 'Audio', touchpanel: 'Control & AV', computer: 'IT',
  phone: 'IT', encoder: 'Control & AV', matrix: 'Control & AV', printer: 'IT',
};

export interface Found {
  ip: string; mac?: string; hostname?: string; name?: string; model?: string; vendor?: string;
  openPorts?: number[]; services?: string[]; details?: Record<string, string>;
  kind?: string; type?: string; group?: string; driver?: string; sources?: string[]; seenAt?: string;
}

/** Fills vendor, type, kind, group and driver. `driver` is what the agent uses to watch it. */
export function classify(f: Found, driver = 'agent.presence'): Found {
  const d = f.details ?? {};
  const ports = (f.openPorts ?? []).map(Number).filter((n) => n > 0);
  const registered = macVendor(f.mac);
  const text = [d.httpTitle, d.httpServer, d.httpAuth, d.tlsOrg, f.hostname, f.name, f.model].filter(Boolean).join(' ');
  const brandFor = (...texts: (string | undefined)[]) => {
    for (const t of texts) if (t && t.trim()) for (const b of db().brands) if (b.re.test(t)) return b;
    return undefined;
  };
  let b = brandFor(f.vendor, registered, d.tlsOrg, d.httpTitle, d.httpServer, f.hostname, f.name);
  if (!b) {
    const byPort: [number, string][] = [[41794, 'Crestron'], [41796, 'Crestron'], [1710, 'Q-SYS'], [1515, 'Samsung']];
    const hit = byPort.find(([p]) => ports.includes(p));
    if (hit) b = db().brands.find((x) => x.brand === hit[1]);
  }
  const out: Found = { ...f, openPorts: ports, details: { ...d, ...(registered ? { macVendor: registered } : {}) } };
  out.vendor = b?.brand ?? (f.vendor || registered || undefined);
  const svc = (f.services ?? []).join(' ').toLowerCase();
  const brand = b?.brand ?? '';
  let type = '';
  for (const r of db().rules) {
    if (r.brand && r.brand !== brand) continue;
    if (r.notBrand && r.notBrand === brand) continue;
    if (r.noPorts && (ports.length || (f.services ?? []).length)) continue;
    if (r.ports?.length && !r.ports.some((p) => ports.includes(p))) continue;
    if (r.svc && !r.svc.test(svc)) continue;
    if (r.txt && !r.txt.test(text)) continue;
    if (r.notTxt && r.notTxt.test(text)) continue;
    type = r.type;
    break;
  }
  if (!type && b) type = b.type;
  if (!type) type = 'unknown';
  out.type = type;
  out.kind = db().types[type] ?? 'Unidentified';
  out.group = b?.group ?? GROUP_OF[type] ?? 'Other';
  out.driver = driver;
  return out;
}
