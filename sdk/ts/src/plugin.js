// SPDX-License-Identifier: MIT OR Apache-2.0
//
// gRPC plugins for Pinion in Node.js (contract v1, docs/plugins/abi-v1.md):
// register handlers, then call plugin.main(). Pinion starts the script,
// reads the handshake line and calls it over h2c with a bearer token.

import http2 from "node:http2";
import { timingSafeEqual } from "node:crypto";
import * as pb from "./proto.js";

const handlers = {};
const info = { name: "plugin", version: "0.0.0", apis: [] };

function addAPI(a) { if (!info.apis.includes(a)) info.apis.push(a); }

const GRPC = { OK: 0, INVALID_ARGUMENT: 3, UNIMPLEMENTED: 12, INTERNAL: 13, UNAUTHENTICATED: 16 };

const methods = {
  "/pinion.plugin.v1.Plugin/BeforeWrite": async (req) => {
    if (!handlers.write) return null;
    try {
      return pb.WriteResponse.encode((await handlers.write(pb.WriteRequest.decode(req))) ?? { allow: false });
    } catch (e) {
      return pb.WriteResponse.encode({ allow: false, reason: "plugin error: " + (e?.message ?? e) });
    }
  },
  "/pinion.plugin.v1.Plugin/Transform": async (req) => {
    if (!handlers.transform) return null;
    try {
      const r = (await handlers.transform(pb.TransformRequest.decode(req))) ?? {};
      return pb.TransformResponse.encode({ ...r, body: r.body === undefined ? undefined : Buffer.from(r.body) });
    } catch (e) {
      return pb.TransformResponse.encode({ error: "plugin error: " + (e?.message ?? e) });
    }
  },
  "/pinion.plugin.v1.Plugin/OnEvents": async (req) => {
    if (!handlers.events) return null;
    try {
      return pb.EventResponse.encode((await handlers.events(pb.EventRequest.decode(req))) ?? {});
    } catch (e) {
      return pb.EventResponse.encode({ error: "plugin error: " + (e?.message ?? e) });
    }
  },
  "/pinion.plugin.v1.Plugin/GenerateKey": async (req) => {
    if (!handlers.kms) return null;
    return pb.GenerateKeyResponse.encode(await handlers.kms.generateKey(pb.GenerateKeyRequest.decode(req)));
  },
  "/pinion.plugin.v1.Plugin/Decrypt": async (req) => {
    if (!handlers.kms) return null;
    return pb.DecryptResponse.encode(await handlers.kms.decrypt(pb.DecryptRequest.decode(req)));
  },
  "/pinion.plugin.v1.Plugin/Info": async () => pb.InfoResponse.encode(info),
  "/grpc.health.v1.Health/Check": async () => Buffer.from([8, 1]),
};

function frame(msg) {
  const h = Buffer.alloc(5);
  h.writeUInt32BE(msg.length, 1);
  return Buffer.concat([h, msg]);
}

function unframe(buf) {
  if (buf.length < 5) return Buffer.alloc(0);
  const n = buf.readUInt32BE(1);
  return buf.subarray(5, 5 + n);
}

/** The HTTP/2 stream handler of a plugin (exported for tests). */
export function createHandler(token) {
  const want = Buffer.from("Bearer " + token);
  return (stream, headers) => {
    const fail = (code, msg) => {
      stream.respond({ ":status": 200, "content-type": "application/grpc", "grpc-status": String(code), "grpc-message": encodeURIComponent(msg) }, { endStream: true });
    };
    const got = Buffer.from(String(headers.authorization ?? ""));
    if (!token || got.length !== want.length || !timingSafeEqual(got, want)) {
      fail(GRPC.UNAUTHENTICATED, "bad token");
      return;
    }
    const chunks = [];
    stream.on("data", (c) => chunks.push(c));
    stream.on("end", async () => {
      const m = methods[headers[":path"]];
      if (!m) return fail(GRPC.UNIMPLEMENTED, "unknown method " + headers[":path"]);
      let res;
      try {
        res = await m(unframe(Buffer.concat(chunks)));
      } catch (e) {
        return fail(GRPC.INTERNAL, String(e?.message ?? e));
      }
      if (res === null) return fail(GRPC.UNIMPLEMENTED, "no handler for " + headers[":path"]);
      stream.respond({ ":status": 200, "content-type": "application/grpc" }, { waitForTrailers: true });
      stream.on("wantTrailers", () => stream.sendTrailers({ "grpc-status": "0", "grpc-message": "" }));
      stream.end(frame(res));
    });
  };
}

export const plugin = {
  /** Decision helpers for handleWrite. */
  allow: () => ({ allow: true, reason: "" }),
  deny: (reason) => ({ allow: false, reason }),
  /** Registers the hook/v1 handler: (WriteRequest) => WriteResponse. */
  handleWrite(fn) { handlers.write = fn; addAPI("hook/v1"); },
  /** Registers the transform/v1 handler: (TransformRequest) => TransformResponse. */
  handleTransform(fn) { handlers.transform = fn; addAPI("transform/v1"); },
  /** Registers the event-target/v1 handler: (EventRequest) => EventResponse. */
  handleEvents(fn) { handlers.events = fn; addAPI("event-target/v1"); },
  /** Registers the kms/v1 handlers { generateKey, decrypt }. */
  handleKMS(h) { handlers.kms = h; addAPI("kms/v1"); },
  setInfo(name, version) { info.name = name; info.version = version; },
  /** Writes to the Pinion server log (through stderr). */
  log(level, msg) { process.stderr.write(String(level).toUpperCase() + " " + msg + "\n"); },
  /** Serves the plugin; Pinion starts the script with PINION_PLUGIN_PROTOCOL=1. */
  main() {
    if (process.env.PINION_PLUGIN_PROTOCOL !== "1") {
      process.stderr.write("This is a Pinion plugin: Pinion starts it (runtime: grpc in pinion-plugin.yaml).\n");
      process.exit(2);
    }
    return serve(process.env.PINION_PLUGIN_TOKEN ?? "", (line) => process.stdout.write(line));
  },
};

/** Listens on loopback, writes the handshake line and serves (exported for tests). */
export function serve(token, writeLine) {
  const server = http2.createServer();
  server.on("stream", createHandler(token));
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const { port } = server.address();
      writeLine(`pinion-plugin|1|tcp|127.0.0.1:${port}\n`);
      resolve(server);
    });
  });
}
