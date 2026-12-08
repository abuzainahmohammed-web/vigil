// VIGIL device illustrations: one drawn picture per device class, shared by the dashboard
// and the technician app. Real product photos can replace these per model later
// (Settings → Device pictures); until then every device gets a recognisable drawing.
(function () {
  const G = (id, a, b) => `<linearGradient id="${id}" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${a}"/><stop offset="1" stop-color="${b}"/></linearGradient>`;
  const defs = `<defs>${G('vgBody', '#3A4558', '#1B2230')}${G('vgScreen', '#1E6FD9', '#0B2A55')}${G('vgLight', '#E7ECF3', '#B9C3D1')}${G('vgGlass', '#2B3A52', '#0E1522')}
    <radialGradient id="vgLens" cx=".4" cy=".35" r=".7"><stop offset="0" stop-color="#6FB3FF"/><stop offset=".35" stop-color="#1A3D6B"/><stop offset="1" stop-color="#05080E"/></radialGradient></defs>`;

  const art = {
    display: `<rect x="4" y="5" width="56" height="33" rx="2.5" fill="url(#vgBody)"/><rect x="6.5" y="7.5" width="51" height="28" rx="1" fill="url(#vgScreen)"/>
      <path d="M6.5 30 L22 18 L32 26 L42 15 L57.5 27 V35.5 H6.5Z" fill="#3E8BF0" opacity=".45"/><rect x="28" y="38" width="8" height="4" fill="#2A3343"/><rect x="20" y="42" width="24" height="2.5" rx="1.2" fill="#3A4558"/>`,
    videowall: `<g fill="url(#vgScreen)" stroke="#1B2230" stroke-width="1.5"><rect x="3" y="5" width="19" height="13"/><rect x="22.5" y="5" width="19" height="13"/><rect x="42" y="5" width="19" height="13"/>
      <rect x="3" y="18.5" width="19" height="13"/><rect x="22.5" y="18.5" width="19" height="13"/><rect x="42" y="18.5" width="19" height="13"/></g>
      <path d="M3 28 L18 20 L30 27 L45 15 L61 24 V31.5 H3Z" fill="#3E8BF0" opacity=".4"/><rect x="10" y="33" width="44" height="3" rx="1.5" fill="#2A3343"/>`,
    projector: `<rect x="6" y="14" width="52" height="22" rx="5" fill="url(#vgLight)"/><rect x="6" y="30" width="52" height="6" rx="3" fill="#9AA6B8"/>
      <circle cx="20" cy="25" r="8.5" fill="#20293A"/><circle cx="20" cy="25" r="6.2" fill="url(#vgLens)"/><circle cx="18" cy="23" r="1.6" fill="#fff" opacity=".7"/>
      <g fill="#7D899C">${[0, 1, 2, 3, 4].map((i) => `<rect x="${34 + i * 4}" y="19" width="2" height="10" rx="1"/>`).join('')}</g><rect x="10" y="36" width="5" height="3" fill="#6B7689"/><rect x="49" y="36" width="5" height="3" fill="#6B7689"/>
      <path d="M11 25 L-4 14 V36Z" fill="#8EC5FF" opacity=".18" transform="translate(0 0)"/>`,
    controller: `<rect x="5" y="15" width="54" height="18" rx="2" fill="url(#vgBody)"/><rect x="5" y="15" width="54" height="3" rx="1.5" fill="#4A5770"/>
      <rect x="9" y="22" width="16" height="6" rx="1" fill="#0B1220"/><text x="17" y="26.6" font-size="4" text-anchor="middle" fill="#7FB4FF" font-family="Arial" font-weight="700">CTRL</text>
      <g fill="#22C55E"><circle cx="31" cy="25" r="1.3"/><circle cx="35" cy="25" r="1.3" fill="#F59E0B"/><circle cx="39" cy="25" r="1.3" fill="#64748B"/></g>
      <g fill="#0B1220">${[0, 1, 2].map((i) => `<rect x="${44 + i * 5}" y="22" width="3.6" height="6" rx=".6"/>`).join('')}</g><rect x="8" y="33" width="4" height="2" fill="#2A3343"/><rect x="52" y="33" width="4" height="2" fill="#2A3343"/>`,
    videobar: `<rect x="4" y="18" width="56" height="12" rx="6" fill="url(#vgBody)"/><g fill="#55637A">${Array.from({ length: 9 }, (_, i) => `<circle cx="${9 + i * 2.4}" cy="24" r=".7"/><circle cx="${55 - i * 2.4}" cy="24" r=".7"/>`).join('')}</g>
      <rect x="25" y="19.5" width="14" height="9" rx="4.5" fill="#0B1220"/><circle cx="32" cy="24" r="3.6" fill="url(#vgLens)"/><circle cx="31" cy="23" r=".9" fill="#fff" opacity=".7"/><circle cx="42" cy="21.5" r=".8" fill="#22C55E"/>
      <rect x="29" y="30" width="6" height="6" fill="#2A3343"/><rect x="22" y="36" width="20" height="2.5" rx="1.2" fill="#3A4558"/>`,
    camera: `<rect x="8" y="16" width="34" height="16" rx="3" fill="url(#vgLight)"/><rect x="40" y="18" width="10" height="12" rx="2" fill="#1B2230"/><circle cx="45" cy="24" r="4" fill="url(#vgLens)"/>
      <path d="M6 14 H46 L44 17 H8Z" fill="#9AA6B8"/><rect x="18" y="32" width="4" height="7" fill="#7D899C"/><rect x="10" y="39" width="20" height="3" rx="1.5" fill="#9AA6B8"/><circle cx="13" cy="20" r="1" fill="#EF4444"/>`,
    ptz: `<rect x="18" y="38" width="28" height="5" rx="2" fill="url(#vgBody)"/><rect x="22" y="32" width="20" height="7" rx="2" fill="#2A3343"/>
      <rect x="15" y="8" width="34" height="25" rx="10" fill="url(#vgBody)"/><circle cx="32" cy="20.5" r="8" fill="#0B1220"/><circle cx="32" cy="20.5" r="6" fill="url(#vgLens)"/><circle cx="30" cy="18.5" r="1.5" fill="#fff" opacity=".7"/>`,
    nvr: `<rect x="4" y="14" width="56" height="20" rx="2" fill="url(#vgBody)"/><g fill="#0B1220">${[0, 1, 2, 3].map((i) => `<rect x="${8 + i * 9}" y="18" width="7.5" height="12" rx="1"/>`).join('')}</g>
      <g fill="#22C55E">${[0, 1, 2, 3].map((i) => `<circle cx="${11.7 + i * 9}" cy="27" r=".8"/>`).join('')}</g><rect x="46" y="20" width="10" height="4" rx="1" fill="#1E6FD9"/><circle cx="51" cy="29" r="1.4" fill="#64748B"/>`,
    switch: `<rect x="3" y="17" width="58" height="15" rx="1.5" fill="url(#vgBody)"/><g fill="#0B1220">${Array.from({ length: 12 }, (_, i) => `<rect x="${6 + (i % 6) * 6.2}" y="${i < 6 ? 19.5 : 25.5}" width="5" height="4.2" rx=".5"/>`).join('')}</g>
      <g>${Array.from({ length: 12 }, (_, i) => `<rect x="${6.4 + (i % 6) * 6.2}" y="${i < 6 ? 19.8 : 25.8}" width="1.4" height=".8" fill="${i % 4 === 3 ? '#475569' : '#22C55E'}"/>`).join('')}</g>
      <rect x="45" y="20" width="5" height="9" rx=".5" fill="#0B1220"/><rect x="51.5" y="20" width="5" height="9" rx=".5" fill="#0B1220"/>`,
    router: `<path d="M18 12 L16 26 M46 12 L48 26" stroke="#3A4558" stroke-width="2.4" stroke-linecap="round"/><rect x="8" y="24" width="48" height="12" rx="4" fill="url(#vgBody)"/>
      <g fill="#22C55E"><circle cx="16" cy="30" r="1.1"/><circle cx="21" cy="30" r="1.1"/><circle cx="26" cy="30" r="1.1"/><circle cx="31" cy="30" r="1.1" fill="#3B82F6"/></g>
      <path d="M26 15 a8 8 0 0 1 12 0 M28.5 18 a4.5 4.5 0 0 1 7 0" stroke="#60A5FA" stroke-width="1.6" fill="none" stroke-linecap="round"/>`,
    ap: `<ellipse cx="32" cy="27" rx="20" ry="9" fill="url(#vgLight)"/><ellipse cx="32" cy="25.5" rx="20" ry="8" fill="#F3F6FA"/><circle cx="32" cy="25.5" r="1.6" fill="#22C55E"/>
      <path d="M20 12 a17 17 0 0 1 24 0 M24.5 16 a10 10 0 0 1 15 0" stroke="#60A5FA" stroke-width="1.8" fill="none" stroke-linecap="round"/>`,
    dsp: `<rect x="3" y="15" width="58" height="18" rx="2" fill="url(#vgBody)"/><rect x="7" y="19" width="16" height="10" rx="1" fill="#0B1220"/>
      <polyline points="8,26 10,23 12,25 14,21 16,24 18,22 20,25 22,23" fill="none" stroke="#22D3EE" stroke-width="1"/>
      <g>${Array.from({ length: 8 }, (_, i) => `<rect x="${27 + i * 3.6}" y="${29 - (4 + ((i * 7) % 6))}" width="2.2" height="${4 + ((i * 7) % 6)}" fill="${i > 5 ? '#F59E0B' : '#22C55E'}"/>`).join('')}</g>
      <circle cx="57" cy="24" r="2.2" fill="#4A5770"/>`,
    amp: `<rect x="3" y="13" width="58" height="22" rx="2" fill="url(#vgBody)"/><g stroke="#55637A" stroke-width="1">${Array.from({ length: 10 }, (_, i) => `<line x1="${8 + i * 3}" y1="17" x2="${8 + i * 3}" y2="31"/>`).join('')}</g>
      <circle cx="48" cy="24" r="6" fill="#1B2230" stroke="#6B7689"/><line x1="48" y1="24" x2="51" y2="20" stroke="#CBD5E1" stroke-width="1.2"/><circle cx="57" cy="17" r="1" fill="#22C55E"/>`,
    speaker: `<rect x="17" y="5" width="30" height="40" rx="3" fill="url(#vgBody)"/><circle cx="32" cy="15" r="5" fill="#0B1220" stroke="#55637A"/><circle cx="32" cy="15" r="1.8" fill="#3A4558"/>
      <circle cx="32" cy="32" r="9.5" fill="#0B1220" stroke="#55637A"/><circle cx="32" cy="32" r="3.2" fill="#3A4558"/>`,
    ceilingspk: `<circle cx="32" cy="24" r="17" fill="url(#vgLight)"/><circle cx="32" cy="24" r="14" fill="#E2E8F0"/><g fill="#94A3B8">${Array.from({ length: 49 }, (_, i) => { const x = (i % 7) - 3, y = Math.floor(i / 7) - 3; return x * x + y * y <= 10 ? `<circle cx="${32 + x * 3.4}" cy="${24 + y * 3.4}" r=".9"/>` : ''; }).join('')}</g>`,
    microphone: `<ellipse cx="32" cy="34" rx="22" ry="6" fill="url(#vgBody)"/><ellipse cx="32" cy="32" rx="22" ry="5.5" fill="#3A4558"/><g fill="#1B2230">${Array.from({ length: 9 }, (_, i) => `<circle cx="${20 + i * 3}" cy="32" r=".8"/>`).join('')}</g>
      <ellipse cx="32" cy="32" rx="9" ry="2" fill="none" stroke="#22C55E" stroke-width=".9"/><path d="M28 12 a4 4 0 0 1 8 0 v8 a4 4 0 0 1 -8 0Z" fill="#9AA6B8" opacity=".0"/>`,
    touchpanel: `<rect x="10" y="7" width="44" height="31" rx="4" fill="url(#vgBody)"/><rect x="13" y="10" width="38" height="25" rx="1.5" fill="url(#vgGlass)"/>
      <g fill="#1E6FD9"><rect x="16" y="13" width="10" height="8" rx="1.5"/><rect x="27" y="13" width="10" height="8" rx="1.5" fill="#22C55E"/><rect x="38" y="13" width="10" height="8" rx="1.5" fill="#8B5CF6"/></g>
      <rect x="16" y="24" width="32" height="2.4" rx="1.2" fill="#334155"/><rect x="16" y="24" width="20" height="2.4" rx="1.2" fill="#60A5FA"/><rect x="16" y="29" width="14" height="3" rx="1" fill="#334155"/><rect x="24" y="38" width="16" height="4" rx="1" fill="#2A3343"/>`,
    computer: `<rect x="6" y="6" width="38" height="26" rx="2" fill="url(#vgBody)"/><rect x="8.5" y="8.5" width="33" height="21" fill="url(#vgScreen)"/><rect x="20" y="32" width="10" height="5" fill="#2A3343"/><rect x="14" y="37" width="22" height="2.5" rx="1.2" fill="#3A4558"/>
      <rect x="47" y="8" width="12" height="32" rx="2" fill="url(#vgBody)"/><circle cx="53" cy="13" r="1.4" fill="#22C55E"/><g fill="#0B1220"><rect x="49.5" y="18" width="7" height="1.2"/><rect x="49.5" y="21" width="7" height="1.2"/></g>`,
    phone: `<rect x="22" y="4" width="20" height="40" rx="4" fill="url(#vgBody)"/><rect x="24" y="8" width="16" height="31" rx="1.5" fill="url(#vgScreen)"/><rect x="29" y="5.6" width="6" height="1.1" rx=".5" fill="#0B1220"/>
      <rect x="26" y="11" width="5" height="5" rx="1.2" fill="#22C55E"/><rect x="33" y="11" width="5" height="5" rx="1.2" fill="#F59E0B"/><rect x="26" y="18" width="5" height="5" rx="1.2" fill="#8B5CF6"/><rect x="33" y="18" width="5" height="5" rx="1.2" fill="#EF4444"/>`,
    encoder: `<rect x="8" y="17" width="48" height="14" rx="2" fill="url(#vgBody)"/><g fill="#0B1220"><rect x="12" y="21" width="8" height="5" rx=".6"/><rect x="23" y="21" width="6" height="5" rx=".6"/></g>
      <path d="M34 23.5 h12 m-3 -3 l3 3 l-3 3" stroke="#22D3EE" stroke-width="1.5" fill="none" stroke-linecap="round"/><circle cx="51" cy="23.5" r="1.2" fill="#22C55E"/>`,
    matrix: `<rect x="3" y="10" width="58" height="28" rx="2" fill="url(#vgBody)"/><g fill="#0B1220">${Array.from({ length: 16 }, (_, i) => `<rect x="${7 + (i % 8) * 5.2}" y="${i < 8 ? 14 : 26}" width="4" height="7" rx=".6"/>`).join('')}</g>
      <rect x="50" y="14" width="8" height="5" rx="1" fill="#1E6FD9"/><g fill="#94A3B8"><circle cx="52" cy="26" r="1.3"/><circle cx="56" cy="26" r="1.3"/><circle cx="52" cy="31" r="1.3"/><circle cx="56" cy="31" r="1.3"/></g>`,
    intercom: `<rect x="20" y="4" width="24" height="40" rx="3" fill="url(#vgLight)"/><circle cx="32" cy="12" r="3.5" fill="#0B1220"/><circle cx="32" cy="12" r="2" fill="url(#vgLens)"/>
      <g fill="#94A3B8">${Array.from({ length: 12 }, (_, i) => `<circle cx="${26 + (i % 4) * 4}" cy="${20 + Math.floor(i / 4) * 2.6}" r=".7"/>`).join('')}</g><rect x="25" y="30" width="14" height="9" rx="2" fill="#1E6FD9"/><path d="M29 34.5 h6" stroke="#fff" stroke-width="1.3"/>`,
    printer: `<rect x="16" y="8" width="32" height="10" fill="#F8FAFC" stroke="#CBD5E1"/><rect x="6" y="16" width="52" height="20" rx="3" fill="url(#vgLight)"/><rect x="14" y="32" width="36" height="10" fill="#F8FAFC" stroke="#CBD5E1"/><circle cx="51" cy="22" r="1.4" fill="#22C55E"/>`,
    lighting: `<path d="M24 8 h16 l6 18 h-28Z" fill="url(#vgBody)"/><ellipse cx="32" cy="26" rx="14" ry="3" fill="#FDE68A"/><path d="M18 27 L8 44 H56 L46 27Z" fill="#FDE68A" opacity=".25"/>`,
    edge: `<rect x="8" y="12" width="48" height="24" rx="4" fill="url(#vgBody)"/><rect x="8" y="12" width="48" height="5" rx="2.5" fill="#1E6FD9"/><text x="32" y="28" font-size="6" text-anchor="middle" fill="#E2E8F0" font-family="Arial" font-weight="800" letter-spacing="1">VIGIL</text>
      <circle cx="50" cy="30" r="1.4" fill="#22C55E"/><circle cx="46" cy="30" r="1.4" fill="#22C55E"/>`,
    unknown: `<rect x="12" y="12" width="40" height="24" rx="4" fill="url(#vgBody)" stroke="#55637A" stroke-dasharray="3 2"/><text x="32" y="29" font-size="12" text-anchor="middle" fill="#94A3B8" font-family="Arial" font-weight="700">?</text>`,
  };

  // Text clues → picture. Checked in order; the first match wins.
  const rules = [
    ['edge', /vigil edge|edge node/],
    ['videobar', /video ?bar|soundbar|rally|meetup|uc-?b|flex|room ?kit|studio x|poly x|cs-?\d|crestron device|conference bar/],
    ['videowall', /video ?wall|led wall|led processor|novastar|colorlight/],
    ['projector', /projector|pjlink|epson|optoma|benq.*proj|christie|barco.*proj/],
    ['touchpanel', /touch ?panel|tsw|ts-?\d|touchscreen|tablet/],
    ['encoder', /encoder|decoder|transmitter|receiver|nvx|av over ip|dante|aes67|ndi/],
    ['controller', /control processor|controller|rmc|cp4|mc4|pro4|q-?sys core|nx-?\d|ipcp|control4|rti|netlinx|crestron (control|processor)/],
    ['ptz', /ptz|eagle ?eye|huddly/],
    ['camera', /camera|onvif|ipc|hikvision|dahua|axis|bosch.*cam|hanwha/],
    ['nvr', /nvr|dvr|recorder/],
    ['intercom', /intercom|door ?station|2n /],
    ['switch', /switch(?!er)|vlan|cisco|aruba|netgear|juniper/],
    ['ap', /access point|wi-?fi ap|unifi ap|wap/],
    ['router', /router|gateway|firewall|archer|tp-?link|fortigate/],
    ['matrix', /matrix|switcher|dm-md|xtp|presentation switcher/],
    ['dsp', /dsp|tesira|biamp|q-?sys|xilica|audio processor|mixer/],
    ['amp', /amplifier|amp\b|power amp/],
    ['microphone', /microphone|mic\b|mxa|tcc|ceiling mic/],
    ['ceilingspk', /ceiling speaker/],
    ['speaker', /speaker|loudspeaker/],
    ['printer', /printer|ipp|jetdirect/],
    ['lighting', /light|dali|lutron/],
    ['phone', /android|adb|phone|iphone|ipad/],
    ['computer', /computer|pc\b|windows|mac|server|workstation|nuc/],
    ['display', /display|screen|monitor|tv|lfd|samsung|lg|sony|sharp|nec|philips|panel/],
  ];

  function kindOf(d) {
    if (d && d.type && art[d.type]) return d.type;
    const text = [d.class, d.kind, d.model, d.vendor, d.name, d.driver].filter(Boolean).join(' ').toLowerCase();
    for (const [k, re] of rules) if (re.test(text)) return k;
    return 'unknown';
  }

  // Returns an inline SVG string. size in px (width); online: true/false/null draws a status pip.
  function deviceArt(d, size = 64, online) {
    const k = typeof d === 'string' ? d : kindOf(d);
    const pip = online === undefined ? '' : `<circle cx="58" cy="7" r="5" fill="${online === true ? '#22C55E' : online === false ? '#EF4444' : '#64748B'}" stroke="#0B1018" stroke-width="2"/>`;
    return `<svg class="dev-art" viewBox="0 0 64 48" width="${size}" height="${Math.round(size * 0.75)}" aria-hidden="true">${art[k] || art.unknown}${pip}</svg>`;
  }

  // Gradients live once in the page, in an svg that is never display:none (so references keep working).
  function installDefs() {
    if (document.getElementById('vg-defs')) return;
    const holder = document.createElement('div');
    holder.innerHTML = `<svg id="vg-defs" width="0" height="0" style="position:absolute;width:0;height:0;overflow:hidden" aria-hidden="true">${defs}</svg>`;
    document.body.prepend(holder.firstChild);
  }
  if (document.body) installDefs(); else document.addEventListener('DOMContentLoaded', installDefs);

  // Manufacturer summary for scan results: [{ vendor, count, type, group, monitored }], most devices first.
  function vendorSummary(list, isMonitored) {
    const by = {};
    for (const x of list) {
      const v = x.vendor || 'Unknown manufacturer';
      const e = (by[v] ||= { vendor: v, count: 0, types: {}, group: x.group || '', monitored: 0 });
      e.count++; e.types[kindOf(x)] = (e.types[kindOf(x)] || 0) + 1;
      if (isMonitored && isMonitored(x)) e.monitored++;
    }
    return Object.values(by).map((e) => ({ ...e, type: Object.entries(e.types).sort((a, b) => b[1] - a[1])[0][0] }))
      .sort((a, b) => (a.vendor === 'Unknown manufacturer') - (b.vendor === 'Unknown manufacturer') || b.count - a.count || a.vendor.localeCompare(b.vendor));
  }
  const escH = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  // Clickable manufacturer cards (data-vendor="<name>"; "" = all).
  function vendorStrip(list, selected, isMonitored) {
    const sum = vendorSummary(list, isMonitored);
    if (!sum.length) return '';
    const card = (v, label, sub, type, n) => `<button class="vg-mfr${selected === v ? ' on' : ''}" data-vendor="${escH(v)}">${deviceArt(type, 46)}<span><b>${escH(label)}</b><small>${escH(sub)}</small></span><i>${n}</i></button>`;
    return `<div class="vg-mfrs">${card('', 'All manufacturers', `${sum.length} brands`, 'unknown', list.length)}${sum.map((e) => card(e.vendor, e.vendor, (e.group || '') + (e.monitored ? ` · ${e.monitored} monitored` : ''), e.type, e.count)).join('')}</div>`;
  }
  const css = `.vg-mfrs{display:flex;gap:8px;overflow-x:auto;padding:2px 2px 10px;margin-bottom:6px}
  .vg-mfr{display:flex;align-items:center;gap:8px;flex:none;min-width:190px;text-align:left;background:linear-gradient(180deg,#121B29,#0E1520);border:1px solid #263349;border-radius:12px;padding:8px 10px;color:#E7EEF8;cursor:pointer;font:inherit}
  .vg-mfr:hover{border-color:#3A4A66}.vg-mfr.on{border-color:#3B82F6;background:rgba(59,130,246,.16)}
  .vg-mfr span{flex:1;min-width:0}.vg-mfr b{display:block;font-size:13.5px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.vg-mfr small{display:block;color:#8496B0;font-size:11.5px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .vg-mfr i{font-style:normal;font-weight:800;font-size:16px;background:#1A263A;border-radius:8px;padding:2px 8px}
  .vg-brand{display:inline-block;font-size:11px;font-weight:800;letter-spacing:.6px;text-transform:uppercase;color:#7DD3FC;background:rgba(56,189,248,.1);border:1px solid rgba(56,189,248,.25);border-radius:6px;padding:1px 7px;margin-bottom:4px;max-width:100%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
  .vg-brand.unk{color:#94A3B8;background:rgba(148,163,184,.08);border-color:rgba(148,163,184,.2)}`;
  function installCss() { if (document.getElementById('vg-css')) return; const st = document.createElement('style'); st.id = 'vg-css'; st.textContent = css; document.head.appendChild(st); }
  if (document.head) installCss(); else document.addEventListener('DOMContentLoaded', installCss);
  const brandBadge = (x) => `<span class="vg-brand${x.vendor ? '' : ' unk'}" title="${escH(x.details && x.details.macVendor || '')}">${escH(x.vendor || 'Unknown manufacturer')}</span>`;

  window.VigilArt = { deviceArt, kindOf, kinds: Object.keys(art), vendorSummary, vendorStrip, brandBadge };
})();
