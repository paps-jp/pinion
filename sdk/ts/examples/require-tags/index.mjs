// SPDX-License-Identifier: MIT OR Apache-2.0
//
// require-tags: a hook/v1 gRPC plugin that denies uploads without the tags
// listed in config.required (comma-separated), e.g. "project,owner".
import { plugin } from "pinion-sdk";

plugin.setInfo("require-tags", "1.0.0");
plugin.handleWrite((req) => {
  if (req.operation === "CreateMultipartUpload" || req.operation === "PutObject" || req.operation === "CopyObject") {
    const required = (req.config.required ?? "").split(",").map((s) => s.trim()).filter(Boolean);
    const missing = required.filter((t) => !(t in req.tags) || req.tags[t] === "");
    if (missing.length) return plugin.deny("missing required tags: " + missing.join(", ") + " (send x-amz-tagging)");
  }
  return plugin.allow();
});

plugin.main();
