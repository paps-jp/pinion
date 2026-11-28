// SPDX-License-Identifier: MIT OR Apache-2.0
// Pinion Console: plain JavaScript, no build step. All text is inserted with
// textContent (never innerHTML) so object keys cannot inject markup.
"use strict";

const I18N = {
  ja: {
    "nav.buckets": "バケット", "nav.setup": "セットアップ", "nav.protection": "保護レベル", "nav.users": "ユーザー", "nav.approvals": "承認",
    "search.placeholder": "検索（例：tag.project=x size>1MB modified<7d key^logs/）", "search.button": "検索", "search.clear": "クリア",
    "search.results": "{n} 件（{s} 件を調べました）", "search.more": "さらに表示",
    "approvals.title": "AI エージェントの書き込みの承認", "approvals.none": "承認待ちの依頼はありません。", "approvals.approve": "承認して実行", "approvals.reject": "却下",
    "approvals.hint": "pinion mcp --allow-write で動く AI エージェントの書き込みは、ここで承認するまで実行されません。承認すると、エージェント自身の権限で実行されます。",
    "approvals.all": "すべて表示", "approvals.pending": "承認待ちのみ", "approvals.confirm": "{s}\n\nこの操作を実行しますか？",
    "col.requester": "依頼者", "col.summary": "内容", "col.expires": "期限",
    logout: "ログアウト", "login.title": "Pinion にサインイン", "login.ak": "アクセスキー", "login.sk": "シークレットキー",
    "login.submit": "サインイン", "login.hint": "サーバー起動時に表示された root の鍵か、IAM ユーザーの鍵を使います。", "login.sso": "シングルサインオン（OpenID）でサインイン", "login.or": "または",
    "buckets.title": "バケット", "buckets.empty": "バケットがまだありません。", "buckets.setup": "セットアップウィザードで作成する",
    "col.name": "名前", "col.created": "作成日", "col.versioning": "バージョニング", "col.trash": "ゴミ箱", "col.public": "公開",
    "col.size": "サイズ", "col.modified": "更新日時", "col.version": "バージョン", "col.status": "状態", "col.policies": "ポリシー",
    on: "有効", off: "無効", suspended: "一時停止", public: "公開", private: "非公開", days: "{n} 日",
    "create.title": "バケットを作成", "create.name": "バケット名", "create.template": "用途", "create.submit": "作成",
    "create.done": "バケット {name} を作成しました",
    delete: "削除", download: "ダウンロード", versions: "履歴", upload: "アップロード", refresh: "再読み込み",
    "confirm.bucket": "バケット {name} を削除しますか？（空のバケットだけ削除できます）",
    "confirm.object": "{key} を削除しますか？", "confirm.version": "バージョン {v} を完全に削除しますか？元に戻せません。",
    "confirm.user": "ユーザー {name} を削除しますか？",
    "objects.empty": "オブジェクトはありません。", "objects.drop": "ここにファイルをドロップするか、",
    "objects.choose": "ファイルを選ぶ", "objects.uploading": "{n} 件をアップロード中…", "objects.uploaded": "{n} 件をアップロードしました",
    "objects.truncated": "件数が多いため、一部だけを表示しています。prefix で絞り込んでください。",
    "objects.deleted": "削除しました", "objects.marker": "削除マーカー", "objects.latest": "最新",
    "trash.title": "ゴミ箱", "trash.desc": "削除・上書きしたデータを指定した日数だけ残します（バージョニングを有効にします）。",
    "trash.apply": "設定", "trash.disable": "無効にする", "trash.saved": "ゴミ箱の設定を保存しました",
    "setup.title": "セットアップウィザード", "setup.lead": "用途を選ぶと、おすすめの設定でバケットを作ります。",
    "tpl.ci": "CI 成果物", "tpl.ci.d": "30 日で自動削除。途中で止まったアップロードは 7 日で片付けます。",
    "tpl.backup": "バックアップ", "tpl.backup.d": "バージョニングと 30 日のゴミ箱。上書きや削除から戻せます。",
    "tpl.static": "静的配信", "tpl.static.d": "誰でもオブジェクトを読めます（書き込みは鍵が必要）。",
    "tpl.datalake": "データレイク", "tpl.datalake.d": "バージョニングと 7 日のゴミ箱。ETL の失敗をやり直せます。",
    "tpl.plain": "シンプル", "tpl.plain.d": "設定なしのバケット。",
    "prot.title": "保護レベル", "prot.current": "このサーバーは レベル {n} です", "prot.next": "次にやること",
    "prot.l0": "1 ノード・1 ドライブ", "prot.l0.d": "冗長性なし。ディスクが壊れるとデータを失います。",
    "prot.l1": "1 ノード・複数ドライブの EC", "prot.l1.d": "ディスクの故障に耐えます。",
    "prot.l2": "複数ノードの EC", "prot.l2.d": "ディスクとノードの故障に耐えます。",
    "prot.l3": "+ ゴミ箱 + 別拠点へのレプリケーション", "prot.l3.d": "誤削除と拠点の障害からも守ります。",
    "prot.l4": "+ 書き換えできないコピー（Object Lock）", "prot.l4.d": "ランサムウェアからも守ります（3-2-1 ルール）。",
    "prot.trashOff": "{name}：ゴミ箱を有効にする", "prot.offsite": "別の S3 へ自動でレプリケーションする：pinion replicate add local/BUCKET --to OTHER/BUCKET",
    "prot.backupCfg": "IAM とバケット設定をバックアップする：pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS",
    "prot.buckets": "バケットごとの状態", "prot.enable7": "7 日で有効にする",
    "drives.title": "ドライブ", "drives.online": "稼働中", "drives.offline": "停止", "drives.free": "空き",
    "heal.title": "自動修復（Heal）", "heal.stats": "確認 {checked} 件・修復 {healed} 件・失敗 {failed} 件・待ち {queued} 件",
    "heal.last": "最後の全体確認：{t}", "heal.never": "全体確認はまだ実行されていません",
    "prot.ec": "ドライブを 4 台以上にしてイレイジャーコーディングを使う：pinion server /data{1...4}",
    "users.title": "ユーザー", "users.add": "ユーザーを追加", "users.ak": "アクセスキー（ユーザー名）", "users.policy": "ポリシー",
    "users.created": "ユーザーを作成しました。シークレットキーは今だけ表示されます：", "users.enable": "有効にする", "users.disable": "無効にする",
    "users.copy": "コピー", "users.none": "IAM ユーザーはまだいません（root だけです）。", "users.noadmin": "ユーザー管理には admin 権限が必要です。",
    "err.network": "サーバーに接続できません", saved: "保存しました", cancel: "キャンセル", root: "root",
  },
  en: {
    "nav.buckets": "Buckets", "nav.setup": "Setup", "nav.protection": "Protection", "nav.users": "Users", "nav.approvals": "Approvals",
    "search.placeholder": "Search (e.g. tag.project=x size>1MB modified<7d key^logs/)", "search.button": "Search", "search.clear": "Clear",
    "search.results": "{n} match(es) ({s} scanned)", "search.more": "Show more",
    "approvals.title": "Approve AI agent writes", "approvals.none": "No requests are waiting.", "approvals.approve": "Approve and run", "approvals.reject": "Reject",
    "approvals.hint": "Writes by AI agents running pinion mcp --allow-write wait here until someone approves them; they then run with the agent's own permissions.",
    "approvals.all": "Show all", "approvals.pending": "Pending only", "approvals.confirm": "{s}\n\nRun this action?",
    "col.requester": "Requester", "col.summary": "Action", "col.expires": "Expires",
    logout: "Sign out", "login.title": "Sign in to Pinion", "login.ak": "Access key", "login.sk": "Secret key",
    "login.submit": "Sign in", "login.hint": "Use the root key printed when the server started, or an IAM user's key.", "login.sso": "Sign in with single sign-on (OpenID)", "login.or": "or",
    "buckets.title": "Buckets", "buckets.empty": "No buckets yet.", "buckets.setup": "Create one with the setup wizard",
    "col.name": "Name", "col.created": "Created", "col.versioning": "Versioning", "col.trash": "Trash", "col.public": "Public",
    "col.size": "Size", "col.modified": "Modified", "col.version": "Version", "col.status": "Status", "col.policies": "Policies",
    on: "On", off: "Off", suspended: "Suspended", public: "Public", private: "Private", days: "{n} days",
    "create.title": "Create bucket", "create.name": "Bucket name", "create.template": "Purpose", "create.submit": "Create",
    "create.done": "Created bucket {name}",
    delete: "Delete", download: "Download", versions: "History", upload: "Upload", refresh: "Refresh",
    "confirm.bucket": "Delete bucket {name}? (Only empty buckets can be deleted.)",
    "confirm.object": "Delete {key}?", "confirm.version": "Permanently delete version {v}? This cannot be undone.",
    "confirm.user": "Delete user {name}?",
    "objects.empty": "No objects.", "objects.drop": "Drop files here, or ",
    "objects.choose": "choose files", "objects.uploading": "Uploading {n} file(s)…", "objects.uploaded": "Uploaded {n} file(s)",
    "objects.truncated": "Too many entries; showing the first ones. Narrow down with a prefix.",
    "objects.deleted": "Deleted", "objects.marker": "delete marker", "objects.latest": "latest",
    "trash.title": "Trash", "trash.desc": "Keep deleted and overwritten data for the given number of days (enables versioning).",
    "trash.apply": "Apply", "trash.disable": "Disable", "trash.saved": "Trash settings saved",
    "setup.title": "Setup wizard", "setup.lead": "Pick a purpose and Pinion creates a bucket with recommended settings.",
    "tpl.ci": "CI artifacts", "tpl.ci.d": "Objects expire after 30 days; stale uploads are cleaned after 7 days.",
    "tpl.backup": "Backups", "tpl.backup.d": "Versioning with a 30-day trash: recover from overwrites and deletes.",
    "tpl.static": "Static website", "tpl.static.d": "Anyone can read objects (writing still needs a key).",
    "tpl.datalake": "Data lake", "tpl.datalake.d": "Versioning with a 7-day trash: re-run failed ETL jobs.",
    "tpl.plain": "Plain", "tpl.plain.d": "A bucket without extra settings.",
    "prot.title": "Protection level", "prot.current": "This server is at level {n}", "prot.next": "Next steps",
    "prot.l0": "1 node, 1 drive", "prot.l0.d": "No redundancy: a disk failure loses data.",
    "prot.l1": "1 node, erasure-coded drives", "prot.l1.d": "Survives disk failures.",
    "prot.l2": "Erasure coding across nodes", "prot.l2.d": "Survives disk and node failures.",
    "prot.l3": "+ trash + offsite replication", "prot.l3.d": "Also protects against mistakes and site outages.",
    "prot.l4": "+ immutable copy (Object Lock)", "prot.l4.d": "Also protects against ransomware (3-2-1 rule).",
    "prot.trashOff": "{name}: enable the trash", "prot.offsite": "Replicate to another S3 automatically: pinion replicate add local/BUCKET --to OTHER/BUCKET",
    "prot.backupCfg": "Back up IAM and bucket settings: pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS",
    "prot.buckets": "Buckets", "prot.enable7": "Enable (7 days)",
    "drives.title": "Drives", "drives.online": "online", "drives.offline": "offline", "drives.free": "free",
    "heal.title": "Healing", "heal.stats": "{checked} checked, {healed} healed, {failed} failed, {queued} queued",
    "heal.last": "Last full check: {t}", "heal.never": "No full check has run yet",
    "prot.ec": "Use 4 or more drives for erasure coding: pinion server /data{1...4}",
    "users.title": "Users", "users.add": "Add user", "users.ak": "Access key (user name)", "users.policy": "Policy",
    "users.created": "User created. The secret key is shown only now:", "users.enable": "Enable", "users.disable": "Disable",
    "users.copy": "Copy", "users.none": "No IAM users yet (only root).", "users.noadmin": "Managing users requires admin rights.",
    "err.network": "Cannot reach the server", saved: "Saved", cancel: "Cancel", root: "root",
  },
};

