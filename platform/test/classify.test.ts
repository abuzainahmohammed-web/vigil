import { test } from 'node:test';
import assert from 'node:assert/strict';
import { classify } from '../src/classify.ts';

const c = (f: object, agent = false) => classify({ ip: '10.0.0.9', ...f }, { agent });

test('identification: brands come from the device, not its software or network chip', () => {
  const pc = c({ mac: 'C8:15:4E:00:F0:F0', openPorts: [80], details: { httpServer: 'Microsoft-IIS/10.0' } });
  assert.equal(pc.vendor, undefined, 'IIS is software, the PC is not a Microsoft device');
  assert.equal(pc.type, 'computer');
  assert.equal(pc.details!.networkChip, 'Intel');

  const android = c({ mac: '50:41:1C:0F:BE:FE', openPorts: [5555] });
  assert.equal(android.vendor, undefined, 'AMPAK makes Wi-Fi modules, not devices');
  assert.equal(android.type, 'android');

  const bar = c({ mac: 'C4:FC:22:47:DD:26', openPorts: [443], details: { tlsOrg: 'Yealink Network Technology Co.,Ltd.' } });
  assert.equal(bar.vendor, 'Yealink');
  assert.equal(bar.details!.networkChip, undefined);
  assert.equal(bar.details!.confidence, 'high');

  const sw = c({ services: ['snmp'], details: { sysObjectID: '1.3.6.1.4.1.9.1.2134', sysDescr: 'Cisco IOS Software, C2960X Software' } });
  assert.equal(sw.vendor, 'Cisco');
  assert.equal(sw.details!.brandFrom, 'SNMP');

  const proj = c({ openPorts: [4352], services: ['pjlink'], details: { pjlinkManufacturer: 'EPSON', pjlinkModel: 'EB-L1505U' } });
  assert.equal(proj.vendor, 'Epson');
  assert.equal(proj.type, 'projector');
  assert.equal(proj.suggestedName, 'Epson EB-L1505U');

  const cam = c({ openPorts: [80, 554, 8000], details: { httpServer: 'App-webs/' } });
  assert.equal(cam.type, 'camera');

  const cs = c({ openPorts: [443], details: { httpTitle: 'ClickShare Configurator' } });
  assert.equal(cs.type, 'wireless');
  assert.equal(cs.vendor, 'Barco ClickShare');

  const pbx = c({ mac: 'F4:B5:49:FD:C2:89', openPorts: [80], details: { httpServer: 'nginx' } });
  assert.equal(pbx.vendor, 'Yeastar');
  assert.equal(pbx.type, 'pbx');

  const cp = c({ openPorts: [41794, 22] }, true);
  assert.equal(cp.vendor, 'Crestron');
  assert.equal(cp.type, 'controller');
  assert.equal(cp.driver, 'agent.presence');

  const unknown = c({ openPorts: [8080] });
  assert.equal(unknown.type, 'unknown');
  assert.equal(unknown.details!.confidence, 'low');
});
