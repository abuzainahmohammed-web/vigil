// Identifies devices found by network scans (edges and controller agents) with the shared
// device database (contracts/device-db.json, copied here by scripts/sync-shared.sh) and the
// IEEE OUI registry (oui.txt.gz, BSD-2, see OUI-NOTICE.txt).
//
// The cloud re-identifies every scan result, so improving the database improves all sites at
// once, without updating edges. Each result says where its brand and type came from
// (details.brandFrom / details.typeFrom) and how sure it is (details.confidence).
import { readFileSync } from 'node:fs';
import { gunzipSync } from 'node:zlib';
import { fileURLToPath } from 'node:url';

const here = (f: string) => fileURLToPath(new URL(f, import.meta.url));

interface Brand { brand: string; match: string; type: string; group: string; re: RegExp }
interface Rule {
  type: string; ports?: number[]; brand?: string; notBrand?: string; noPorts?: boolean;
  services?: string; text?: string; notText?: string; mac?: string;
  svc?: RegExp; txt?: RegExp; notTxt?: RegExp; macRe?: RegExp;
}
interface DB {
  types: Record<string, string>; brands: Brand[]; rules: Rule[]; oui: Map<string, string>;
  moduleMakers?: RegExp; software?: RegExp; enterprises: Record<string, string>;
}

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
    brands: (raw.brands ?? []).map((b: Brand) => ({ ...b, re: new RegExp(b.match, 'i') })),
    rules: (raw.rules ?? []).map((r: Rule) => ({ ...r, svc: ci(r.services), txt: ci(r.text), notTxt: ci(r.notText), macRe: ci(r.mac) })),
    oui,
    moduleMakers: ci(raw.moduleMakers),
    software: ci(raw.software),
    enterprises: raw.enterprises ?? {},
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

/** A random ("private") MAC, used by phones and laptops on Wi-Fi: second hex digit 2, 6, A or E. */
export function isPrivateMac(mac?: string): boolean {
  const m = String(mac ?? '').replace(/[:.-]/g, '');
  return m.length >= 2 && '26AEae'.includes(m[1]);
}

export function typeLabel(t: string): string { return db().types[t] ?? 'Unidentified'; }
export function typeList(): { type: string; label: string }[] {
  return Object.entries(db().types).map(([type, label]) => ({ type, label }));
}

const GROUP_OF: Record<string, string> = {
  display: 'Displays', videowall: 'Displays', projector: 'Displays', signage: 'Displays', streamer: 'Displays', android: 'Displays',
  controller: 'Control & AV', touchpanel: 'Control & AV', encoder: 'Control & AV', matrix: 'Control & AV', lighting: 'Control & AV',
  videobar: 'Conferencing', ptz: 'Conferencing', wireless: 'Conferencing',
  camera: 'Security', nvr: 'Security', intercom: 'Security',
  dsp: 'Audio', amp: 'Audio', speaker: 'Audio', microphone: 'Audio',
  switch: 'Network', router: 'Network', ap: 'Network',
  computer: 'IT', phone: 'IT', printer: 'IT', nas: 'IT', pbx: 'IT', voip: 'IT',
};

// Ports used by one manufacturer only.
const PORT_BRANDS: [number, string][] = [[41794, 'Crestron'], [41796, 'Crestron'], [1710, 'Q-SYS'], [1515, 'Samsung'], [9761, 'LG'], [37777, 'Dahua']];
// Sources that come from the device describing itself.
const STRONG = new Set(['PJLink', 'UPnP', 'SNMP', 'certificate', 'control port']);

export interface Found {
  ip: string; mac?: string; hostname?: string; name?: string; model?: string; vendor?: string;
  openPorts?: number[]; services?: string[]; details?: Record<string, string>;
  kind?: string; type?: string; group?: string; driver?: string; sources?: string[]; seenAt?: string;
  suggestedName?: string;
}

/**
 * Fills vendor, type, kind, group, driver and suggestedName.
 * `agent`: found by a controller agent, which can watch any address (driver agent.presence).
 */