let lang = (() => {
  try { const v = localStorage.getItem("pinion.lang"); if (v && I18N[v]) return v; } catch (e) { /* storage blocked */ }
  return (navigator.language || "ja").toLowerCase().startsWith("ja") ? "ja" : "en";
})();

function t(key, vars) {
  let s = (I18N[lang] && I18N[lang][key]) || I18N.en[key] || key;
  if (vars) for (const k in vars) s = s.split("{" + k + "}").join(String(vars[k]));
  return s;
}

// h builds an element: h("a", {href: "#"}, "text", child...).
function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

const $ = (sel) => document.querySelector(sel);
let me = null;

function toast(msg, isErr) {
  const el = $("#toast");
  el.textContent = msg;
  el.className = "show" + (isErr ? " err" : "");
  clearTimeout(toast.timer);
  toast.timer = setTimeout(() => { el.className = ""; }, isErr ? 6000 : 2500);
}

class APIError extends Error {
  constructor(status, body) {
    const e = (body && body.error) || {};
    super(e.message || ("HTTP " + status));
    this.status = status; this.code = e.code; this.hint = e.hint;
  }
}

async function api(method, path, body, raw) {
  const opts = { method, headers: { "X-Pinion-Console": "1" }, credentials: "same-origin" };
  if (raw !== undefined) { opts.body = raw; if (raw && raw.type) opts.headers["Content-Type"] = raw.type; }
  else if (body !== undefined) { opts.body = JSON.stringify(body); opts.headers["Content-Type"] = "application/json"; }
  let resp;
  try { resp = await fetch("api" + path, opts); } catch (e) { throw new Error(t("err.network")); }
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    if (resp.status === 401 && path !== "/login") { me = null; go("#/login"); }
    throw new APIError(resp.status, data);
  }
  return data;
}

