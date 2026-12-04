// Notification channels with no third-party packages:
//   - Web Push (RFC 8030 + RFC 8291 aes128gcm encryption + RFC 8292 VAPID) for the technician app
//   - Email over SMTP (implicit TLS on 465, or STARTTLS on 587/25), AUTH LOGIN
import { createECDH, createPrivateKey, createPublicKey, generateKeyPairSync, hkdfSync, randomBytes, sign, createCipheriv, type KeyObject } from 'node:crypto';
import { connect as netConnect, type Socket } from 'node:net';
import { connect as tlsConnect, type TLSSocket } from 'node:tls';

const b64u = (b: Buffer): string => b.toString('base64url');

// ---------------- Web Push ----------------

export interface Vapid { publicKey: string; privateKeyPem: string; subject: string }

export function generateVapid(subject: string): Vapid {
  const { privateKey, publicKey } = generateKeyPairSync('ec', { namedCurve: 'prime256v1' });
  const jwk = publicKey.export({ format: 'jwk' }) as { x: string; y: string };
  const raw = Buffer.concat([Buffer.from([4]), Buffer.from(jwk.x, 'base64url'), Buffer.from(jwk.y, 'base64url')]);
  return { publicKey: b64u(raw), privateKeyPem: privateKey.export({ format: 'pem', type: 'pkcs8' }).toString(), subject };
}

function vapidHeader(endpoint: string, v: Vapid): string {
  const aud = new URL(endpoint).origin;
  const header = b64u(Buffer.from(JSON.stringify({ typ: 'JWT', alg: 'ES256' })));
  const claims = b64u(Buffer.from(JSON.stringify({ aud, exp: Math.floor(Date.now() / 1000) + 12 * 3600, sub: v.subject })));
  const key: KeyObject = createPrivateKey(v.privateKeyPem);
  const sig = sign('sha256', Buffer.from(`${header}.${claims}`), { key, dsaEncoding: 'ieee-p1363' });
  return `vapid t=${header}.${claims}.${b64u(sig)}, k=${v.publicKey}`;
}

export interface PushSubscription { endpoint: string; p256dh: string; auth: string }

// Encrypts a payload for one subscription (RFC 8291, single record).
export function encryptPush(payload: Buffer, sub: { p256dh: string; auth: string }, asKeys?: { priv: Buffer; salt: Buffer }): Buffer {
  const uaPublic = Buffer.from(sub.p256dh, 'base64url');
  const authSecret = Buffer.from(sub.auth, 'base64url');
  const ecdh = createECDH('prime256v1');
  if (asKeys) ecdh.setPrivateKey(asKeys.priv); else ecdh.generateKeys();
  const asPublic = ecdh.getPublicKey();
  const shared = ecdh.computeSecret(uaPublic);
  const salt = asKeys?.salt ?? randomBytes(16);
  const keyInfo = Buffer.concat([Buffer.from('WebPush: info\0'), uaPublic, asPublic]);
  const ikm = Buffer.from(hkdfSync('sha256', shared, authSecret, keyInfo, 32));
  const cek = Buffer.from(hkdfSync('sha256', ikm, salt, Buffer.from('Content-Encoding: aes128gcm\0'), 16));
  const nonce = Buffer.from(hkdfSync('sha256', ikm, salt, Buffer.from('Content-Encoding: nonce\0'), 12));
  const cipher = createCipheriv('aes-128-gcm', cek, nonce);
  const body = Buffer.concat([cipher.update(Buffer.concat([payload, Buffer.from([2])])), cipher.final(), cipher.getAuthTag()]);
  const rs = Buffer.alloc(4); rs.writeUInt32BE(4096);
  return Buffer.concat([salt, rs, Buffer.from([asPublic.length]), asPublic, body]);
}

// Sends one push. Returns 'ok', 'gone' (subscription expired: delete it) or an error text.
export async function sendPush(sub: PushSubscription, payload: unknown, v: Vapid): Promise<'ok' | 'gone' | string> {
  try {
    const body = encryptPush(Buffer.from(JSON.stringify(payload)), sub);
    const r = await fetch(sub.endpoint, {
      method: 'POST',
      headers: { Authorization: vapidHeader(sub.endpoint, v), 'Content-Encoding': 'aes128gcm', 'Content-Type': 'application/octet-stream', TTL: '86400', Urgency: 'high' },
      body,
    });
    if (r.status === 404 || r.status === 410) return 'gone';
    if (r.status >= 200 && r.status < 300) return 'ok';
    return `push service answered ${r.status} ${(await r.text()).slice(0, 200)}`;
  } catch (e) {
    return e instanceof Error ? e.message : String(e);
  }
}

