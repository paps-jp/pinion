// SPDX-License-Identifier: MIT OR Apache-2.0
//
// Pinion WASM plugins in AssemblyScript (contract v1, docs/plugins/abi-v1.md).
//
//   import { WriteRequest, WriteResponse, onWrite } from "pinion-sdk/assembly";
//   export { pinion_alloc, pinion_hook } from "pinion-sdk/assembly";
//
//   onWrite((r: WriteRequest): WriteResponse =>
//     r.key.endsWith(".exe") ? WriteResponse.deny("no executables") : WriteResponse.allow());
//
// Build: npx asc plugin.ts -o plugin.wasm --runtime incremental --optimize

@external("pinion", "log")
declare function hostLog(level: i32, ptr: usize, len: usize): void;

/** Writes to the Pinion server log (0 debug, 1 info, 2 warn, 3 error). */
export function log(level: i32, msg: string): void {
  const b = String.UTF8.encode(msg);
  hostLog(level, changetype<usize>(b), b.byteLength);
}

// ---------------------------------------------------------------- messages

export class WriteRequest {
  operation: string = "";
  bucket: string = "";
  key: string = "";
  size: i64 = 0;
  contentType: string = "";
  metadata: Map<string, string> = new Map<string, string>();
  tags: Map<string, string> = new Map<string, string>();
  principal: string = "";
  sourceIp: string = "";
  config: Map<string, string> = new Map<string, string>();
}

export class WriteResponse {
  allow: bool = false;
  reason: string = "";
  static allow(): WriteResponse {
    const r = new WriteResponse();
    r.allow = true;
    return r;
  }
  static deny(reason: string): WriteResponse {
    const r = new WriteResponse();
    r.reason = reason;
    return r;
  }
}

export class TransformRequest {
  bucket: string = "";
  key: string = "";
  contentType: string = "";
  metadata: Map<string, string> = new Map<string, string>();
  body: Uint8Array = new Uint8Array(0);
  params: Map<string, string> = new Map<string, string>();
  config: Map<string, string> = new Map<string, string>();
  principal: string = "";
}

export class TransformResponse {
  body: Uint8Array = new Uint8Array(0);
  contentType: string = "";
  error: string = "";
  static ofBody(body: Uint8Array, contentType: string = ""): TransformResponse {
    const r = new TransformResponse();
    r.body = body;
    r.contentType = contentType;
    return r;
  }
  static fail(error: string): TransformResponse {
    const r = new TransformResponse();
    r.error = error;
    return r;
  }
}

export class Event {
  name: string = "";
  bucket: string = "";
  key: string = "";
  size: i64 = 0;
  etag: string = "";
  timeUnixNano: i64 = 0;
  requestId: string = "";
  principal: string = "";
  versionId: string = "";
  sourceIp: string = "";
}

export class EventRequest {
  events: Event[] = [];
  config: Map<string, string> = new Map<string, string>();
}

export class EventResponse {
  error: string = "";
}

// ---------------------------------------------------------------- wire format

class Reader {
  pos: usize;
  constructor(public ptr: usize, public end: usize) {
    this.pos = ptr;
  }
  varint(): u64 {
    let v: u64 = 0;
    let shift: u64 = 0;
    while (true) {
      if (this.pos >= this.end) throw new Error("truncated protobuf message");
      const c = load<u8>(this.pos++);
      v |= (<u64>(c & 0x7f)) << shift;
      if ((c & 0x80) == 0) return v;
      shift += 7;
      if (shift > 63) throw new Error("varint too long");
    }
  }
}

class Field {
  num: i32 = 0;
  value: u64 = 0;
  ptr: usize = 0;
  len: usize = 0;
  str(): string {
    return String.UTF8.decodeUnsafe(this.ptr, this.len);
  }
  bytes(): Uint8Array {
    const out = new Uint8Array(<i32>this.len);
    memory.copy(out.dataStart, this.ptr, this.len);
    return out;
  }
}

function fields(ptr: usize, len: usize): Field[] {
  const r = new Reader(ptr, ptr + len);
  const out: Field[] = [];
  while (r.pos < r.end) {
    const key = r.varint();
    const f = new Field();
    f.num = <i32>(key >> 3);
    const wt = <i32>(key & 7);
    if (wt == 0) {
      f.value = r.varint();
    } else if (wt == 2) {
      const l = <usize>r.varint();
      if (r.pos + l > r.end) throw new Error("truncated protobuf message");
      f.ptr = r.pos;
      f.len = l;
      r.pos += l;
    } else if (wt == 1) {
      r.pos += 8;
    } else if (wt == 5) {
      r.pos += 4;
    } else {
      throw new Error("unsupported wire type");
    }
    out.push(f);
  }
  return out;
}

function mapEntry(f: Field, m: Map<string, string>): void {
  const kv = fields(f.ptr, f.len);
  let k = "";
  let v = "";
  for (let i = 0; i < kv.length; i++) {
    if (kv[i].num == 1) k = kv[i].str();
    else if (kv[i].num == 2) v = kv[i].str();
  }
  m.set(k, v);
}