function showErr(e) { toast(e.hint ? e.message + " — " + e.hint : e.message, true); }

function fmtSize(n) {
  if (n < 1024) return n + " B";
  const u = ["KiB", "MiB", "GiB", "TiB", "PiB"];
  let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
  return n.toFixed(n < 10 ? 1 : 0) + " " + u[i];
}

function fmtDate(s) {
  if (!s) return "";
  const d = new Date(s);
  return isNaN(d) ? s : d.toLocaleString(lang === "ja" ? "ja-JP" : "en-US");
}

const enc = encodeURIComponent;
function go(hash) { if (location.hash !== hash) location.hash = hash; else render(); }

// ---------------------------------------------------------------- views

function viewLogin(main) {
  const err = h("div", { class: "error", role: "alert" });
  const ak = h("input", { type: "text", id: "ak", autocomplete: "username", required: true, autofocus: true });
  const sk = h("input", { type: "password", id: "sk", autocomplete: "current-password", required: true });
  const form = h("form", { class: "panel login", onsubmit: async (ev) => {
    ev.preventDefault();
    err.textContent = "";
    try {
      me = await api("POST", "/login", { accessKey: ak.value.trim(), secretKey: sk.value });
      go("#/buckets");
    } catch (e) { err.textContent = e.message; }
  } },
    h("h1", {}, t("login.title")),
    h("label", { for: "ak" }, t("login.ak")), ak,
    h("label", { for: "sk" }, t("login.sk")), sk,
    h("button", { type: "submit" }, t("login.submit")), err,
    h("p", { class: "hint" }, t("login.hint")));
  main.append(form);
  ak.focus();
  const params = new URLSearchParams(location.search);
  if (params.get("login_error")) {
    err.textContent = params.get("login_error");
    history.replaceState(null, "", location.pathname + location.hash);
  }
  api("GET", "/oidc").then((o) => {
    if (!o.enabled) return;
    form.prepend(h("a", { class: "button sso", href: "api/oidc/login" }, t("login.sso")), h("p", { class: "or" }, t("login.or")));
  }).catch(() => {});
}

