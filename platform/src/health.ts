// Turns the raw console text a processor reports (Crestron `cpuload`, `ramfree`, `uptime`)
// into numbers the dashboard can show. Raw values are kept under `raw`.
export function normalizeHealth(h: Record<string, unknown> | undefined): Record<string, unknown> {
  if (!h || typeof h !== 'object') return {};
  const out: Record<string, unknown> = { ...h };
  const raw: Record<string, unknown> = {};
  const cpuText = typeof h.cpuLoad === 'string' ? h.cpuLoad : '';
  const idle = cpuText.match(/(\d+(?:\.\d+)?)%\s*idle/i);
  if (idle) { out.cpu = Math.round((100 - Number(idle[1])) * 10) / 10; raw.cpuLoad = cpuText; delete out.cpuLoad; }
  else if (/^\s*\d+(\.\d+)?\s*%?\s*$/.test(cpuText)) { out.cpu = Number(cpuText.replace('%', '')); delete out.cpuLoad; }
  const mem = cpuText.match(/Mem:\s*(\d+)K used,\s*(\d+)K free/i);
  if (mem) {
    const used = Number(mem[1]), free = Number(mem[2]);
    out.memUsedPct = Math.round((used / (used + free)) * 100);
    out.memTotalMB = Math.round((used + free) / 1024);
  }
  const ramText = typeof h.ramFree === 'string' ? h.ramFree : '';
  if (ramText) { raw.ramFree = ramText; delete out.ramFree; }
  const up = typeof h.uptime === 'string' ? h.uptime : '';
  if (up) {
    const n = (re: RegExp) => Number(up.match(re)?.[1] ?? 0);
    const sec = n(/(\d+)\s*day/i) * 86400 + n(/(\d+)\s*hour/i) * 3600 + n(/(\d+)\s*min/i) * 60 + n(/(\d+)\s*sec/i);
    if (sec > 0) { out.uptimeSec = sec; raw.uptime = up; delete out.uptime; }
  }
  if (Object.keys(raw).length) out.raw = raw;
  return out;
}