// Used by tests to prove the public key matches the private key.
export const vapidPublicFromPem = (pem: string): string => {
  const jwk = createPublicKey(createPrivateKey(pem)).export({ format: 'jwk' }) as { x: string; y: string };
  return b64u(Buffer.concat([Buffer.from([4]), Buffer.from(jwk.x, 'base64url'), Buffer.from(jwk.y, 'base64url')]));
};

// ---------------- Email (SMTP) ----------------

export interface Smtp { host: string; port: number; secure: boolean; user: string; pass: string; from: string; allowSelfSigned?: boolean }

export async function sendMail(cfg: Smtp, to: string, subject: string, text: string, html?: string): Promise<void> {
  let sock: Socket | TLSSocket = cfg.secure
    ? tlsConnect({ host: cfg.host, port: cfg.port, servername: cfg.host, rejectUnauthorized: !cfg.allowSelfSigned })
    : netConnect({ host: cfg.host, port: cfg.port });
  sock.setTimeout(20_000);
  let buf = '';
  let waiter: ((line: string) => void) | null = null;
  let rejecter: ((e: Error) => void) | null = null;
  let lastError: Error | null = null;
  const onData = (d: Buffer) => {
    buf += d.toString('utf8');
    // A reply is complete when a line has "NNN " (space after the code).
    const lines = buf.split('\r\n');
    for (let i = 0; i < lines.length - 1; i++) {
      if (/^\d{3} /.test(lines[i]) && waiter) {
        const reply = lines.slice(0, i + 1).join('\n');
        buf = lines.slice(i + 1).join('\r\n');
        const w = waiter; waiter = null; rejecter = null; w(reply);
        return;
      }
    }
  };
  const attach = (s: Socket | TLSSocket) => {
    s.on('data', onData);
    s.on('timeout', () => s.destroy(new Error('SMTP server did not answer in time')));
    s.on('error', (e: Error) => { lastError = e; const r = rejecter; waiter = null; rejecter = null; r?.(e); });
    s.on('close', () => { const r = rejecter; waiter = null; rejecter = null; r?.(lastError ?? new Error('SMTP server closed the connection')); });
  };
  attach(sock);
  const reply = () => new Promise<string>((ok, rej) => {
    if (lastError) return rej(lastError);
    waiter = ok; rejecter = rej; onData(Buffer.alloc(0));
  });
  const expect = async (code: string) => {
    const r = await reply();
    if (!r.startsWith(code)) throw new Error(`SMTP: expected ${code}, got: ${r.slice(0, 200)}`);
    return r;
  };
  const cmd = async (line: string, code: string) => { sock.write(line + '\r\n'); return expect(code); };

  try {
    await expect('220');
    let ehlo = await cmd('EHLO vigil.local', '250');
    if (!cfg.secure && /STARTTLS/i.test(ehlo)) {
      await cmd('STARTTLS', '220');
      const plain = sock as Socket;
      plain.removeAllListeners('data'); plain.removeAllListeners('close'); plain.removeAllListeners('timeout');
      plain.setTimeout(0);
      plain.on('error', () => {});
      sock = tlsConnect({ socket: plain, servername: cfg.host, rejectUnauthorized: !cfg.allowSelfSigned });
      sock.setTimeout(20_000);
      attach(sock);
      await new Promise<void>((ok, rej) => { (sock as TLSSocket).once('secureConnect', ok); rejecter = rej; });
      rejecter = null;
      ehlo = await cmd('EHLO vigil.local', '250');
    }
    if (cfg.user) {
      await cmd('AUTH LOGIN', '334');
      await cmd(Buffer.from(cfg.user).toString('base64'), '334');
      await cmd(Buffer.from(cfg.pass).toString('base64'), '235');
    }
    const fromAddr = (cfg.from.match(/<([^>]+)>/)?.[1] ?? cfg.from).trim();
    await cmd(`MAIL FROM:<${fromAddr}>`, '250');
    await cmd(`RCPT TO:<${to}>`, '25');
    await cmd('DATA', '354');
    const boundary = 'vigil-' + randomBytes(8).toString('hex');
    const headers = [
      `From: ${cfg.from}`, `To: ${to}`, `Subject: =?UTF-8?B?${Buffer.from(subject).toString('base64')}?=`,
      `Date: ${new Date().toUTCString()}`, 'MIME-Version: 1.0',
      `Content-Type: multipart/alternative; boundary="${boundary}"`,
    ];
    const part = (type: string, body: string) => `--${boundary}\r\nContent-Type: ${type}; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n${Buffer.from(body).toString('base64').replace(/.{76}/g, '$&\r\n')}\r\n`;
    const message = headers.join('\r\n') + '\r\n\r\n' + part('text/plain', text) + (html ? part('text/html', html) : '') + `--${boundary}--`;
    await cmd(message.replace(/\r\n\./g, '\r\n..') + '\r\n.', '250');
    sock.write('QUIT\r\n');
  } finally {
    sock.end();
  }
}