const TEMPLATES = ["ci", "backup", "static", "datalake", "plain"];

function versioningBadge(v) {
  if (v === "Enabled") return h("span", { class: "badge on" }, t("on"));
  if (v === "Suspended") return h("span", { class: "badge warn" }, t("suspended"));
  return h("span", { class: "badge" }, t("off"));
}

async function viewBuckets(main) {
  const panel = h("section", { class: "panel" }, h("div", { class: "row" }, h("h1", {}, t("buckets.title")), h("span", { class: "spacer" }),
    h("button", { class: "ghost", onclick: () => render() }, t("refresh"))));
  main.append(panel);
  const data = await api("GET", "/buckets");
  if (data.buckets.length === 0) {
    panel.append(h("p", {}, t("buckets.empty"), " ", h("a", { href: "#/setup" }, t("buckets.setup"))));
  } else {
    const tbody = h("tbody");
    for (const b of data.buckets) {
      tbody.append(h("tr", {},
        h("td", {}, h("a", { href: "#/b/" + enc(b.name) + "/" }, b.name)),
        h("td", { class: "hide-sm" }, fmtDate(b.created)),
        h("td", {}, versioningBadge(b.versioning)),
        h("td", {}, b.trashDays ? h("span", { class: "badge on" }, t("days", { n: b.trashDays })) : h("span", { class: "badge" }, t("off"))),
        h("td", {}, b.public ? h("span", { class: "badge warn" }, t("public")) : h("span", { class: "badge" }, t("private"))),
        h("td", { class: "num" }, h("button", { class: "danger", onclick: async () => {
          if (!confirm(t("confirm.bucket", { name: b.name }))) return;
          try { await api("DELETE", "/buckets/" + enc(b.name)); toast(t("objects.deleted")); render(); } catch (e) { showErr(e); }
        } }, t("delete")))));
    }
    panel.append(h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", { class: "hide-sm" }, t("col.created")),
      h("th", {}, t("col.versioning")), h("th", {}, t("col.trash")), h("th", {}, t("col.public")), h("th", {}))), tbody));
  }
  main.append(createForm());
}

function createForm(selected) {
  const name = h("input", { type: "text", placeholder: "my-bucket", required: true, pattern: "[a-z0-9][a-z0-9.\\-]{1,61}[a-z0-9]", "aria-label": t("create.name") });
  const sel = h("select", { "aria-label": t("create.template") }, TEMPLATES.map((k) => h("option", { value: k, selected: k === (selected || "plain") }, t("tpl." + k))));
  return h("form", { class: "panel", onsubmit: async (ev) => {
    ev.preventDefault();
    try {
      await api("POST", "/buckets", { name: name.value.trim(), template: sel.value });
      toast(t("create.done", { name: name.value.trim() }));
      go("#/b/" + enc(name.value.trim()) + "/");
    } catch (e) { showErr(e); }
  } }, h("h2", {}, t("create.title")), h("div", { class: "row" }, name, sel, h("button", { type: "submit" }, t("create.submit"))));
}

