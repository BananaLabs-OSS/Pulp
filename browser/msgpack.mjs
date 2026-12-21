// Small deterministic MessagePack codec for browser-hosted Pulp boundaries.
// It intentionally covers Pulp's ordinary data model, not extension types.

const encoder = new TextEncoder();
const decoder = new TextDecoder();

export function encode(value) {
  const out = [];
  const byte = (v) => out.push(v & 255);
  const uint = (tag, v, bytes) => {
    byte(tag);
    let n = BigInt(v);
    for (let shift = BigInt((bytes - 1) * 8); shift >= 0n; shift -= 8n) byte(Number((n >> shift) & 255n));
  };
  const write = (v) => {
    if (v === null || v === undefined) return byte(0xc0);
    if (v === false) return byte(0xc2);
    if (v === true) return byte(0xc3);
    if (typeof v === 'number' || typeof v === 'bigint') {
      if (typeof v === 'number' && !Number.isInteger(v)) {
        byte(0xcb); const b = new ArrayBuffer(8); new DataView(b).setFloat64(0, v); out.push(...new Uint8Array(b)); return;
      }
      const n = BigInt(v);
      if (n >= 0n && n <= 127n) return byte(Number(n));
      if (n >= -32n && n < 0n) return byte(Number(256n + n));
      if (n >= 0n && n <= 255n) return uint(0xcc, n, 1);
      if (n >= 0n && n <= 65535n) return uint(0xcd, n, 2);
      if (n >= 0n && n <= 4294967295n) return uint(0xce, n, 4);
      if (n >= 0n) return uint(0xcf, n, 8);
      if (n >= -128n) return uint(0xd0, BigInt.asUintN(8, n), 1);
      if (n >= -32768n) return uint(0xd1, BigInt.asUintN(16, n), 2);
      if (n >= -2147483648n) return uint(0xd2, BigInt.asUintN(32, n), 4);
      return uint(0xd3, BigInt.asUintN(64, n), 8);
    }
    if (typeof v === 'string') {
      const raw = encoder.encode(v), n = raw.length;
      if (n < 32) byte(0xa0 | n); else if (n < 256) uint(0xd9, n, 1); else if (n < 65536) uint(0xda, n, 2); else uint(0xdb, n, 4);
      out.push(...raw); return;
    }
    if (v instanceof Uint8Array) {
      const n = v.length;
      if (n < 256) uint(0xc4, n, 1); else if (n < 65536) uint(0xc5, n, 2); else uint(0xc6, n, 4);
      out.push(...v); return;
    }
    if (Array.isArray(v)) {
      const n = v.length;
      if (n < 16) byte(0x90 | n); else if (n < 65536) uint(0xdc, n, 2); else uint(0xdd, n, 4);
      for (const item of v) write(item); return;
    }
    if (typeof v === 'object') {
      const entries = Object.entries(v).filter(([, item]) => item !== undefined).sort(([a], [b]) => a.localeCompare(b));
      const n = entries.length;
      if (n < 16) byte(0x80 | n); else if (n < 65536) uint(0xde, n, 2); else uint(0xdf, n, 4);
      for (const [key, item] of entries) { write(key); write(item); } return;
    }
    throw new TypeError(`unsupported MessagePack value ${typeof v}`);
  };
  write(value);
  return Uint8Array.from(out);
}

export function decode(bytes) {
  const d = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength); let at = 0;
  const take = (n) => { const start = at; at += n; if (at > bytes.length) throw new Error('truncated MessagePack'); return start; };
  const unsigned = (n) => { const start = take(n); let v = 0n; for (let i = 0; i < n; i++) v = (v << 8n) | BigInt(bytes[start + i]); return v; };
  const number = (v) => v <= BigInt(Number.MAX_SAFE_INTEGER) && v >= BigInt(Number.MIN_SAFE_INTEGER) ? Number(v) : v;
  const read = () => {
    const tag = bytes[take(1)];
    if (tag <= 0x7f) return tag;
    if (tag >= 0xe0) return tag - 256;
    if ((tag & 0xe0) === 0xa0) return text(tag & 31);
    if ((tag & 0xf0) === 0x90) return array(tag & 15);
    if ((tag & 0xf0) === 0x80) return map(tag & 15);
    switch (tag) {
      case 0xc0: return null; case 0xc2: return false; case 0xc3: return true;
      case 0xc4: return binary(Number(unsigned(1))); case 0xc5: return binary(Number(unsigned(2))); case 0xc6: return binary(Number(unsigned(4)));
      case 0xcb: { const start = take(8); return d.getFloat64(start); }
      case 0xcc: return Number(unsigned(1)); case 0xcd: return Number(unsigned(2)); case 0xce: return Number(unsigned(4)); case 0xcf: return number(unsigned(8));
      case 0xd0: return Number(BigInt.asIntN(8, unsigned(1))); case 0xd1: return Number(BigInt.asIntN(16, unsigned(2)));
      case 0xd2: return Number(BigInt.asIntN(32, unsigned(4))); case 0xd3: return number(BigInt.asIntN(64, unsigned(8)));
      case 0xd9: return text(Number(unsigned(1))); case 0xda: return text(Number(unsigned(2))); case 0xdb: return text(Number(unsigned(4)));
      case 0xdc: return array(Number(unsigned(2))); case 0xdd: return array(Number(unsigned(4)));
      case 0xde: return map(Number(unsigned(2))); case 0xdf: return map(Number(unsigned(4)));
      default: throw new Error(`unsupported MessagePack tag 0x${tag.toString(16)}`);
    }
  };
  const text = (n) => { const start = take(n); return decoder.decode(bytes.subarray(start, start + n)); };
  const binary = (n) => { const start = take(n); return bytes.slice(start, start + n); };
  const array = (n) => Array.from({ length: n }, read);
  const map = (n) => { const result = {}; for (let i = 0; i < n; i++) result[read()] = read(); return result; };
  const result = read();
  if (at !== bytes.length) throw new Error('trailing MessagePack data');
  return result;
}

