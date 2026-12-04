#!/usr/bin/env node
// VIGIL controller agent simulator (VCP v1). Pretends to be a control processor with
// one serial display, so edges can be tested without Crestron/Q-SYS hardware.
//
//   node agent-sim.mjs --host 127.0.0.1 --port 47800 --agent cp4-sim --secret s3cret [--tls]
//
// It answers power.on / power.off / input.select and reports state, heartbeats and events.
import net from 'node:net';
import tls from 'node:tls';
import crypto from 'node:crypto';

const arg = (k, d) => { const i = process.argv.indexOf('--' + k); return i > 0 ? process.argv[i + 1] : d; };
const host = arg('host', '127.0.0.1');
const port = Number(arg('port', 47800));
const agent = arg('agent', 'cp4-sim');
const secret = arg('secret', 's3cret');
const useTls = process.argv.includes('--tls');

let seq = 0;
const display = { power: 'off', input: 'hdmi1' };
const send = (sock, m) => sock.write(JSON.stringify(m) + '\n');
const out = (sock, m) => send(sock, { ...m, seq: ++seq, ts: Date.now() });

function connect() {
  const sock = useTls
    ? tls.connect({ host, port, rejectUnauthorized: false })
    : net.connect({ host, port });
  let buf = '';
  let hbTimer;
  sock.on('data', (d) => {
    buf += d.toString('utf8');
    let nl;
    while ((nl = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, nl); buf = buf.slice(nl + 1);
      const m = JSON.parse(line);
      switch (m.t) {
        case 'challenge': {
          const mac = crypto.createHmac('sha256', secret).update(m.nonce).digest('hex');
          send(sock, { t: 'hello', agent, platform: 'simulator', model: 'SIM-1', fw: '1.0', agentVersion: '0.1.0', mac });
          break;
        }
        case 'welcome':
          console.log(`connected, edge lastSeq=${m.lastSeq}`);
          out(sock, { t: 'devices', list: [{ id: 'display', name: 'Boardroom display', class: 'Display', port: 'com1', vendor: 'Samsung', model: 'QM85' }] });
          out(sock, { t: 'state', dev: 'display', dp: { ...display } });
          hbTimer = setInterval(() => out(sock, { t: 'hb', health: { cpu: 7 + Math.round(Math.random() * 5), ramFreeKb: 812000, uptime: '3d 4h', programState: 'running' } }), (m.hb || 30) * 1000);
          out(sock, { t: 'hb', health: { cpu: 8, ramFreeKb: 812000, uptime: '3d 4h', programState: 'running' } });
          break;
        case 'cmd': {
          let ok = true, msg = '';
          if (m.dev !== 'display') { ok = false; msg = 'unknown device'; }
          else if (m.action === 'power.on') display.power = 'on';
          else if (m.action === 'power.off') display.power = 'off';
          else if (m.action === 'input.select' && m.args?.input) display.input = m.args.input;
          else { ok = false; msg = 'unsupported'; }
          send(sock, { t: 'ack', id: m.id, ok, msg });
          if (ok) out(sock, { t: 'state', dev: 'display', dp: { ...display } });
          console.log(`cmd ${m.action} -> ${ok ? 'ok' : msg}`);
          break;
        }
        case 'ping': send(sock, { t: 'pong' }); break;
        case 'error': console.error('edge error:', m.code); break;
      }
    }
  });
  const retry = () => { clearInterval(hbTimer); setTimeout(connect, 2000); };
  sock.on('error', (e) => console.error('socket:', e.message));
  sock.on('close', retry);
}
connect();