function viewSetup(main) {
  let chosen = "backup";
  const cards = h("div", { class: "cards" });
  const name = h("input", { type: "text", placeholder: "my-bucket", required: true, "aria-label": t("create.name") });
  const draw = () => {
    cards.replaceChildren(...TEMPLATES.filter((k) => k !== "plain").map((k) => h("button", { type: "button", class: "card" + (k === chosen ? " selected" : ""),
      "aria-pressed": k === chosen ? "true" : "false", onclick: () => { chosen = k; draw(); } },
      h("strong", {}, t("tpl." + k)), h("span", { class: "muted" }, t("tpl." + k + ".d")))));
  };
  draw();
  main.append(h("form", { class: "panel", onsubmit: async (ev) => {
    ev.preventDefault();
    try {
      await api("POST", "/buckets", { name: name.value.trim(), template: chosen });
      toast(t("create.done", { name: name.value.trim() }));
      go("#/b/" + enc(name.value.trim()) + "/");
    } catch (e) { showErr(e); }
  } }, h("h1", {}, t("setup.title")), h("p", { class: "muted" }, t("setup.lead")), cards,
    h("div", { class: "row" }, name, h("button", { type: "submit" }, t("create.submit")))));
}

async function viewBucket(main, bucket, prefix) {
  const crumbs = h("div", { class: "crumbs" }, h("a", { href: "#/buckets" }, t("nav.buckets")), " / ",
    h("a", { href: "#/b/" + enc(bucket) + "/" }, bucket));
  let acc = "";
  for (const part of prefix.split("/").filter(Boolean)) {
    acc += part + "/";
    crumbs.append(" / ", h("a", { href: "#/b/" + enc(bucket) + "/" + acc.split("/").map(enc).join("/") }, part));
  }
  const panel = h("section", { class: "panel" }, crumbs);
  main.append(panel);

  const fileInput = h("input", { type: "file", multiple: true, hidden: true, onchange: () => upload([...fileInput.files]) });
  const drop = h("div", { class: "drop" }, t("objects.drop"), h("a", { href: "#", onclick: (ev) => { ev.preventDefault(); fileInput.click(); } }, t("objects.choose")), fileInput);
  drop.addEventListener("dragover", (ev) => { ev.preventDefault(); drop.classList.add("over"); });
  drop.addEventListener("dragleave", () => drop.classList.remove("over"));
  drop.addEventListener("drop", (ev) => { ev.preventDefault(); drop.classList.remove("over"); upload([...ev.dataTransfer.files]); });

  async function upload(files) {
    if (!files.length) return;
    toast(t("objects.uploading", { n: files.length }));
    try {
      for (const f of files) await api("PUT", "/buckets/" + enc(bucket) + "/upload?key=" + enc(prefix + f.name), undefined, f);
      toast(t("objects.uploaded", { n: files.length }));
      render();
    } catch (e) { showErr(e); }
  }

  const sq = h("input", { type: "search", class: "grow", "aria-label": t("search.button"), placeholder: t("search.placeholder") });
  const results = h("div");
  async function runSearch(after) {
    const q = sq.value.trim();
    if (!after) results.replaceChildren();
    if (!q) return;
    try {
      const res = await api("GET", "/search?bucket=" + enc(bucket) + "&q=" + enc(q) + (after ? "&after=" + enc(after) : ""));
      const tb = h("tbody");
      for (const o of res.objects) {
        tb.append(h("tr", {}, h("td", { class: "mono" }, o.key), h("td", { class: "num" }, fmtSize(o.size)),
          h("td", { class: "hide-sm" }, fmtDate(o.modified)),
          h("td", { class: "hide-sm" }, Object.entries(o.tags || {}).map(([k, v]) => h("span", { class: "badge" }, k + "=" + v))),
          h("td", { class: "num" }, h("a", { href: "api/buckets/" + enc(bucket) + "/download?key=" + enc(o.key), download: "" }, t("download")))));
      }
      results.append(h("p", { class: "muted" }, t("search.results", { n: res.objects.length, s: res.scanned })),
        h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", { class: "num" }, t("col.size")),
          h("th", { class: "hide-sm" }, t("col.modified")), h("th", { class: "hide-sm" }), h("th", {}))), tb));
      if (res.truncated) results.append(h("button", { class: "ghost", onclick: (ev) => { ev.target.remove(); runSearch(res.next); } }, t("search.more")));
    } catch (e) { results.append(h("p", { class: "error" }, e.message + (e.hint ? " — " + e.hint : ""))); }
  }
  panel.append(h("form", { class: "row search", onsubmit: (ev) => { ev.preventDefault(); runSearch(); } }, sq,
    h("button", { type: "submit" }, t("search.button")),
    h("button", { type: "button", class: "ghost", onclick: () => { sq.value = ""; results.replaceChildren(); } }, t("search.clear"))), results);

  const data = await api("GET", "/buckets/" + enc(bucket) + "/objects?prefix=" + enc(prefix));
  const tbody = h("tbody");
  for (const p of data.prefixes) {
    const rest = p.slice(prefix.length);
    tbody.append(h("tr", {}, h("td", {}, h("a", { href: "#/b/" + enc(bucket) + "/" + p.split("/").map(enc).join("/") }, "📁 " + rest)),
      h("td", { class: "num" }), h("td", { class: "hide-sm" }), h("td", {})));
  }
  for (const o of data.objects) {
    const dl = "api/buckets/" + enc(bucket) + "/download?key=" + enc(o.key);
    const histRow = h("tr", { hidden: true });
    tbody.append(h("tr", {},
      h("td", { class: "mono" }, o.key.slice(prefix.length)),
      h("td", { class: "num" }, fmtSize(o.size)),
      h("td", { class: "hide-sm" }, fmtDate(o.lastModified)),
      h("td", { class: "num" }, h("div", { class: "row" },
        h("a", { href: dl, download: "" }, t("download")),
        h("button", { class: "ghost", onclick: () => toggleVersions(histRow, o.key) }, t("versions")),
        h("button", { class: "danger", onclick: async () => {
          if (!confirm(t("confirm.object", { key: o.key }))) return;
          try { await api("DELETE", "/buckets/" + enc(bucket) + "/objects?key=" + enc(o.key)); toast(t("objects.deleted")); render(); } catch (e) { showErr(e); }
        } }, t("delete"))))), histRow);
  }
  if (!data.prefixes.length && !data.objects.length) panel.append(h("p", { class: "muted" }, t("objects.empty")));
  else panel.append(h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", { class: "num" }, t("col.size")),
    h("th", { class: "hide-sm" }, t("col.modified")), h("th", {}))), tbody));
  if (data.truncated) panel.append(h("p", { class: "hint" }, t("objects.truncated")));
  panel.append(drop);

  async function toggleVersions(row, key) {
    if (!row.hidden) { row.hidden = true; return; }
    try {
      const vs = (await api("GET", "/buckets/" + enc(bucket) + "/versions?prefix=" + enc(key))).versions.filter((v) => v.key === key);
      const tb = h("tbody");
      for (const v of vs) {
        const vq = "?key=" + enc(key) + "&versionId=" + enc(v.versionId);
        tb.append(h("tr", {},
          h("td", { class: "mono" }, v.versionId),
          h("td", {}, v.isLatest ? h("span", { class: "badge on" }, t("objects.latest")) : "", " ", v.deleteMarker ? h("span", { class: "badge warn" }, t("objects.marker")) : ""),
          h("td", { class: "num" }, v.deleteMarker ? "" : fmtSize(v.size)),
          h("td", {}, fmtDate(v.lastModified)),
          h("td", { class: "num" }, h("div", { class: "row" },
            v.deleteMarker ? "" : h("a", { href: "api/buckets/" + enc(bucket) + "/download" + vq, download: "" }, t("download")),
            h("button", { class: "danger", onclick: async () => {
              if (!confirm(t("confirm.version", { v: v.versionId }))) return;
              try { await api("DELETE", "/buckets/" + enc(bucket) + "/objects" + vq); toast(t("objects.deleted")); render(); } catch (e) { showErr(e); }
            } }, t("delete"))))));
      }
      row.replaceChildren(h("td", { colspan: "4" }, h("table", { class: "versions" }, tb)));
      row.hidden = false;
    } catch (e) { showErr(e); }
  }

  // Trash settings for this bucket.
  const info = (await api("GET", "/buckets")).buckets.find((b) => b.name === bucket) || {};
  const days = h("input", { type: "number", min: "1", max: "3650", value: String(info.trashDays || 7), "aria-label": t("trash.title") });
  main.append(h("section", { class: "panel" }, h("h2", {}, t("trash.title"), " ",
    info.trashDays ? h("span", { class: "badge on" }, t("days", { n: info.trashDays })) : h("span", { class: "badge" }, t("off"))),
    h("p", { class: "muted" }, t("trash.desc")),
    h("div", { class: "row" }, days, h("button", { onclick: () => setTrash(parseInt(days.value, 10) || 0) }, t("trash.apply")),
      info.trashDays ? h("button", { class: "ghost", onclick: () => setTrash(0) }, t("trash.disable")) : "")));

  async function setTrash(n) {
    try { await api("POST", "/buckets/" + enc(bucket) + "/trash", { days: n }); toast(t("trash.saved")); render(); } catch (e) { showErr(e); }
  }
}

