// SPDX-License-Identifier: MIT OR Apache-2.0
//
// A minimal protobuf codec for the messages of
// proto/pinion/plugin/v1/plugin.proto (no dependencies).

class Writer {
  constructor() { this.parts = []; }
  raw(b) { this.parts.push(b); }
  varint(v) {
    let n = BigInt.asUintN(64, BigInt(v));
    const out = [];
    while (n >= 0x80n) { out.push(Number(n & 0x7fn) | 0x80); n >>= 7n; }
    out.push(Number(n));
    this.raw(Buffer.from(out));
  }
  tag(num, wt) { this.varint((num << 3) | wt); }
  uint(num, v) { if (v) { this.tag(num, 0); this.varint(v); } }
  bool(num, v) { if (v) { this.tag(num, 0); this.varint(1); } }
  bytes(num, v) {
    if (v && v.length) { this.tag(num, 2); this.varint(v.length); this.raw(Buffer.from(v)); }
  }
  str(num, v) { if (v) this.bytes(num, Buffer.from(String(v), "utf8")); }
  msg(num, fn) {
    const w = new Writer(); fn(w);
    const b = w.finish(); this.tag(num, 2); this.varint(b.length); this.raw(b);
  }
  map(num, m) {
    if (!m) return;
    for (const k of Object.keys(m).sort()) this.msg(num, (w) => { w.str(1, k); w.str(2, m[k]); });
  }
  finish() { return Buffer.concat(this.parts); }
}

function readVarint(b, pos) {
  let v = 0n, shift = 0n;
  for (;;) {
    if (pos >= b.length) throw new Error("truncated protobuf message");
    const c = b[pos++];
    v |= BigInt(c & 0x7f) << shift;
    if (!(c & 0x80)) return [v, pos];
    shift += 7n;
    if (shift > 63n) throw new Error("varint too long");
  }
}

/** Calls fn(num, value) for each field (value: bigint for varints, Buffer for bytes). */
export function decodeFields(buf, fn) {
  const b = Buffer.from(buf);
  let pos = 0;
  while (pos < b.length) {
    let key;
    [key, pos] = readVarint(b, pos);
    const num = Number(key >> 3n), wt = Number(key & 7n);
    if (wt === 0) {
      let v; [v, pos] = readVarint(b, pos); fn(num, v);
    } else if (wt === 2) {
      let l; [l, pos] = readVarint(b, pos);
      const end = pos + Number(l);
      if (end > b.length) throw new Error("truncated protobuf message");
      fn(num, b.subarray(pos, end)); pos = end;
    } else if (wt === 1) { pos += 8; } else if (wt === 5) { pos += 4; } else {
      throw new Error("unsupported wire type " + wt);
    }
  }
}

const int64 = (v) => Number(BigInt.asIntN(64, v));
const text = (v) => Buffer.from(v).toString("utf8");

function mapEntry(m, v) {
  let k = "", val = "";
  decodeFields(v, (n, x) => { if (n === 1) k = text(x); else if (n === 2) val = text(x); });
  m[k] = val;
}

export const WriteRequest = {
  encode(r) {
    const w = new Writer();
    w.str(1, r.operation); w.str(2, r.bucket); w.str(3, r.key); w.uint(4, r.size ?? 0); w.str(5, r.contentType);
    w.map(6, r.metadata); w.map(7, r.tags); w.str(8, r.principal); w.str(9, r.sourceIp); w.map(10, r.config);
    return w.finish();
  },
  decode(b) {
    const r = { operation: "", bucket: "", key: "", size: 0, contentType: "", metadata: {}, tags: {}, principal: "", sourceIp: "", config: {} };
    decodeFields(b, (n, v) => {
      switch (n) {
        case 1: r.operation = text(v); break;
        case 2: r.bucket = text(v); break;
        case 3: r.key = text(v); break;
        case 4: r.size = int64(v); break;
        case 5: r.contentType = text(v); break;
        case 6: mapEntry(r.metadata, v); break;
        case 7: mapEntry(r.tags, v); break;
        case 8: r.principal = text(v); break;
        case 9: r.sourceIp = text(v); break;
        case 10: mapEntry(r.config, v); break;
      }
    });
    return r;
  },
};

export const WriteResponse = {
  encode(r) { const w = new Writer(); w.bool(1, r.allow); w.str(2, r.reason); return w.finish(); },
  decode(b) {
    const r = { allow: false, reason: "" };
    decodeFields(b, (n, v) => { if (n === 1) r.allow = v !== 0n; else if (n === 2) r.reason = text(v); });
    return r;
  },
};