export function classify(f: Found, opts: { agent?: boolean } = {}): Found {
  const D = db();
  const d: Record<string, string> = { ...(f.details ?? {}) };
  for (const k of ['brandFrom', 'typeFrom', 'confidence', 'networkChip', 'macVendor']) delete d[k];
  const ports = [...new Set((f.openPorts ?? []).map(Number).filter((n) => n > 0))].sort((a, b) => a - b);
  const services = f.services ?? [];
  const registered = macVendor(f.mac);
  if (registered) d.macVendor = registered;
  const isModule = !!registered && !!D.moduleMakers?.test(registered);
  const webServer = d.httpServer && D.software?.test(d.httpServer) ? '' : d.httpServer;
  const enterprise = (d.sysObjectID ?? '').match(/^\.?1\.3\.6\.1\.4\.1\.(\d+)/)?.[1];
  const snmpBrand = enterprise ? D.enterprises[enterprise] : undefined;

  const name = d.pjlinkName || d.upnpFriendlyName || f.name || '';
  const model = d.pjlinkModel || d.upnpModelName || f.model || '';
  const text = [d.tlsOrg, d.tlsSubject, d.httpServer, d.httpTitle, d.httpAuth, d.ssdpServer, d.upnpManufacturer, d.upnpModelName,
    d.sysDescr, d.sysName, d.onvifType, f.hostname, name, model].filter(Boolean).join(' ');

  // ---- brand: what the device says about itself first, its MAC block last ----
  const byName = (s?: string) => (s && s.trim() ? D.brands.find((b) => b.re.test(s)) : undefined);
  const candidates: [string | undefined, string][] = [
    [d.pjlinkManufacturer, 'PJLink'], [d.upnpManufacturer, 'UPnP'], [snmpBrand, 'SNMP'], [d.sysDescr, 'SNMP'],
    [d.tlsOrg, 'certificate'], [d.httpTitle, 'web page'], [webServer, 'web server'], [model, 'model name'], [name, 'device name'],
    [f.hostname, 'host name'], [d.sysName, 'SNMP'], [registered, 'MAC address'],
  ];
  let brand: Brand | undefined;
  let brandFrom = '';
  for (const [s, from] of candidates) {
    const b = byName(s);
    if (b) { brand = b; brandFrom = from; break; }
  }
  if (!brand) {
    const hit = PORT_BRANDS.find(([p]) => ports.includes(p));
    if (hit) { brand = D.brands.find((b) => b.brand === hit[1]); brandFrom = 'control port'; }
  }
  let vendor = brand?.brand;
  if (!vendor) {
    // A maker the database does not know yet: show what the device or its MAC block says.
    const raw = d.pjlinkManufacturer || d.upnpManufacturer || snmpBrand || '';
    if (raw) { vendor = raw; brandFrom = d.pjlinkManufacturer ? 'PJLink' : d.upnpManufacturer ? 'UPnP' : 'SNMP'; }
    else if (registered && !isModule) { vendor = registered; brandFrom = 'MAC address'; }
  }
  if (isModule && !(brand && brand.re.test(registered))) d.networkChip = registered; // e.g. Wi-Fi module maker

  // ---- type: first matching rule; the rule's evidence is recorded ----
  const svc = services.join(' ').toLowerCase();
  const b = brand?.brand ?? '';
  let type = '';
  let typeFrom = '';
  for (const r of D.rules) {
    if (r.brand && r.brand !== b) continue;
    if (r.notBrand && r.notBrand === b) continue;
    if (r.noPorts && (ports.length || services.length)) continue;
    if (r.ports?.length && !r.ports.some((p) => ports.includes(p))) continue;
    if (r.svc && !r.svc.test(svc)) continue;
    if (r.txt && !r.txt.test(text)) continue;
    if (r.notTxt && r.notTxt.test(text)) continue;
    if (r.macRe && !(registered && r.macRe.test(registered))) continue;
    type = r.type;
    typeFrom = r.ports?.length ? `open port ${r.ports.find((p) => ports.includes(p))}`
      : r.svc ? 'network announcement' : r.txt ? 'name / web page' : r.macRe ? 'network chip' : 'brand';
    break;
  }
  if (!type && brand) { type = brand.type; typeFrom = 'brand'; }
  const priv = !registered && isPrivateMac(f.mac);
  if (!type && priv && !ports.length) { type = 'phone'; typeFrom = 'private Wi-Fi address'; }
  if (!type) type = 'unknown';
  if (priv && !brand) d.privateMAC = 'yes';

  let kind = typeLabel(type);
  if (type === 'phone' && priv) kind = 'Phone or laptop (private Wi-Fi address)';
  if (b === 'Crestron' && !ports.length && !services.length) kind = 'Crestron UC / video bar (no control port open)';

  // ---- how sure we are ----
  const strongType = typeFrom === 'network announcement' || /open port (41794|41796|1515|1710|4352|9761|9100|554|37777|3389)/.test(typeFrom);
  const confidence = type === 'unknown' ? 'low'
    : (STRONG.has(brandFrom) || strongType) ? 'high'
    : typeFrom === 'network chip' || (brandFrom === 'MAC address' && !brand) ? 'low'
    : 'medium';
  if (brandFrom) d.brandFrom = brandFrom;
  if (typeFrom) d.typeFrom = typeFrom;
  d.confidence = confidence;

  // ---- how it can be watched ----
  let driver = f.driver;
  if (opts.agent) driver = 'agent.presence';
  else if (!driver || driver === 'generic.presence') {
    driver = ports.includes(41794) || ports.includes(41796) ? 'crestron.4series.network'
      : svc.includes('pjlink') ? 'generic.pjlink.class1'
      : ports.includes(1515) ? 'samsung.mdc.display'
      : (type === 'computer' || type === 'phone') ? undefined : 'generic.presence';
  }

  const host = (f.hostname ?? '').replace(/\.(local|lan|home|localdomain)\.?$/i, '');
  const suggestedName = name || (model ? [vendor && !model.toLowerCase().includes(vendor.toLowerCase()) ? vendor : '', model].filter(Boolean).join(' ') : '')
    || host || `${[vendor, kind.replace(/ \(.*\)$/, '').split(' / ')[0]].filter(Boolean).join(' ')} .${f.ip.split('.').pop()}`;

  return {
    ...f, openPorts: ports, details: d, vendor, type, kind, group: GROUP_OF[type] ?? brand?.group ?? 'Other', driver,
    name: name || undefined, model: model || undefined, suggestedName,
  };
}