async function viewProtection(main) {
  const [info, data] = await Promise.all([api("GET", "/info"), api("GET", "/buckets")]);
  const level = (info.server && info.server.protectionLevel) || 0;
  const allTrash = data.buckets.length > 0 && data.buckets.every((b) => b.trashDays > 0);
  const levels = h("div", { class: "levels" });
  for (let n = 0; n <= 4; n++) {
    levels.append(h("div", { class: "level l" + n + (n === level ? " current" : n < level ? " reached" : "") },
      h("div", { class: "n" }, String(n)), h("div", {}, h("strong", {}, t("prot.l" + n)), h("div", { class: "muted" }, t("prot.l" + n + ".d")))));
  }
  const next = h("ul");
  for (const b of data.buckets.filter((b) => !b.trashDays)) {
    next.append(h("li", {}, t("prot.trashOff", { name: b.name }), " ", h("button", { class: "ghost", onclick: async () => {
      try { await api("POST", "/buckets/" + enc(b.name) + "/trash", { days: 7 }); toast(t("trash.saved")); render(); } catch (e) { showErr(e); }
    } }, t("prot.enable7"))));
  }
  if (level < 1) next.append(h("li", { class: "mono" }, t("prot.ec")));
  if (level < 3) next.append(h("li", { class: "mono" }, t("prot.offsite")));
  next.append(h("li", { class: "mono" }, t("prot.backupCfg")));
  main.append(h("section", { class: "panel" }, h("h1", {}, t("prot.title")),
    h("p", {}, h("strong", {}, t("prot.current", { n: level })), " ", allTrash ? h("span", { class: "badge on" }, t("trash.title") + " ✓") : ""),
    info.server && info.server.protection ? h("p", { class: "muted" }, info.server.protection) : "", levels));
  const srv = info.server || {};
  if (srv.driveStatus && srv.driveStatus.length) {
    const tbody = h("tbody");
    for (const d of srv.driveStatus) {
      tbody.append(h("tr", {},
        h("td", { class: "nowrap" }, "d" + String(d.set * srv.erasure.setSize + d.index + 1)),
        h("td", { class: "mono path" }, d.endpoint),
        h("td", { class: "nowrap" }, d.online ? h("span", { class: "badge on" }, t("drives.online"))
          : h("span", { class: "badge danger", title: d.error || "" }, t("drives.offline"))),
        h("td", { class: "num nowrap" }, d.online ? fmtSize(d.free) + " " + t("drives.free") : "")));
    }
    const hs = srv.heal || {};
    main.append(h("section", { class: "panel" }, h("h2", {}, t("drives.title")),
      h("table", { class: "drives" }, tbody),
      h("h2", {}, t("heal.title")),
      h("p", {}, t("heal.stats", { checked: hs.checked || 0, healed: hs.healed || 0, failed: hs.failed || 0, queued: hs.queued || 0 })),
      h("p", { class: "muted" }, hs.lastRun ? t("heal.last", { t: new Date(hs.lastRun).toLocaleString() }) : t("heal.never"))));
  }
  main.append(h("section", { class: "panel" }, h("h2", {}, t("prot.next")), next));
}

