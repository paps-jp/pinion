// SPDX-License-Identifier: MIT OR Apache-2.0
//
// slack-notify: an event-target/v1 gRPC plugin that posts bucket events to
// a Slack incoming webhook. The URL comes from the SLACK_WEBHOOK_URL
// environment variable (listed under permissions.secrets); without it the
// events are only logged (dry run).
import { plugin } from "pinion-sdk";

plugin.setInfo("slack-notify", "1.0.0");
plugin.handleEvents(async (req) => {
  const lines = req.events.map((e) => `• ${e.name.replace(/^s3:/, "")} \`${e.bucket}/${e.key}\`${e.size ? ` (${e.size} bytes)` : ""}`);
  const text = (req.config.prefix ? req.config.prefix + "\n" : "") + lines.join("\n");
  const url = process.env.SLACK_WEBHOOK_URL;
  if (!url) {
    plugin.log("info", "dry run (no SLACK_WEBHOOK_URL): " + text);
    return {};
  }
  const res = await fetch(url, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ text }) });
  if (!res.ok) return { error: `Slack answered HTTP ${res.status}` }; // retried by Pinion
  return {};
});

plugin.main();
