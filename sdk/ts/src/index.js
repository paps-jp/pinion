// SPDX-License-Identifier: MIT OR Apache-2.0
//
// Pinion SDK for Node.js: gRPC plugins, the admin API and webhook hooks.
// No dependencies (node:http2, node:crypto, fetch).

export { plugin, serve, createHandler } from "./plugin.js";
export { AdminClient, AdminError, signV4 } from "./admin.js";
export * as messages from "./proto.js";

/**
 * Returns a node:http request listener for a webhook hook
 * (PINION_HOOK_PUT_ENDPOINT): Pinion POSTs the write as JSON and expects
 * {"allow": bool, "reason": string}.
 * @param {(req: object) => Promise<{allow:boolean, reason?:string}> | {allow:boolean, reason?:string}} decide
 * @param {{token?: string}} [opts] expected bearer token (PINION_HOOK_PUT_AUTH_TOKEN)
 */
export function webhookHook(decide, opts = {}) {
  return (req, res) => {
    if (opts.token && req.headers.authorization !== "Bearer " + opts.token) {
      res.writeHead(401).end();
      return;
    }
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", async () => {
      let out;
      try {
        out = await decide(JSON.parse(Buffer.concat(chunks).toString("utf8") || "{}"));
      } catch (e) {
        out = { allow: false, reason: "hook error: " + (e?.message ?? e) };
      }
      res.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({ allow: !!out?.allow, reason: out?.reason ?? "" }));
    });
  };
}