export const TransformRequest = {
  encode(r) {
    const w = new Writer();
    w.str(1, r.bucket); w.str(2, r.key); w.str(3, r.contentType); w.map(4, r.metadata); w.bytes(5, r.body);
    w.map(6, r.params); w.map(7, r.config); w.str(8, r.principal);
    return w.finish();
  },
  decode(b) {
    const r = { bucket: "", key: "", contentType: "", metadata: {}, body: Buffer.alloc(0), params: {}, config: {}, principal: "" };
    decodeFields(b, (n, v) => {
      switch (n) {
        case 1: r.bucket = text(v); break;
        case 2: r.key = text(v); break;
        case 3: r.contentType = text(v); break;
        case 4: mapEntry(r.metadata, v); break;
        case 5: r.body = Buffer.from(v); break;
        case 6: mapEntry(r.params, v); break;
        case 7: mapEntry(r.config, v); break;
        case 8: r.principal = text(v); break;
      }
    });
    return r;
  },
};

export const TransformResponse = {
  encode(r) { const w = new Writer(); w.bytes(1, r.body); w.str(2, r.contentType); w.str(3, r.error); return w.finish(); },
  decode(b) {
    const r = { body: Buffer.alloc(0), contentType: "", error: "" };
    decodeFields(b, (n, v) => { if (n === 1) r.body = Buffer.from(v); else if (n === 2) r.contentType = text(v); else if (n === 3) r.error = text(v); });
    return r;
  },
};

const eventFields = ["name", "bucket", "key", "size", "etag", "timeUnixNano", "requestId", "principal", "versionId", "sourceIp"];

export const EventRequest = {
  encode(r) {
    const w = new Writer();
    for (const e of r.events ?? []) {
      w.msg(1, (x) => {
        eventFields.forEach((f, i) => (f === "size" || f === "timeUnixNano" ? x.uint(i + 1, e[f] ?? 0) : x.str(i + 1, e[f])));
      });
    }
    w.map(2, r.config);
    return w.finish();
  },
  decode(b) {
    const r = { events: [], config: {} };
    decodeFields(b, (n, v) => {
      if (n === 1) {
        const e = { name: "", bucket: "", key: "", size: 0, etag: "", timeUnixNano: 0, requestId: "", principal: "", versionId: "", sourceIp: "" };
        decodeFields(v, (m, x) => {
          const f = eventFields[m - 1];
          if (!f) return;
          e[f] = f === "size" || f === "timeUnixNano" ? int64(x) : text(x);
        });
        r.events.push(e);
      } else if (n === 2) mapEntry(r.config, v);
    });
    return r;
  },
};

export const EventResponse = {
  encode(r) { const w = new Writer(); w.str(1, r.error); return w.finish(); },
  decode(b) { const r = { error: "" }; decodeFields(b, (n, v) => { if (n === 1) r.error = text(v); }); return r; },
};

export const GenerateKeyRequest = {
  encode(r) { const w = new Writer(); w.str(1, r.keyId); w.bytes(2, r.context); return w.finish(); },
  decode(b) {
    const r = { keyId: "", context: Buffer.alloc(0) };
    decodeFields(b, (n, v) => { if (n === 1) r.keyId = text(v); else if (n === 2) r.context = Buffer.from(v); });
    return r;
  },
};

export const GenerateKeyResponse = {
  encode(r) { const w = new Writer(); w.bytes(1, r.plaintext); w.bytes(2, r.ciphertext); return w.finish(); },
  decode(b) {
    const r = { plaintext: Buffer.alloc(0), ciphertext: Buffer.alloc(0) };
    decodeFields(b, (n, v) => { if (n === 1) r.plaintext = Buffer.from(v); else if (n === 2) r.ciphertext = Buffer.from(v); });
    return r;
  },
};

export const DecryptRequest = {
  encode(r) { const w = new Writer(); w.str(1, r.keyId); w.bytes(2, r.ciphertext); w.bytes(3, r.context); return w.finish(); },
  decode(b) {
    const r = { keyId: "", ciphertext: Buffer.alloc(0), context: Buffer.alloc(0) };
    decodeFields(b, (n, v) => {
      if (n === 1) r.keyId = text(v); else if (n === 2) r.ciphertext = Buffer.from(v); else if (n === 3) r.context = Buffer.from(v);
    });
    return r;
  },
};

export const DecryptResponse = {
  encode(r) { const w = new Writer(); w.bytes(1, r.plaintext); return w.finish(); },
  decode(b) { const r = { plaintext: Buffer.alloc(0) }; decodeFields(b, (n, v) => { if (n === 1) r.plaintext = Buffer.from(v); }); return r; },
};

export const InfoResponse = {
  encode(r) { const w = new Writer(); w.str(1, r.name); w.str(2, r.version); for (const a of r.apis ?? []) w.str(3, a); return w.finish(); },
  decode(b) {
    const r = { name: "", version: "", apis: [] };
    decodeFields(b, (n, v) => { if (n === 1) r.name = text(v); else if (n === 2) r.version = text(v); else if (n === 3) r.apis.push(text(v)); });
    return r;
  },
};