class Writer {
  buf: u8[] = [];
  varint(v: u64): void {
    while (v >= 0x80) {
      this.buf.push(<u8>(v & 0x7f) | 0x80);
      v >>= 7;
    }
    this.buf.push(<u8>v);
  }
  tag(num: i32, wt: i32): void {
    this.varint(<u64>((num << 3) | wt));
  }
  uint(num: i32, v: u64): void {
    if (v != 0) {
      this.tag(num, 0);
      this.varint(v);
    }
  }
  bytes(num: i32, ptr: usize, len: usize): void {
    if (len == 0) return;
    this.tag(num, 2);
    this.varint(<u64>len);
    for (let i: usize = 0; i < len; i++) this.buf.push(load<u8>(ptr + i));
  }
  str(num: i32, s: string): void {
    const b = String.UTF8.encode(s);
    this.bytes(num, changetype<usize>(b), b.byteLength);
  }
}

// ---------------------------------------------------------------- ABI

let input: usize = 0;
let output: usize = 0;

export function pinion_alloc(n: i32): usize {
  if (input != 0) heap.free(input);
  input = heap.alloc(<usize>max<i32>(n, 1));
  return input;
}

function respond(w: Writer): i64 {
  const n = w.buf.length;
  if (output != 0) heap.free(output);
  output = heap.alloc(<usize>(n + 1));
  for (let i = 0; i < n; i++) store<u8>(output + <usize>i, w.buf[i]);
  return (<i64>output << 32) | <i64>n;
}

let writeFn: ((r: WriteRequest) => WriteResponse) | null = null;
let transformFn: ((r: TransformRequest) => TransformResponse) | null = null;
let eventsFn: ((r: EventRequest) => EventResponse) | null = null;

/** Registers the hook/v1 handler. */
export function onWrite(f: (r: WriteRequest) => WriteResponse): void {
  writeFn = f;
}

/** Registers the transform/v1 handler. */
export function onTransform(f: (r: TransformRequest) => TransformResponse): void {
  transformFn = f;
}

/** Registers the event-target/v1 handler. */
export function onEvents(f: (r: EventRequest) => EventResponse): void {
  eventsFn = f;
}

export function pinion_hook(ptr: usize, len: i32): i64 {
  const req = new WriteRequest();
  const fs = fields(ptr, <usize>len);
  for (let i = 0; i < fs.length; i++) {
    const f = fs[i];
    switch (f.num) {
      case 1: req.operation = f.str(); break;
      case 2: req.bucket = f.str(); break;
      case 3: req.key = f.str(); break;
      case 4: req.size = <i64>f.value; break;
      case 5: req.contentType = f.str(); break;
      case 6: mapEntry(f, req.metadata); break;
      case 7: mapEntry(f, req.tags); break;
      case 8: req.principal = f.str(); break;
      case 9: req.sourceIp = f.str(); break;
      case 10: mapEntry(f, req.config); break;
    }
  }
  const fn = writeFn;
  const res = fn ? fn(req) : WriteResponse.deny("this plugin has no hook/v1 handler");
  const w = new Writer();
  if (res.allow) w.uint(1, 1);
  w.str(2, res.reason);
  return respond(w);
}

export function pinion_transform(ptr: usize, len: i32): i64 {
  const req = new TransformRequest();
  const fs = fields(ptr, <usize>len);
  for (let i = 0; i < fs.length; i++) {
    const f = fs[i];
    switch (f.num) {
      case 1: req.bucket = f.str(); break;
      case 2: req.key = f.str(); break;
      case 3: req.contentType = f.str(); break;
      case 4: mapEntry(f, req.metadata); break;
      case 5: req.body = f.bytes(); break;
      case 6: mapEntry(f, req.params); break;
      case 7: mapEntry(f, req.config); break;
      case 8: req.principal = f.str(); break;
    }
  }
  const fn = transformFn;
  const res = fn ? fn(req) : TransformResponse.fail("this plugin has no transform/v1 handler");
  const w = new Writer();
  w.bytes(1, res.body.dataStart, <usize>res.body.byteLength);
  w.str(2, res.contentType);
  w.str(3, res.error);
  return respond(w);
}

export function pinion_event(ptr: usize, len: i32): i64 {
  const req = new EventRequest();
  const fs = fields(ptr, <usize>len);
  for (let i = 0; i < fs.length; i++) {
    const f = fs[i];
    if (f.num == 1) {
      const ev = new Event();
      const es = fields(f.ptr, f.len);
      for (let j = 0; j < es.length; j++) {
        const g = es[j];
        switch (g.num) {
          case 1: ev.name = g.str(); break;
          case 2: ev.bucket = g.str(); break;
          case 3: ev.key = g.str(); break;
          case 4: ev.size = <i64>g.value; break;
          case 5: ev.etag = g.str(); break;
          case 6: ev.timeUnixNano = <i64>g.value; break;
          case 7: ev.requestId = g.str(); break;
          case 8: ev.principal = g.str(); break;
          case 9: ev.versionId = g.str(); break;
          case 10: ev.sourceIp = g.str(); break;
        }
      }
      req.events.push(ev);
    } else if (f.num == 2) {
      mapEntry(f, req.config);
    }
  }
  const fn = eventsFn;
  const res = fn ? fn(req) : new EventResponse();
  const w = new Writer();
  w.str(1, res.error);
  return respond(w);
}
