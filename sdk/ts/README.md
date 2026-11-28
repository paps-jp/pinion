# pinion-sdk (Node.js)

Plain ESM JavaScript with TypeScript types, no dependencies, Node.js 20+.

## gRPC plugins

```js
import { plugin } from "pinion-sdk";

plugin.handleWrite(async (req) =>
  req.key.endsWith(".exe") ? plugin.deny("executables are not allowed") : plugin.allow());

plugin.main();
```

```yaml
# pinion-plugin.yaml
runtime: grpc
entry: node
args: [index.mjs]
```

Handlers: `handleWrite` (hook/v1), `handleTransform` (transform/v1), `handleEvents` (event-target/v1), `handleKMS({ generateKey, decrypt })` (kms/v1). An exception in a handler becomes a denial or an error response.

## WASM plugins in AssemblyScript

```ts
import { WriteRequest, WriteResponse, onWrite } from "pinion-sdk/assembly";
export { pinion_alloc, pinion_hook } from "pinion-sdk/assembly";

onWrite((r: WriteRequest): WriteResponse =>
  r.key.endsWith(".exe") ? WriteResponse.deny("no executables") : WriteResponse.allow());
```

```sh
npx asc plugin.ts -o plugin.wasm --runtime incremental --optimize
```

Also `onTransform` / `pinion_transform` and `onEvents` / `pinion_event`.

## Admin API

```js
import { AdminClient } from "pinion-sdk";
const c = new AdminClient({ endpoint: "https://pinion.example.com:9000", accessKey, secretKey });
const { objects } = await c.search("tag.project=x AND modified<7d");
```

`signV4()` signs any request with AWS Signature Version 4.

## Webhook hooks

```js
import http from "node:http";
import { webhookHook } from "pinion-sdk";
http.createServer(webhookHook((w) => ({ allow: !w.key.endsWith(".tmp") }), { token: process.env.TOKEN })).listen(8080);
// PINION_HOOK_PUT_ENDPOINT=http://host:8080 PINION_HOOK_PUT_AUTH_TOKEN=... pinion server /data
```

Tests: `npm test`.
