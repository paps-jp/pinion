// SPDX-License-Identifier: MIT OR Apache-2.0
//
// as-key-guard: a hook/v1 WASM plugin in AssemblyScript that only allows
// keys under the prefixes listed in config.prefixes (comma-separated).
import { WriteRequest, WriteResponse, onWrite, log } from "../../assembly/index";
export { pinion_alloc, pinion_hook } from "../../assembly/index";

function decide(r: WriteRequest): WriteResponse {
  const list = r.config.has("prefixes") ? r.config.get("prefixes") : "";
  const prefixes = list.split(",");
  for (let i = 0; i < prefixes.length; i++) {
    const p = prefixes[i].trim();
    if (p.length > 0 && r.key.startsWith(p)) return WriteResponse.allow();
  }
  log(1, "denied " + r.bucket + "/" + r.key);
  return WriteResponse.deny("keys must start with one of: " + list);
}

onWrite(decide);