async function viewApprovals(main, all) {
  const data = await api("GET", "/approvals" + (all ? "" : "?status=pending"));
  const tbody = h("tbody");
  for (const a of data.approvals || []) {
    const actions = h("div", { class: "row" });
    if (a.status === "pending" && me.admin) {
      actions.append(
        h("button", { onclick: async () => {
          if (!confirm(t("approvals.confirm", { s: a.summary }))) return;
          try { const r = await api("POST", "/approvals/" + enc(a.id) + "/approve"); toast(r.status === "done" ? r.result : r.status + ": " + (r.error || ""), r.status !== "done"); render(); } catch (e) { showErr(e); }
        } }, t("approvals.approve")),
        h("button", { class: "danger", onclick: async () => {
          try { await api("POST", "/approvals/" + enc(a.id) + "/reject"); toast(t("saved")); render(); } catch (e) { showErr(e); }
        } }, t("approvals.reject")));
    }
    const badge = { pending: "warn", done: "on", failed: "warn" }[a.status] || "";
    tbody.append(h("tr", {},
      h("td", {}, h("div", {}, a.summary), h("div", { class: "muted mono" }, a.tool + " · " + a.id + (a.session ? " · " + a.session : "")),
        a.result ? h("div", { class: "muted" }, a.result) : "", a.error ? h("div", { class: "error" }, a.error) : ""),
      h("td", {}, a.requesterName || a.requester),
      h("td", {}, h("span", { class: "badge " + badge }, a.status)),
      h("td", { class: "hide-sm" }, fmtDate(a.status === "pending" ? a.expires : a.decided)),
      h("td", { class: "num" }, actions)));
  }
  main.append(h("section", { class: "panel" }, h("h1", {}, t("approvals.title")), h("p", { class: "hint" }, t("approvals.hint")),
    h("p", {}, h("a", { href: all ? "#/approvals" : "#/approvals/all" }, all ? t("approvals.pending") : t("approvals.all"))),
    (data.approvals || []).length === 0 ? h("p", { class: "muted" }, t("approvals.none")) :
      h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("col.summary")), h("th", {}, t("col.requester")), h("th", {}, t("col.status")),
        h("th", { class: "hide-sm" }, t("col.expires")), h("th", {}))), tbody)));
}

