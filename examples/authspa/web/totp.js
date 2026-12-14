// A demo authenticator: RFC 6238 TOTP (HMAC-SHA1, 30 s, 6 digits), which is
// what auth/webapi uses by default. It lets this page finish two-factor
// enrollment and sign-in without a phone. A real app never holds the secret
// in the page: the user's authenticator app does.

const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';

function base32decode(text) {
  let bits = '';
  for (const ch of text.replace(/=+$/, '').toUpperCase()) {
    bits += ALPHABET.indexOf(ch).toString(2).padStart(5, '0');
  }
  const out = new Uint8Array(Math.floor(bits.length / 8));
  for (let i = 0; i < out.length; i++) out[i] = parseInt(bits.slice(i * 8, i * 8 + 8), 2);
  return out;
}

// totp returns the code of a base32 secret at a time given in milliseconds.
export async function totp(secret, at = Date.now()) {
  const key = await crypto.subtle.importKey('raw', base32decode(secret), { name: 'HMAC', hash: 'SHA-1' }, false, ['sign']);
  const counter = new DataView(new ArrayBuffer(8));
  counter.setBigUint64(0, BigInt(Math.floor(at / 30000)));
  const mac = new DataView(await crypto.subtle.sign('HMAC', key, counter));
  const offset = mac.getUint8(19) & 15;
  const value = mac.getUint32(offset) & 0x7fffffff;
  return String(value % 1000000).padStart(6, '0');
}
