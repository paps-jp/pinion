// SPDX-License-Identifier: MIT OR Apache-2.0
//
// A client for Pinion's admin API (/pinion/admin/v1, docs/api/admin-v1.json),
// signed with AWS Signature Version 4. Uses only node:crypto and fetch.

import { createHash, createHmac } from "node:crypto";

const sha256 = (b) => createHash("sha256").update(b).digest("hex");
const hmac = (k, s) => createHmac("sha256", k).update(s).digest();

function uriEncode(s, encodeSlash) {
  let out = "";
  for (const b of Buffer.from(s, "utf8")) {
    const c = String.fromCharCode(b);
    if (/[A-Za-z0-9\-_.~]/.test(c) || (c === "/" && !encodeSlash)) out += c;
    else out += "%" + b.toString(16).toUpperCase().padStart(2, "0");
  }
  return out;
}

/**
 * Signs a request (SigV4) and returns the headers to send.
 * @param {{method:string, url:string|URL, headers?:Record<string,string>, body?:Buffer|string}} req
 */
export function signV4(req, { accessKey, secretKey, sessionToken, region = "us-east-1", service = "s3", date = new Date() }) {
  const u = new URL(req.url);
  const body = req.body === undefined ? Buffer.alloc(0) : Buffer.from(req.body);
  const amzDate = date.toISOString().replace(/[-:]/g, "").replace(/\.\d{3}/, "");
  const day = amzDate.slice(0, 8);
  const payload = sha256(body);
  const headers = { ...(req.headers ?? {}), "x-amz-date": amzDate };
  if (service === "s3") headers["x-amz-content-sha256"] = payload;
  if (sessionToken) headers["x-amz-security-token"] = sessionToken;
  const canon = { host: u.host };
  for (const [k, v] of Object.entries(headers)) {
    const lk = k.toLowerCase();
    if (lk.startsWith("x-amz-") || lk === "content-type") canon[lk] = String(v).trim();
  }
  const names = Object.keys(canon).sort();
  const query = [...u.searchParams.entries()]
    .map(([k, v]) => [uriEncode(k, true), uriEncode(v, true)])
    .sort((a, b) => (a[0] === b[0] ? (a[1] < b[1] ? -1 : 1) : a[0] < b[0] ? -1 : 1))
    .map(([k, v]) => k + "=" + v)
    .join("&");
  const path = uriEncode(decodeURIComponent(u.pathname || "/"), false);
  const canonical = [req.method, path, query, names.map((n) => n + ":" + canon[n] + "\n").join(""), names.join(";"), payload].join("\n");
  const scope = `${day}/${region}/${service}/aws4_request`;
  const sts = ["AWS4-HMAC-SHA256", amzDate, scope, sha256(canonical)].join("\n");
  let k = hmac("AWS4" + secretKey, day);
  k = hmac(k, region);
  k = hmac(k, service);
  k = hmac(k, "aws4_request");
  const sig = createHmac("sha256", k).update(sts).digest("hex");
  headers.authorization = `AWS4-HMAC-SHA256 Credential=${accessKey}/${scope}, SignedHeaders=${names.join(";")}, Signature=${sig}`;
  return headers;
}

export class AdminError extends Error {
  constructor(status, code, message, hint) {
    super(`${code}: ${message}${hint ? " (hint: " + hint + ")" : ""}`);
    this.status = status; this.code = code; this.hint = hint;
  }
}

export class AdminClient {
  /** @param {{endpoint:string, accessKey:string, secretKey:string, sessionToken?:string, region?:string}} opts */
  constructor(opts) {
    this.opts = { region: "us-east-1", ...opts, endpoint: opts.endpoint.replace(/\/+$/, "") };
  }

  /** Calls the admin API; path is relative to /pinion/admin/v1. */
  async request(method, path, body) {
    const url = this.opts.endpoint + "/pinion/admin/v1" + path;
    const raw = body === undefined ? undefined : Buffer.from(JSON.stringify(body));
    const headers = signV4({ method, url, body: raw, headers: raw ? { "content-type": "application/json" } : {} }, this.opts);
    const res = await fetch(url, { method, headers, body: raw });
    const text = await res.text();
    if (!res.ok) {
      let e = {};
      try { e = JSON.parse(text).error ?? {}; } catch { /* not JSON */ }
      throw new AdminError(res.status, e.code ?? String(res.status), e.message ?? text, e.hint);
    }
    return text ? JSON.parse(text) : null;
  }

  info() { return this.request("GET", "/info"); }

  /** Metadata search, e.g. `tag.project=x AND size>1GB AND modified<7d`. */
  search(query, { bucket, limit, after } = {}) {
    const q = new URLSearchParams({ q: query });
    if (bucket) q.set("bucket", bucket);
    if (limit) q.set("limit", String(limit));
    if (after) q.set("after", after);
    return this.request("GET", "/search?" + q);
  }

  async approvals(status) {
    return (await this.request("GET", "/approvals" + (status ? "?status=" + encodeURIComponent(status) : ""))).approvals;
  }

  decide(id, approve) { return this.request("POST", `/approvals/${encodeURIComponent(id)}/${approve ? "approve" : "reject"}`); }

  async plugins() { return (await this.request("GET", "/plugins")).plugins; }

  reloadPlugin(name) { return this.request("POST", "/plugins/reload" + (name ? "?name=" + encodeURIComponent(name) : "")); }
}