async function viewUsers(main) {
  if (!me || !me.admin) { main.append(h("section", { class: "panel" }, h("p", {}, t("users.noadmin")))); return; }
  const [users, pols] = await Promise.all([api("GET", "/users"), api("GET", "/policies")]);
  const tbody = h("tbody");
  for (const u of users.users || []) {
    const enabled = u.status !== "disabled";
    tbody.append(h("tr", {},
      h("td", { class: "mono" }, u.accessKey),
      h("td", {}, enabled ? h("span", { class: "badge on" }, t("on")) : h("span", { class: "badge" }, t("off"))),
      h("td", {}, (u.policies || []).join(", ")),
      h("td", { class: "num" }, h("div", { class: "row" },
        h("button", { class: "ghost", onclick: async () => {
          try { await api("PATCH", "/users/" + enc(u.accessKey), { status: enabled ? "disabled" : "enabled" }); toast(t("saved")); render(); } catch (e) { showErr(e); }
        } }, enabled ? t("users.disable") : t("users.enable")),
        h("button", { class: "danger", onclick: async () => {
          if (!confirm(t("confirm.user", { name: u.accessKey }))) return;
          try { await api("DELETE", "/users/" + enc(u.accessKey)); toast(t("objects.deleted")); render(); } catch (e) { showErr(e); }
        } }, t("delete"))))));
  }
  main.append(h("section", { class: "panel" }, h("h1", {}, t("users.title")),
    (users.users || []).length === 0 ? h("p", { class: "muted" }, t("users.none")) : h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", {}, t("col.status")), h("th", {}, t("col.policies")), h("th", {}))), tbody)));
  const ak = h("input", { type: "text", required: true, "aria-label": t("users.ak"), placeholder: t("users.ak") });
  const pol = h("select", { "aria-label": t("users.policy") }, (pols.policies || []).map((p) => h("option", { value: p.name, selected: p.name === "readwrite" }, p.name)));
  const result = h("div");
  main.append(h("form", { class: "panel", onsubmit: async (ev) => {
    ev.preventDefault();
    try {
      const u = await api("POST", "/users", { accessKey: ak.value.trim(), policies: [pol.value] });
      const secret = h("code", { class: "mono" }, u.secretKey || "");
      result.replaceChildren(h("p", {}, t("users.created")), h("div", { class: "row" }, secret,
        h("button", { type: "button", class: "ghost", onclick: () => navigator.clipboard && navigator.clipboard.writeText(u.secretKey) }, t("users.copy"))));
      ak.value = "";
    } catch (e) { showErr(e); }
  } }, h("h2", {}, t("users.add")), h("div", { class: "row" }, ak, pol, h("button", { type: "submit" }, t("create.submit"))), result));
}

// ---------------------------------------------------------------- router

async function render() {
  document.documentElement.lang = lang;
  document.querySelectorAll("[data-i18n]").forEach((el) => { el.textContent = t(el.dataset.i18n); });
  const main = $("#main");
  main.replaceChildren();
  const hash = location.hash || "#/buckets";
  if (!me && hash !== "#/login") {
    try { me = await api("GET", "/session"); } catch (e) { if (e.status !== 401) showErr(e); go("#/login"); return; }
  }
  $("#nav").hidden = !me;
  $("#logout").hidden = !me;
  $("#nav-users").hidden = !(me && me.admin);
  $("#nav-approvals").hidden = !(me && me.admin);
  $("#who").textContent = me ? me.user + (me.admin ? " (admin)" : "") : "";
  document.querySelectorAll("#nav a").forEach((a) => a.classList.toggle("active", hash.startsWith(a.getAttribute("href")) ||
    (a.getAttribute("href") === "#/buckets" && hash.startsWith("#/b/"))));
  try {
    if (hash === "#/login") { if (me) { go("#/buckets"); return; } viewLogin(main); }
    else if (hash.startsWith("#/b/")) {
      const rest = hash.slice(4);
      const i = rest.indexOf("/");
      const bucket = decodeURIComponent(i < 0 ? rest : rest.slice(0, i));
      const prefix = i < 0 ? "" : rest.slice(i + 1).split("/").map(decodeURIComponent).join("/");
      await viewBucket(main, bucket, prefix);
    }
    else if (hash === "#/setup") viewSetup(main);
    else if (hash === "#/protection") await viewProtection(main);
    else if (hash === "#/users") await viewUsers(main);
    else if (hash === "#/approvals" || hash === "#/approvals/all") await viewApprovals(main, hash === "#/approvals/all");
    else await viewBuckets(main);
  } catch (e) { if (e.status !== 401) { showErr(e); main.append(h("section", { class: "panel" }, h("p", { class: "error" }, e.message))); } }
}

window.addEventListener("hashchange", render);
document.addEventListener("DOMContentLoaded", () => {
  const sel = $("#lang");
  sel.value = lang;
  sel.addEventListener("change", () => {
    lang = sel.value;
    try { localStorage.setItem("pinion.lang", lang); } catch (e) { /* ignore */ }
    render();
  });
  $("#logout").addEventListener("click", async () => {
    try { await api("POST", "/logout"); } catch (e) { /* ignore */ }
    me = null;
    go("#/login");
  });
  render();
});
