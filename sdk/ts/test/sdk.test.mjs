// SPDX-License-Identifier: MIT OR Apache-2.0
import { test } from "node:test";
import assert from "node:assert/strict";
import http2 from "node:http2";
import http from "node:http";
import { plugin, serve, signV4, AdminClient, webhookHook, messages } from "../src/index.js";

test("messages round-trip", () => {
  const w = { operation: "PutObject", bucket: "b", key: "k", size: -1, contentType: "text/plain", metadata: { owner: "a" }, tags: { t: "1" }, principal: "p", sourceIp: "1.2.3.4", config: { max: "10" } };
  assert.deepEqual(messages.WriteRequest.decode(messages.WriteRequest.encode(w)), w);
  const e = { events: [{ name: "s3:ObjectCreated:Put", bucket: "b", key: "x", size: 3, etag: "", timeUnixNano: 1700000000000000000, requestId: "", principal: "", versionId: "", sourceIp: "" }], config: {} };
  assert.deepEqual(messages.EventRequest.decode(messages.EventRequest.encode(e)), e);
  assert.throws(() => messages.WriteRequest.decode(Buffer.from([0x1a, 0x05, 0x61])));
});

test("SigV4 matches the AWS get-vanilla vector", () => {
  const h = signV4({ method: "GET", url: "https://example.amazonaws.com/" }, {
    accessKey: "AKIDEXAMPLE", secretKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", service: "service",
    date: new Date(Date.UTC(2015, 7, 30, 12, 36, 0)),
  });
  assert.equal(h.authorization, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31");
});

function call(addr, method, token, body) {
  return new Promise((resolve, reject) => {
    const c = http2.connect("http://" + addr);
    const h = Buffer.alloc(5);
    h.writeUInt32BE(body.length, 1);
    const req = c.request({ ":method": "POST", ":path": method, "content-type": "application/grpc", authorization: "Bearer " + token });
    const chunks = [];
    let status;
    req.on("response", (hd) => { if (hd["grpc-status"] !== undefined) status = hd["grpc-status"]; });
    req.on("trailers", (t) => { status = t["grpc-status"]; });
    req.on("data", (d) => chunks.push(d));
    req.on("end", () => { c.close(); const b = Buffer.concat(chunks); resolve({ status, body: b.length >= 5 ? b.subarray(5) : b }); });
    req.on("error", reject);
    req.end(Buffer.concat([h, body]));
  });
}

test("gRPC plugin server", async () => {
  plugin.setInfo("guard", "1.0.0");
  plugin.handleWrite(async (r) => (r.key.endsWith(".exe") ? plugin.deny("no executables") : r.key === "throw" ? (() => { throw new Error("boom"); })() : plugin.allow()));
  let line = "";
  const server = await serve("tok", (l) => { line += l; });
  assert.match(line, /^pinion-plugin\|1\|tcp\|127\.0\.0\.1:\d+\n$/);
  const addr = line.trim().split("|")[3];
  let r = await call(addr, "/pinion.plugin.v1.Plugin/BeforeWrite", "tok", messages.WriteRequest.encode({ key: "a.exe" }));
  assert.equal(r.status, "0");
  assert.deepEqual(messages.WriteResponse.decode(r.body), { allow: false, reason: "no executables" });
  r = await call(addr, "/pinion.plugin.v1.Plugin/BeforeWrite", "tok", messages.WriteRequest.encode({ key: "throw" }));
  assert.match(messages.WriteResponse.decode(r.body).reason, /boom/);
  r = await call(addr, "/pinion.plugin.v1.Plugin/BeforeWrite", "wrong", Buffer.alloc(0));
  assert.equal(r.status, "16");
  r = await call(addr, "/pinion.plugin.v1.Plugin/Transform", "tok", Buffer.alloc(0));
  assert.equal(r.status, "12");
  r = await call(addr, "/pinion.plugin.v1.Plugin/Info", "tok", Buffer.alloc(0));
  assert.deepEqual(messages.InfoResponse.decode(r.body), { name: "guard", version: "1.0.0", apis: ["hook/v1"] });
  server.close();
});

test("admin client signs and parses errors", async () => {
  const srv = http.createServer((req, res) => {
    if (!String(req.headers.authorization).startsWith("AWS4-HMAC-SHA256 Credential=ak/")) return res.writeHead(403).end();
    if (req.url.startsWith("/pinion/admin/v1/search?q=tag.a%3Db")) {
      return res.writeHead(200).end(JSON.stringify({ objects: [{ bucket: "b", key: "k", size: 1 }], scanned: 2, truncated: false }));
    }
    res.writeHead(400).end(JSON.stringify({ error: { code: "InvalidQuery", message: "bad", hint: "fix it" } }));
  });
  await new Promise((r) => srv.listen(0, "127.0.0.1", r));
  const c = new AdminClient({ endpoint: `http://127.0.0.1:${srv.address().port}`, accessKey: "ak", secretKey: "sk" });
  const res = await c.search("tag.a=b");
  assert.equal(res.objects[0].key, "k");
  await assert.rejects(c.search("nope"), (e) => e.code === "InvalidQuery" && /fix it/.test(e.message));
  srv.close();
});

test("webhook hook helper", async () => {
  const srv = http.createServer(webhookHook((w) => (w.key.endsWith(".tmp") ? { allow: false, reason: "no temp files" } : { allow: true }), { token: "t" }));
  await new Promise((r) => srv.listen(0, "127.0.0.1", r));
  const url = `http://127.0.0.1:${srv.address().port}`;
  let res = await fetch(url, { method: "POST", headers: { authorization: "Bearer t" }, body: JSON.stringify({ key: "a.tmp" }) });
  assert.deepEqual(await res.json(), { allow: false, reason: "no temp files" });
  res = await fetch(url, { method: "POST", body: "{}" });
  assert.equal(res.status, 401);
  srv.close();
});
