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
    "objects.loading": "読み込み中…", "objects.perPage": "表示件数", "objects.first": "最初へ",
    "objects.prev": "前へ", "objects.next": "次へ", "objects.range": "{from}–{to} 件目", preview: "プレビュー", close: "閉じる",
    "preview.prev": "前のファイル", "preview.next": "次のファイル", "preview.cut": "先頭の {n} だけを表示しています。",
    "preview.failed": "プレビューできませんでした。",
    "objects.deleted": "削除しました", "objects.marker": "削除マーカー", "objects.latest": "最新",
    "trash.title": "ゴミ箱", "trash.desc": "削除・上書きしたデータを指定した日数だけ残します（バージョニングを有効にします）。",
    "trash.apply": "設定", "trash.disable": "無効にする", "trash.saved": "ゴミ箱の設定を保存しました",
    "quota.title": "容量の上限", "quota.desc": "バケットの大きさ（各オブジェクトの最新版の合計）の上限です。超える書き込みは拒否されます。例：500GiB、2TB。",
    "quota.used": "{used} / {size} を使用（{pct}%）", "quota.none": "上限なし（{used} を使用）", "quota.saved": "容量の上限を保存しました",
    "quota.remove": "上限をなくす",
    "setup.title": "セットアップウィザード", "setup.lead": "用途を選ぶと、おすすめの設定でバケットを作ります。",
    "tpl.ci": "CI 成果物", "tpl.ci.d": "30 日で自動削除。途中で止まったアップロードは 7 日で片付けます。",
    "tpl.backup": "バックアップ", "tpl.backup.d": "バージョニング、30 日のゴミ箱、Object Lock（governance・30 日）。上書き・削除・ランサムウェアから守ります。",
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
    "brand.console": "Console", "search.global": "オブジェクトを検索", "nav.search": "検索", "nav.about": "このサーバーについて", language: "言語",
    "role.admin": "管理者", "role.user": "ユーザー",
    "search.title": "検索", "search.lead": "すべてのバケットから、キー・サイズ・更新日時・タグで探します。「中身も探す」を付けると、物の中身からも探します。", "col.bucket": "バケット",
    "search.examples": "例", "buckets.lead": "{n} 個のバケット", "buckets.new": "バケットを作成",
    "buckets.emptyLead": "用途を選ぶだけで、おすすめの設定のバケットを作れます。",
    "about.title": "このサーバーについて", "about.version": "バージョン", "about.commit": "コミット", "about.deployment": "デプロイメント ID",
    "about.uptime": "稼働時間", "about.region": "リージョン", "about.buckets": "バケット数", "about.users": "IAM ユーザー数",
    "about.level": "保護レベル", "about.drives": "ドライブ", "about.dev": "開発モード", "about.noadmin": "サーバーの詳しい情報は管理者だけが見られます。",
    "about.docs": "ドキュメント", "about.signedIn": "サインイン中", "online": "稼働中",
    "search.contents": "中身も探す", "search.contentsHint": "文書・PDF・Office などの中身から、入れた言葉を探します（中身の検索を入れたバケットだけ）。",
    "search.indexing": "{b} は索引を作っている途中です（{p}%）。結果が欠けることがあります。",
    "search.byRelevance": "関連する順", "search.byName": "名前の順",
    "field.title": "表題", "field.heading": "見出し", "field.description": "説明", "field.alt": "画像の説明", "field.body": "本文",
    "docs.line": "{n} 行目", "docs.more": "ほかに {n} 件の文書",
    "ti.title": "中身の検索", "ti.desc": "このバケットの物の中身（テキスト・Markdown・HTML・JSON・PDF・Office）を索引して、検索で探せるようにします。索引はこのサーバーの中にあり、物から作り直せます。",
    "ti.enable": "中身で探せるようにする", "ti.disable": "切る", "ti.reindex": "作り直す", "ti.skipped": "索引できなかった物を見る",
    "ti.estimate": "{bucket}：{n} 個の物のうち、約 {t} 個が文字の物です。索引は約 {size}、作るのに{time}かかります（見込み）。始めますか？",
    "ti.confirmDisable": "{bucket} の中身の検索を切り、索引を捨てます。よろしいですか？",
    "ti.confirmReindex": "{bucket} の索引を捨てて作り直します。終わるまで、中身の検索の結果が欠けます。よろしいですか？",
    "ti.enabled": "中身の検索を入れました。索引は裏で作られます。", "ti.disabled": "中身の検索を切りました", "ti.reindexing": "作り直しを始めました",
    "ti.ready": "使えます", "ti.indexing": "索引中 {p}%", "ti.unavailable": "中身の検索の担い手（pinion-search-text）が動いていません。",
    "ti.stats": "索引した物 {n} 個・飛ばした物 {k} 個・索引の大きさ {size}・最後の更新 {time}",
    "ti.bundles": "束の決まり {b} 個 ({m})・索引した文書 {n} 件",
    "ti.retry": "新しい取り出し役で {n} 個を送り直しています。", "ti.none": "索引できなかった物はありません。",
    "ti.minutes": "約 {n} 分", "ti.seconds": "1 分未満", "ti.hours": "約 {n} 時間",
    "reason.too-large": "大きすぎる", "reason.encrypted": "暗号化されている", "reason.encrypted-file": "暗号化されたファイル",
    "reason.unsupported-format": "読めない形式", "reason.unsupported-charset": "読めない文字コード", "reason.unsupported-font": "読めない字体",
    "reason.binary": "文字の物ではない", "reason.no-text": "文字が無い", "reason.damaged-file": "壊れている",
    "reason.extract-failed": "取り出しに失敗", "reason.read-failed": "読めなかった", "reason.too-large-inflated": "展開すると大きすぎる",
    "create.text": "中身で探せるようにする",
    "about.plugins": "プラグイン", "col.state": "状態", "col.api": "拡張点", "col.calls": "呼び出し", "col.failures": "失敗",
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
    "objects.loading": "Loading…", "objects.perPage": "Per page", "objects.first": "First",
    "objects.prev": "Previous", "objects.next": "Next", "objects.range": "{from}–{to}", preview: "Preview", close: "Close",
    "preview.prev": "Previous file", "preview.next": "Next file", "preview.cut": "Showing the first {n} only.",
    "preview.failed": "The file could not be previewed.",
    "objects.deleted": "Deleted", "objects.marker": "delete marker", "objects.latest": "latest",
    "trash.title": "Trash", "trash.desc": "Keep deleted and overwritten data for the given number of days (enables versioning).",
    "trash.apply": "Apply", "trash.disable": "Disable", "trash.saved": "Trash settings saved",
    "quota.title": "Quota", "quota.desc": "Upper limit on the size of the bucket (the latest versions of its objects). Writes above it are refused. For example 500GiB or 2TB.",
    "quota.used": "{used} of {size} used ({pct}%)", "quota.none": "No quota ({used} used)", "quota.saved": "Quota saved",
    "quota.remove": "Remove quota",
    "setup.title": "Setup wizard", "setup.lead": "Pick a purpose and Pinion creates a bucket with recommended settings.",
    "tpl.ci": "CI artifacts", "tpl.ci.d": "Objects expire after 30 days; stale uploads are cleaned after 7 days.",
    "tpl.backup": "Backups", "tpl.backup.d": "Versioning, a 30-day trash and Object Lock (governance, 30 days): safe from overwrites, deletes and ransomware.",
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
    "brand.console": "Console", "search.global": "Search objects", "nav.search": "Search", "nav.about": "About this server", language: "Language",
    "role.admin": "Admin", "role.user": "User",
    "search.title": "Search", "search.lead": "Find objects in every bucket by key, size, modification time and tags. With Search contents too, the contents of objects are searched as well.", "col.bucket": "Bucket",
    "search.examples": "Examples", "buckets.lead": "{n} bucket(s)", "buckets.new": "Create bucket",
    "buckets.emptyLead": "Pick a purpose and Pinion creates a bucket with recommended settings.",
    "about.title": "About this server", "about.version": "Version", "about.commit": "Commit", "about.deployment": "Deployment ID",
    "about.uptime": "Uptime", "about.region": "Region", "about.buckets": "Buckets", "about.users": "IAM users",
    "about.level": "Protection level", "about.drives": "Drives", "about.dev": "Development mode", "about.noadmin": "Only administrators can see the server details.",
    "about.docs": "Documentation", "about.signedIn": "Signed in as", "online": "Online",
    "search.contents": "Search contents too", "search.contentsHint": "Finds the words in the contents of documents, PDF and Office files (in buckets with text search).",
    "search.indexing": "{b} is still being indexed ({p}%): results may be incomplete.",
    "search.byRelevance": "By relevance", "search.byName": "By name",
    "field.title": "title", "field.heading": "heading", "field.description": "description", "field.alt": "image text", "field.body": "body",
    "docs.line": "line {n}", "docs.more": "{n} more document(s)",
    "ti.title": "Text search", "ti.desc": "Indexes the contents of this bucket's objects (text, Markdown, HTML, JSON, PDF, Office) so that searches can find them. The index stays on this server and can be rebuilt from the objects.",
    "ti.enable": "Enable text search", "ti.disable": "Disable", "ti.reindex": "Rebuild", "ti.skipped": "Objects not indexed",
    "ti.estimate": "{bucket}: about {t} of {n} objects hold text. The index will take about {size} and {time} to build (estimates). Start?",
    "ti.confirmDisable": "Disable text search for {bucket} and drop its index?",
    "ti.confirmReindex": "Drop and rebuild the index of {bucket}? Text search results are incomplete until it is done.",
    "ti.enabled": "Text search enabled: the index is built in the background.", "ti.disabled": "Text search disabled", "ti.reindexing": "Rebuilding the index",
    "ti.ready": "Ready", "ti.indexing": "Indexing {p}%", "ti.unavailable": "The text search plugin (pinion-search-text) is not running.",
    "ti.stats": "{n} indexed · {k} not indexed · index {size} · updated {time}",
    "ti.bundles": "{b} bundle rule(s) ({m}) · {n} documents indexed",
    "ti.retry": "Sending {n} objects again to newer extractors.", "ti.none": "Every object is indexed.",
    "ti.minutes": "about {n} minutes", "ti.seconds": "less than a minute", "ti.hours": "about {n} hours",
    "reason.too-large": "too large", "reason.encrypted": "encrypted", "reason.encrypted-file": "encrypted file",
    "reason.unsupported-format": "unsupported format", "reason.unsupported-charset": "unsupported character set", "reason.unsupported-font": "unsupported font",
    "reason.binary": "not text", "reason.no-text": "no text", "reason.damaged-file": "damaged",
    "reason.extract-failed": "extraction failed", "reason.read-failed": "could not be read", "reason.too-large-inflated": "too large when unpacked",
    "create.text": "Enable text search",
    "about.plugins": "Plugins", "col.state": "State", "col.api": "Extension point", "col.calls": "Calls", "col.failures": "Failures",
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

// Line icons (24x24, drawn with the current text color).
const ICONS = {
  bucket: ["M4 6c0-1.7 3.6-3 8-3s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3Z", "M4 6l1.6 13c.2 1.2 3 2 6.4 2s6.2-.8 6.4-2L20 6"],
  search: ["M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14Z", "m20 20-4-4"],
  wand: ["M15 4V2M15 10V8M12 6h-2M20 6h-2M17.8 8.8 19 10M17.8 3.2 19 2M3 21l9-9M12.2 3.2 11 2"],
  shield: ["M12 3 4 6v6c0 4.4 3.4 8.4 8 9 4.6-.6 8-4.6 8-9V6l-8-3Z", "m9 12 2 2 4-4"],
  users: ["M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2", "M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8Z", "M22 21v-2a4 4 0 0 0-3-3.9M16 3.1a4 4 0 0 1 0 7.8"],
  check: ["M9 11l3 3L22 4", "M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"],
  info: ["M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20Z", "M12 16v-4M12 8h.01"],
  help: ["M12 22a10 10 0 1 0 0-20 10 10 0 0 0 0 20Z", "M9.1 9a3 3 0 0 1 5.8 1c0 2-3 3-3 3M12 17h.01"],
  menu: ["M4 6h16M4 12h16M4 18h16"],
  folder: ["M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7Z"],
  file: ["M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8l-5-5Z", "M14 3v5h5"],
  plus: ["M12 5v14M5 12h14"],
  refresh: ["M21 12a9 9 0 1 1-2.6-6.4L21 8", "M21 3v5h-5"],
  download: ["M12 3v12M7 10l5 5 5-5M5 21h14"],
  trash: ["M3 6h18M8 6V4h8v2M19 6l-1 14H6L5 6"],
  history: ["M3 12a9 9 0 1 0 3-6.7L3 8", "M3 3v5h5M12 7v5l3 3"],
  upload: ["M12 21V9M7 14l5-5 5 5M5 3h14"],
  logout: ["M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"],
  image: ["M5 3h14a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2Z", "M8.5 10a1.5 1.5 0 1 0 0-3 1.5 1.5 0 0 0 0 3Z", "m21 15-5-5L5 21"],
  film: ["M4 4h16v16H4z", "M8 4v16M16 4v16M4 8h4M4 16h4M16 8h4M16 16h4"],
  music: ["M9 18V5l12-2v13", "M6 21a3 3 0 1 0 0-6 3 3 0 0 0 0 6ZM18 19a3 3 0 1 0 0-6 3 3 0 0 0 0 6Z"],
  close: ["M18 6 6 18M6 6l12 12"],
  left: ["m15 18-6-6 6-6"],
  right: ["m9 18 6-6-6-6"],
};

function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("class", "i");
  svg.setAttribute("aria-hidden", "true");
  for (const d of ICONS[name] || []) {
    const p = document.createElementNS(ns, "path");
    p.setAttribute("d", d);
    svg.append(p);
  }
  return svg;
}

// btn builds a button with an icon in front of its label.
function btn(name, label, attrs) { return h("button", attrs || {}, icon(name), label); }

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
    logoBig(),
    h("h1", {}, t("login.title")),
    h("label", { for: "ak" }, t("login.ak")), ak,
    h("label", { for: "sk" }, t("login.sk")), sk,
    h("button", { type: "submit" }, t("login.submit")), err,
    h("p", { class: "hint" }, t("login.hint")));
  main.append(h("div", { class: "login-wrap" }, form));
  ak.focus();
  const params = new URLSearchParams(location.search);
  if (params.get("login_error")) {
    err.textContent = params.get("login_error");
    history.replaceState(null, "", location.pathname + location.hash);
  }
  api("GET", "/oidc").then((o) => {
    if (!o.enabled) return;
    form.querySelector("h1").after(h("a", { class: "button sso", href: "api/oidc/login" }, t("login.sso")), h("p", { class: "or" }, t("login.or")));
  }).catch(() => {});
}

const TEMPLATES = ["ci", "backup", "static", "datalake", "plain"];

function versioningBadge(v) {
  if (v === "Enabled") return h("span", { class: "badge on" }, t("on"));
  if (v === "Suspended") return h("span", { class: "badge warn" }, t("suspended"));
  return h("span", { class: "badge" }, t("off"));
}

function logoBig() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 32 32");
  svg.setAttribute("class", "logo-big");
  svg.setAttribute("aria-hidden", "true");
  const ring = document.createElementNS(ns, "circle");
  for (const [k, v] of Object.entries({ cx: 16, cy: 16, r: 12, fill: "none", stroke: "currentColor", "stroke-width": 3.6, "stroke-dasharray": "4.6 2.9" })) ring.setAttribute(k, v);
  const hub = document.createElementNS(ns, "circle");
  for (const [k, v] of Object.entries({ cx: 16, cy: 16, r: 4.8, fill: "currentColor" })) hub.setAttribute(k, v);
  svg.append(ring, hub);
  return svg;
}

// pageHead is the title row of a page: a title, an optional sub-line and
// buttons on the right.
function pageHead(title, sub, ...buttons) {
  return h("div", { class: "page-head" }, h("div", {}, h("h1", {}, title), sub ? h("p", { class: "muted sub" }, sub) : ""),
    h("div", { class: "row" }, buttons));
}

function emptyState(iconName, title, lead, action) {
  return h("div", { class: "empty" }, h("div", { class: "big" }, icon(iconName)), h("h2", {}, title), lead ? h("p", {}, lead) : "", action || "");
}

async function viewBuckets(main) {
  const data = await api("GET", "/buckets");
  main.append(pageHead(t("buckets.title"), data.buckets.length ? t("buckets.lead", { n: data.buckets.length }) : "",
    btn("refresh", t("refresh"), { class: "ghost", onclick: () => render() }),
    btn("plus", t("buckets.new"), { onclick: () => go("#/setup") })));
  const panel = h("section", { class: "panel flush" });
  if (data.buckets.length === 0) {
    main.append(emptyState("bucket", t("buckets.empty"), t("buckets.emptyLead"), btn("wand", t("buckets.setup"), { onclick: () => go("#/setup") })));
  } else {
    main.append(panel);
    const tbody = h("tbody");
    for (const b of data.buckets) {
      tbody.append(h("tr", {},
        h("td", {}, h("a", { class: "name", href: "#/b/" + enc(b.name) + "/" }, icon("bucket"), b.name)),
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
  const text = me && me.admin ? h("input", { type: "checkbox" }) : null;
  const sel = h("select", { "aria-label": t("create.template") }, TEMPLATES.map((k) => h("option", { value: k, selected: k === (selected || "plain") }, t("tpl." + k))));
  return h("form", { class: "panel", onsubmit: async (ev) => {
    ev.preventDefault();
    try {
      await api("POST", "/buckets", { name: name.value.trim(), template: sel.value });
      toast(t("create.done", { name: name.value.trim() }));
      if (text && text.checked) await enableTextSearch(name.value.trim(), false).catch(showErr);
      go("#/b/" + enc(name.value.trim()) + "/");
    } catch (e) { showErr(e); }
  } }, h("h2", {}, t("create.title")), h("div", { class: "row" }, name, sel,
    text ? h("label", { class: "check" }, text, " ", t("create.text")) : "",
    h("button", { type: "submit" }, t("create.submit"))));
}

function viewSetup(main) {
  let chosen = "backup";
  const cards = h("div", { class: "cards" });
  const name = h("input", { type: "text", placeholder: "my-bucket", required: true, "aria-label": t("create.name") });
  const text = me && me.admin ? h("input", { type: "checkbox" }) : null;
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
      if (text && text.checked) await enableTextSearch(name.value.trim(), false).catch(showErr);
      go("#/b/" + enc(name.value.trim()) + "/");
    } catch (e) { showErr(e); }
  } }, h("h1", {}, t("setup.title")), h("p", { class: "muted" }, t("setup.lead")), cards,
    h("div", { class: "row" }, name, text ? h("label", { class: "check" }, text, " ", t("create.text")) : "",
      h("button", { type: "submit" }, t("create.submit")))));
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
  const caps = await searchCaps();
  const textHere = caps.text && caps.buckets.some((b) => b.bucket === bucket);
  const contents = textHere ? h("input", { type: "checkbox" }) : null;
  async function runSearch(after) {
    const q = sq.value.trim();
    if (!after) results.replaceChildren();
    if (!q) return;
    try {
      const res = await runQuery(contents && contents.checked ? textQuery(q) : q, bucket, after);
      for (const o of res.objects) o.bucket = o.bucket || bucket;
      if (!after) results.append(indexingNote(res, caps));
      results.append(h("p", { class: "muted" }, t("search.results", { n: res.objects.length, s: res.scanned })), searchTable(res.objects, false));
      if (res.truncated) results.append(h("button", { class: "ghost", onclick: (ev) => { ev.target.remove(); runSearch(res.next); } }, t("search.more")));
    } catch (e) { results.append(h("p", { class: "error" }, e.message + (e.hint ? " — " + e.hint : ""))); }
  }
  panel.append(h("form", { class: "row search", onsubmit: (ev) => { ev.preventDefault(); runSearch(); } }, sq,
    contents ? h("label", { class: "check", title: t("search.contentsHint") }, contents, " ", t("search.contents")) : "",
    h("button", { type: "submit" }, t("search.button")),
    h("button", { type: "button", class: "ghost", onclick: () => { sq.value = ""; results.replaceChildren(); } }, t("search.clear"))), results);

  // One page at a time with a pager: a folder can hold millions of entries
  // (and below a MinIO takeover every entry costs a read).
  const tbody = h("tbody");
  let files = []; // the previewable files of this page, for previous/next
  const listBase = "/buckets/" + enc(bucket) + "/objects?prefix=" + enc(prefix);
  const sizes = [50, 100, 200, 500, 1000];
  let perPage = 100;
  try { const v = Number(localStorage.getItem("pinion.perPage")); if (sizes.includes(v)) perPage = v; } catch (e) { /* storage blocked */ }
  const pages = [""]; // the after= of every page reached so far
  let page = 0;
  const sizeSel = h("select", { "aria-label": t("objects.perPage"), onchange: () => {
    perPage = Number(sizeSel.value);
    try { localStorage.setItem("pinion.perPage", String(perPage)); } catch (e) { /* ignore */ }
    pages.length = 1; load(0);
  } }, ...sizes.map((n) => h("option", { value: String(n), selected: n === perPage }, String(n))));
  const makePager = () => {
    const p = {
      first: h("button", { class: "ghost", onclick: () => load(0) }, "« " + t("objects.first")),
      prev: h("button", { class: "ghost", onclick: () => load(page - 1) }, "‹ " + t("objects.prev")),
      range: h("span", { class: "muted" }),
      next: h("button", { class: "ghost", onclick: () => load(page + 1) }, t("objects.next") + " ›"),
    };
    p.el = h("div", { class: "pager", hidden: true }, p.first, p.prev, p.range, p.next);
    return p;
  };
  const pagers = [makePager(), makePager()]; // above and below the table
  const setBusy = (busy) => {
    sizeSel.disabled = busy;
    for (const p of pagers) p.first.disabled = p.prev.disabled = p.next.disabled = busy;
  };

  const addRows = (data) => {
    for (const p of data.prefixes) {
      const rest = p.slice(prefix.length);
      tbody.append(h("tr", {}, h("td", {}, h("a", { class: "name", href: "#/b/" + enc(bucket) + "/" + p.split("/").map(enc).join("/") }, icon("folder"), rest)),
        h("td", { class: "num" }), h("td", { class: "hide-sm" }), h("td", {})));
    }
    for (const o of data.objects) {
      const dl = "api/buckets/" + enc(bucket) + "/download?key=" + enc(o.key);
      const kind = previewKind(o.key);
      const item = { bucket, key: o.key, size: o.size };
      if (kind) files.push(item);
      const histRow = h("tr", { hidden: true });
      const label = [icon(kindIcon(kind)), o.key.slice(prefix.length)];
      tbody.append(h("tr", {},
        h("td", {}, kind
          ? h("a", { class: "name mono", href: "#", title: t("preview"), onclick: (ev) => { ev.preventDefault(); openPreview(item, files); } }, label)
          : h("span", { class: "name mono" }, label)),
        h("td", { class: "num" }, fmtSize(o.size)),
        h("td", { class: "hide-sm" }, fmtDate(o.lastModified)),
        h("td", { class: "num" }, h("div", { class: "row" },
          kind ? h("button", { class: "ghost", onclick: () => openPreview(item, files) }, t("preview")) : "",
          h("a", { href: dl, download: "" }, t("download")),
          h("button", { class: "ghost", onclick: () => toggleVersions(histRow, o.key) }, t("versions")),
          h("button", { class: "danger", onclick: async () => {
            if (!confirm(t("confirm.object", { key: o.key }))) return;
            try { await api("DELETE", "/buckets/" + enc(bucket) + "/objects?key=" + enc(o.key)); toast(t("objects.deleted")); render(); } catch (e) { showErr(e); }
          } }, t("delete"))))), histRow);
    }
  };

  const loading = h("p", { class: "muted" }, t("objects.loading"));
  const empty = h("p", { class: "muted", hidden: true }, t("objects.empty"));
  const table = h("table", { hidden: true }, h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", { class: "num" }, t("col.size")),
    h("th", { class: "hide-sm" }, t("col.modified")), h("th", {}))), tbody);
  panel.append(h("div", { class: "row listbar" }, h("label", { class: "muted" }, t("objects.perPage"), " ", sizeSel), pagers[0].el),
    loading, empty, table, pagers[1].el);

  async function load(n) {
    if (n < 0 || n >= pages.length) return;
    setBusy(true);
    loading.hidden = false;
    let data;
    try {
      data = await api("GET", listBase + "&limit=" + perPage + (pages[n] ? "&after=" + enc(pages[n]) : ""));
    } catch (e) {
      loading.hidden = true; setBusy(false);
      if (n === 0) throw e;
      showErr(e); return;
    }
    page = n;
    pages.length = n + 1;
    if (data.truncated && data.next) pages.push(data.next);
    tbody.replaceChildren();
    files = [];
    addRows(data);
    const count = data.prefixes.length + data.objects.length;
    loading.hidden = true;
    empty.hidden = !(n === 0 && count === 0);
    table.hidden = count === 0;
    const from = n * perPage + 1;
    const text = count ? t("objects.range", { from: from.toLocaleString(), to: (from + count - 1).toLocaleString() }) : "";
    setBusy(false);
    const hasNext = !!(data.truncated && data.next);
    pagers.forEach((p, i) => {
      p.range.textContent = text;
      p.first.disabled = p.prev.disabled = n === 0;
      p.next.disabled = !hasNext;
      // No pager for a single page; the lower one only for long pages.
      p.el.hidden = (n === 0 && !hasNext) || (i === 1 && count < 20);
    });
  }
  await load(0);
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

  // Quota (needs the admin:GetBucketQuota permission; hidden without it).
  try {
    const q = await api("GET", "/buckets/" + enc(bucket) + "/quota");
    const size = h("input", { type: "text", value: q.size ? fmtSize(q.size).replace(/\s+/g, "") : "", placeholder: "500GiB", "aria-label": t("quota.title") });
    const pct = q.size ? Math.min(100, Math.round(100 * q.used / q.size)) : 0;
    main.append(h("section", { class: "panel" }, h("h2", {}, t("quota.title"), " ",
      q.size ? h("span", { class: "badge" + (pct >= 90 ? " warn" : " on") }, pct + "%") : h("span", { class: "badge" }, t("off"))),
      h("p", { class: "muted" }, t("quota.desc")),
      h("p", {}, q.size ? t("quota.used", { used: fmtSize(q.used), size: fmtSize(q.size), pct }) : t("quota.none", { used: fmtSize(q.used) })),
      h("div", { class: "row" }, size, h("button", { onclick: () => setQuota(size.value) }, t("trash.apply")),
        q.size ? h("button", { class: "ghost", onclick: () => setQuota("") }, t("quota.remove")) : "")));
  } catch (e) { /* no permission: the panel is not shown */ }

  if (me && me.admin) await textIndexPanel(main, bucket);

  async function setQuota(v) {
    try { await api("POST", "/buckets/" + enc(bucket) + "/quota", { size: v.trim() }); toast(t("quota.saved")); render(); } catch (e) { showErr(e); }
  }

  async function setTrash(n) {
    try { await api("POST", "/buckets/" + enc(bucket) + "/trash", { days: n }); toast(t("trash.saved")); render(); } catch (e) { showErr(e); }
  }
}

function fmtDuration(sec) {
  if (sec < 60) return t("ti.seconds");
  if (sec < 3600) return t("ti.minutes", { n: Math.round(sec / 60) });
  return t("ti.hours", { n: (sec / 3600).toFixed(1) });
}

function reasonText(r) {
  const k = "reason." + r;
  const s = t(k);
  return s === k ? r : s;
}

// enableTextSearch shows the estimate and enables text search for a bucket
// once the person agrees; ask=false enables without the question.
async function enableTextSearch(bucket, ask) {
  if (ask) {
    const d = await api("PUT", "/text-index/" + enc(bucket) + "?dryRun=true");
    const e = d.estimate || {};
    if (!confirm(t("ti.estimate", { bucket, n: e.objects, t: e.indexableObjects, size: fmtSize(e.estimatedIndexBytes || 0), time: fmtDuration(e.estimatedSeconds || 0) }))) return false;
  }
  await api("PUT", "/text-index/" + enc(bucket));
  toast(t("ti.enabled"));
  return true;
}

// textIndexPanel is the "Text search" section of a bucket (administrators).
async function textIndexPanel(main, bucket) {
  let st;
  try {
    st = (await api("GET", "/text-index/" + enc(bucket))).buckets[0];
  } catch (e) {
    if (e.code === "SearchUnavailable") {
      main.append(h("section", { class: "panel" }, h("h2", {}, t("ti.title")), h("p", { class: "muted" }, t("ti.unavailable"))));
    }
    return; // no permission: the panel is not shown
  }
  if (!st) return;
  const pct = Math.floor(100 * (st.progress || 0));
  const sec = h("section", { class: "panel" }, h("h2", {}, t("ti.title"), " ",
    !st.enabled ? h("span", { class: "badge" }, t("off"))
      : st.backfillDone ? h("span", { class: "badge on" }, t("ti.ready")) : h("span", { class: "badge warn" }, t("ti.indexing", { p: pct }))),
  h("p", { class: "muted" }, t("ti.desc")));
  if (!st.enabled) {
    sec.append(h("div", { class: "row" }, h("button", { onclick: async () => {
      try { if (await enableTextSearch(bucket, true)) render(); } catch (e) { showErr(e); }
    } }, t("ti.enable"))));
    main.append(sec);
    return;
  }
  if (!st.backfillDone) sec.append(h("progress", { max: "100", value: String(pct), "aria-label": t("ti.indexing", { p: pct }) }));
  sec.append(h("p", {}, t("ti.stats", { n: st.objects, k: st.skipped, size: fmtSize(st.diskBytes || 0), time: st.updated ? fmtDate(st.updated) : "-" })));
  if ((st.bundles || []).length) sec.append(h("p", { class: "muted" }, t("ti.bundles", { b: st.bundles.length, m: st.bundles.map((b) => b.match).join(", "), n: st.documents || 0 })));
  if (st.retry) sec.append(h("p", { class: "muted" }, t("ti.retry", { n: st.retry })));
  if (st.mergeNote) sec.append(h("p", { class: "notice" }, st.mergeNote));
  const skipped = h("div");
  async function showSkipped(after) {
    try {
      const r = await api("GET", "/text-index/" + enc(bucket) + "/skipped?limit=100" + (after ? "&after=" + enc(after) : ""));
      if (!after) skipped.replaceChildren();
      if (!r.objects.length && !after) { skipped.append(h("p", { class: "muted" }, t("ti.none"))); return; }
      skipped.append(h("table", {}, h("tbody", {}, r.objects.map((o) => h("tr", {}, h("td", { class: "mono" }, o.key), h("td", {}, reasonText(o.reason)))))));
      if (r.truncated) skipped.append(h("button", { class: "ghost", onclick: (ev) => { ev.target.remove(); showSkipped(r.next); } }, t("search.more")));
    } catch (e) { showErr(e); }
  }
  sec.append(h("div", { class: "row" },
    st.skipped ? h("button", { class: "ghost", onclick: () => showSkipped("") }, t("ti.skipped")) : "",
    h("button", { class: "ghost", onclick: async () => {
      if (!confirm(t("ti.confirmReindex", { bucket }))) return;
      try { await api("POST", "/text-index/" + enc(bucket) + "/reindex"); toast(t("ti.reindexing")); render(); } catch (e) { showErr(e); }
    } }, t("ti.reindex")),
    h("button", { class: "danger", onclick: async () => {
      if (!confirm(t("ti.confirmDisable", { bucket }))) return;
      try { await api("DELETE", "/text-index/" + enc(bucket)); toast(t("ti.disabled")); render(); } catch (e) { showErr(e); }
    } }, t("ti.disable"))), skipped);
  main.append(sec);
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

// ---------------------------------------------------------------- preview

// The extensions previewed (the server serves them with a fixed type; keep
// in step with previewTypes and textExts in console.go).
const PREVIEW = {
  image: "jpg jpeg png gif webp avif bmp ico svg",
  video: "mp4 m4v webm ogv mov",
  audio: "mp3 m4a aac wav ogg oga opus flac",
  pdf: "pdf",
  text: "txt text log md markdown csv tsv json jsonl ndjson xml yaml yml toml ini conf cfg env html htm css js mjs ts tsx jsx go py rb rs java kt c h cc cpp hpp cs php sh bash zsh ps1 bat sql graphql proto tf hcl dockerfile makefile gitignore properties srt vtt",
};
const previewExt = {};
for (const [kind, exts] of Object.entries(PREVIEW)) for (const e of exts.split(" ")) previewExt[e] = kind;
const TEXT_MAX = 256 * 1024;

function previewKind(key) {
  const name = key.slice(key.lastIndexOf("/") + 1).toLowerCase();
  return previewExt[name.slice(name.lastIndexOf(".") + 1)] || "";
}
function kindIcon(kind) { return { image: "image", video: "film", audio: "music" }[kind] || "file"; }

// openPreview shows a file in a dialog; list holds the files of the page
// for the previous/next buttons and the arrow keys.
function openPreview(item, list) {
  let dlg = $("#preview");
  if (!dlg) {
    dlg = h("dialog", { id: "preview", class: "preview", tabindex: "-1" });
    dlg.addEventListener("click", (ev) => { if (ev.target === dlg) dlg.close(); });
    dlg.addEventListener("close", () => dlg.replaceChildren());
    document.body.append(dlg);
  }
  let i = list.indexOf(item);
  const show = (it) => {
    const url = "api/buckets/" + enc(it.bucket) + "/download?key=" + enc(it.key);
    const kind = previewKind(it.key);
    const body = h("div", { class: "pv-body" });
    const step = (d) => { if (i >= 0 && list[i + d]) { i += d; show(list[i]); } };
    const nav = (d, ic, label) => h("button", { class: "ghost icon", title: label, "aria-label": label, disabled: !(i >= 0 && list[i + d]), onclick: () => step(d) }, icon(ic));
    dlg.onkeydown = (ev) => {
      if (ev.key === "ArrowLeft") { ev.preventDefault(); step(-1); }
      if (ev.key === "ArrowRight") { ev.preventDefault(); step(1); }
    };
    dlg.replaceChildren(
      h("header", { class: "pv-head" },
        h("span", { class: "pv-name mono", title: it.key }, it.key),
        h("span", { class: "muted pv-size" }, fmtSize(it.size)),
        list.length > 1 ? [nav(-1, "left", t("preview.prev")), nav(1, "right", t("preview.next"))] : "",
        h("a", { class: "btn ghost", href: url, download: "" }, icon("download"), t("download")),
        h("button", { class: "ghost icon", title: t("close"), "aria-label": t("close"), onclick: () => dlg.close() }, icon("close"))),
      body);
    if (dlg.open) dlg.focus(); // the arrow keys keep working after the buttons are replaced
    const src = url + "&inline=1";
    const failed = () => body.replaceChildren(h("p", { class: "error" }, t("preview.failed")));
    if (kind === "image") body.append(h("img", { src, alt: it.key, onerror: failed }));
    else if (kind === "video") body.append(h("video", { src, controls: true, autoplay: true, onerror: failed }));
    else if (kind === "audio") body.append(h("audio", { src, controls: true, autoplay: true, onerror: failed }));
    else if (kind === "pdf") body.append(h("iframe", { src, title: it.key }));
    else {
      const pre = h("pre", { class: "pv-text" }, t("objects.loading"));
      body.append(pre);
      fetch(src, { headers: { Range: "bytes=0-" + (TEXT_MAX - 1) }, credentials: "same-origin" }).then(async (r) => {
        if (!r.ok) throw new Error();
        pre.textContent = new TextDecoder().decode(await r.arrayBuffer());
        if (it.size > TEXT_MAX) body.append(h("p", { class: "hint" }, t("preview.cut", { n: fmtSize(TEXT_MAX) })));
      }).catch(failed);
    }
  };
  show(item);
  if (!dlg.open) dlg.showModal();
}

// mayText reports a query that may hold a text: term. Such queries are
// sent in a request body and never put in the address (the browser
// history keeps addresses).
function mayText(q) { return /text\s*[:=!<>~^]/i.test(q); }

// textQuery turns words into one text: term.
function textQuery(words) { return 'text:"' + words.replace(/\\/g, "\\\\").replace(/"/g, '\\"') + '"'; }

// A text: query handed from the search box of the app bar to the search
// page (kept in memory only).
let pendingQuery = "";

// snippetEl shows the text around a term; the term is marked. The text is
// object content: it is inserted as text, never as markup.
function snippetEl(sn) {
  return h("div", { class: "snippet" }, h("span", { class: "badge" }, t("field." + sn.field)), " ",
    sn.parts.map((p) => p.hit ? h("mark", {}, p.text) : p.text));
}

// documentsEl lists the matching documents of a bundle (an object holding
// many documents, such as JSON Lines): key, group, time and snippets. All
// of it is object content: inserted as text, never as markup.
function documentsEl(o) {
  const docs = o.documents || [];
  if (!docs.length) return "";
  const more = (o.documentsMatched || 0) - docs.length;
  return h("ul", { class: "docs" }, docs.map((d) => h("li", {},
    h("div", { class: "doc-head" }, h("span", { class: "mono" }, d.key),
      d.group ? h("span", { class: "badge" }, d.group) : "",
      d.time ? h("span", { class: "muted" }, fmtDate(d.time)) : "",
      h("span", { class: "muted" }, t("docs.line", { n: d.line }))),
    (d.snippets || []).map(snippetEl))),
    more > 0 ? h("li", { class: "muted" }, t("docs.more", { n: more })) : "");
}

// searchTable renders search hits (with a bucket column when searching
// every bucket), with their snippets.
function searchTable(objects, withBucket) {
  const tb = h("tbody");
  for (const o of objects) {
    const name = previewKind(o.key)
      ? h("a", { class: "name mono", href: "#", title: t("preview"), onclick: (ev) => { ev.preventDefault(); openPreview({ bucket: o.bucket, key: o.key, size: o.size }, []); } }, icon(kindIcon(previewKind(o.key))), o.key)
      : h("span", { class: "name mono" }, icon("file"), o.key);
    tb.append(h("tr", {},
      withBucket ? h("td", {}, h("a", { class: "name", href: "#/b/" + enc(o.bucket) + "/" }, icon("bucket"), o.bucket)) : "",
      h("td", {}, name, (o.snippets || []).map(snippetEl), documentsEl(o),
        !(o.snippets || []).length && !(o.documents || []).length && (o.textFields || []).length ? h("div", { class: "snippet" }, o.textFields.map((f) => h("span", { class: "badge" }, t("field." + f)))) : ""),
      h("td", { class: "num" }, fmtSize(o.size)),
      h("td", { class: "hide-sm" }, fmtDate(o.modified)),
      h("td", { class: "hide-sm" }, Object.entries(o.tags || {}).map(([k, v]) => h("span", { class: "badge" }, k + "=" + v))),
      h("td", { class: "num" }, h("a", { href: "api/buckets/" + enc(o.bucket) + "/download?key=" + enc(o.key), download: "" }, t("download")))));
  }
  return h("table", {}, h("thead", {}, h("tr", {}, withBucket ? h("th", {}, t("col.bucket")) : "", h("th", {}, t("col.name")),
    h("th", { class: "num" }, t("col.size")), h("th", { class: "hide-sm" }, t("col.modified")), h("th", { class: "hide-sm" }), h("th", {}))), tb);
}

// searchCaps tells whether text search is available and where.
async function searchCaps() {
  try { return await api("GET", "/search/capabilities"); } catch (e) { return { text: false, buckets: [] }; }
}

// runQuery searches: a query that may hold text: terms with POST, others
// with GET as before.
async function runQuery(q, bucket, after) {
  if (mayText(q)) return api("POST", "/search", { q, bucket: bucket || "", after: after || "" });
  return api("GET", "/search?q=" + enc(q) + (bucket ? "&bucket=" + enc(bucket) : "") + (after ? "&after=" + enc(after) : ""));
}

// indexingNote warns about buckets whose index is not complete.
function indexingNote(res, caps) {
  if (!res.indexing || !res.indexing.length) return "";
  const pct = (b) => { const c = (caps.buckets || []).find((x) => x.bucket === b); return c ? Math.floor(100 * c.progress) : 0; };
  return h("p", { class: "notice" }, res.indexing.map((b) => t("search.indexing", { b, p: pct(b) })).join(" "));
}

async function viewSearch(main, query) {
  // A text query must not stay in the address: move it into the page.
  if (mayText(query)) {
    pendingQuery = query;
    history.replaceState(null, "", "#/search");
    query = "";
  }
  if (!query && pendingQuery) { query = pendingQuery; pendingQuery = ""; }
  const caps = await searchCaps();
  const textOn = caps.text && caps.buckets.length > 0;
  const q = h("input", { type: "search", class: "grow", value: query, "aria-label": t("search.button"), placeholder: t("search.placeholder") });
  const contents = textOn ? h("input", { type: "checkbox", id: "search-contents" }) : null;
  const results = h("div");
  const submit = (ev) => {
    ev.preventDefault();
    const v = q.value.trim();
    if (!v) return;
    if ((contents && contents.checked) || mayText(v)) {
      if (location.hash !== "#/search") history.replaceState(null, "", "#/search");
      results.replaceChildren();
      more(contents && contents.checked ? textQuery(v) : v, "").catch(showErr);
      return;
    }
    go("#/search/" + enc(v));
  };
  main.append(pageHead(t("search.title"), t("search.lead")),
    h("form", { class: "row search", onsubmit: submit }, q, btn("search", t("search.button"), { type: "submit" })),
    contents ? h("label", { class: "check", title: t("search.contentsHint") }, contents, " ", t("search.contents")) : "",
    results);
  async function more(qq, after) {
    let res;
    try { res = await runQuery(qq, "", after); } catch (e) { results.append(h("p", { class: "error" }, e.message + (e.hint ? " — " + e.hint : ""))); return; }
    if (!after) results.append(indexingNote(res, caps));
    results.append(h("p", { class: "muted" }, t("search.results", { n: res.objects.length, s: res.scanned }),
      res.sort === "relevance" && mayText(qq) ? " · " + t("search.byRelevance") : ""),
    res.objects.length ? h("section", { class: "panel flush" }, searchTable(res.objects, true)) : "");
    if (res.truncated) results.append(h("button", { class: "ghost", onclick: (ev) => { ev.target.remove(); more(qq, res.next).catch(showErr); } }, t("search.more")));
  }
  if (!query) {
    const ex = ["size>100MB", "modified<7d", "key^logs/", "tag.project=x", "type=image/png"];
    results.append(h("p", { class: "muted" }, t("search.examples"), ": ",
      ex.map((e) => h("a", { class: "badge chip", href: "#/search/" + enc(e) }, e))));
    q.focus();
    return;
  }
  await more(query, "");
}

function fmtUptime(s) {
  const d = Math.floor(s / 86400), hr = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60);
  return (d ? d + "d " : "") + (d || hr ? hr + "h " : "") + m + "m";
}

async function viewAbout(main) {
  const info = await api("GET", "/info");
  const srv = info.server;
  main.append(pageHead(t("about.title"), t("about.signedIn") + " " + info.user + (info.admin ? " · " + t("role.admin") : "")));
  if (!srv) { main.append(h("section", { class: "panel" }, h("p", { class: "muted" }, t("about.noadmin")))); return; }
  const stat = (k, v) => h("div", { class: "stat" }, h("div", { class: "k" }, k), h("div", { class: "v" }, v));
  main.append(h("div", { class: "stats" },
    stat(t("about.version"), srv.version || "?"),
    stat(t("about.uptime"), fmtUptime(srv.uptimeSeconds || 0)),
    stat(t("about.buckets"), String(srv.buckets || 0)),
    stat(t("about.users"), String(srv.users || 0)),
    stat(t("about.level"), String(srv.protectionLevel || 0))));
  const row = (k, v) => v ? h("tr", {}, h("th", {}, k), h("td", { class: "mono" }, v)) : "";
  main.append(h("section", { class: "panel" }, h("table", { class: "kv" }, h("tbody", {},
    row(t("about.commit"), srv.commit), row(t("about.deployment"), srv.deploymentId), row(t("about.region"), srv.region),
    row(t("about.drives"), (srv.drives || []).join(", ")), srv.dev ? row(t("about.dev"), "on") : ""))));
  try {
    const ps = (await api("GET", "/plugins")).plugins || [];
    if (ps.length) {
      main.append(h("section", { class: "panel flush" }, h("h2", { class: "pad" }, t("about.plugins")), h("table", {},
        h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", {}, t("col.api")), h("th", {}, t("col.state")),
          h("th", { class: "num" }, t("col.calls")), h("th", { class: "num" }, t("col.failures")))),
        h("tbody", {}, ps.map((p) => h("tr", {}, h("td", { class: "mono" }, p.name + (p.version ? " " + p.version : "")), h("td", { class: "mono" }, p.api || ""),
          h("td", {}, h("span", { class: "badge" + (p.state === "ready" ? " on" : " warn"), title: p.lastError || "" }, p.state)),
          h("td", { class: "num" }, String(p.calls || 0)), h("td", { class: "num" }, String(p.failures || 0))))))));
    }
  } catch (e) { /* no plugins, or no permission */ }
}

// ---------------------------------------------------------------- chrome

// chrome updates the app bar and the sidebar for the signed-in user.
function chrome(hash) {
  document.querySelectorAll("[data-i18n]").forEach((el) => { el.textContent = t(el.dataset.i18n); });
  document.querySelectorAll("[data-i18n-placeholder]").forEach((el) => { el.placeholder = t(el.dataset.i18nPlaceholder); });
  document.querySelectorAll("[data-i18n-title]").forEach((el) => { el.title = t(el.dataset.i18nTitle); el.setAttribute("aria-label", el.title); });
  const signed = !!me;
  document.body.classList.toggle("signed-out", !signed);
  $("#side").hidden = !signed;
  $("#gsearch").hidden = !signed;
  $("#usermenu").hidden = !signed;
  $("#menu").hidden = !signed;
  $("#help").hidden = !signed;
  $("#lang-login").hidden = signed;
  document.querySelectorAll(".admin-only").forEach((el) => { el.hidden = !(me && me.admin); });
  if (signed) {
    $("#who").textContent = me.user;
    $("#who-role").textContent = me.admin ? t("role.admin") : t("role.user");
    $("#avatar").textContent = (me.user || "?").slice(0, 1).toUpperCase();
    $("#avatar").title = me.user;
  }
  const route = hash.startsWith("#/b/") ? "buckets" : (hash.slice(2).split("/")[0] || "buckets");
  document.querySelectorAll("#nav a").forEach((a) => {
    const on = a.dataset.route === route;
    a.classList.toggle("active", on);
    if (on) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  });
  if (route !== "search") $("#gq").value = "";
  document.body.classList.remove("nav-open");
  $("#scrim").hidden = true;
  closeMenu();
  if (me && me.admin) {
    api("GET", "/approvals?status=pending").then((d) => {
      const n = (d.approvals || []).length;
      const c = $("#approvals-count");
      c.textContent = String(n);
      c.hidden = n === 0;
    }).catch(() => {});
  }
}

function closeMenu() {
  $("#menu-panel").hidden = true;
  $("#avatar").setAttribute("aria-expanded", "false");
}

// ---------------------------------------------------------------- router

async function render() {
  document.documentElement.lang = lang;
  const main = $("#main");
  main.replaceChildren();
  const hash = location.hash || "#/buckets";
  if (!me && hash !== "#/login") {
    try { me = await api("GET", "/session"); } catch (e) { if (e.status !== 401) showErr(e); go("#/login"); return; }
  }
  chrome(hash);
  main.scrollTop = 0;
  try {
    if (hash === "#/login") { if (me) { go("#/buckets"); return; } viewLogin(main); }
    else if (hash.startsWith("#/b/")) {
      const rest = hash.slice(4);
      const i = rest.indexOf("/");
      const bucket = decodeURIComponent(i < 0 ? rest : rest.slice(0, i));
      const prefix = i < 0 ? "" : rest.slice(i + 1).split("/").map(decodeURIComponent).join("/");
      await viewBucket(main, bucket, prefix);
    }
    else if (hash === "#/search" || hash.startsWith("#/search/")) await viewSearch(main, decodeURIComponent(hash.slice(9)));
    else if (hash === "#/about") await viewAbout(main);
    else if (hash === "#/setup") viewSetup(main);
    else if (hash === "#/protection") await viewProtection(main);
    else if (hash === "#/users") await viewUsers(main);
    else if (hash === "#/approvals" || hash === "#/approvals/all") await viewApprovals(main, hash === "#/approvals/all");
    else await viewBuckets(main);
  } catch (e) { if (e.status !== 401) { showErr(e); main.append(h("section", { class: "panel" }, h("p", { class: "error" }, e.message))); } }
}

window.addEventListener("hashchange", render);
document.addEventListener("DOMContentLoaded", () => {
  document.querySelectorAll("[data-icon]").forEach((el) => el.prepend(icon(el.dataset.icon)));
  $("#menu").append(icon("menu"));
  for (const sel of [$("#lang"), $("#lang-login")]) {
    sel.value = lang;
    sel.addEventListener("change", () => {
      lang = sel.value;
      $("#lang").value = lang;
      $("#lang-login").value = lang;
      try { localStorage.setItem("pinion.lang", lang); } catch (e) { /* ignore */ }
      render();
    });
  }
  $("#logout").prepend(icon("logout"));
  $("#logout").addEventListener("click", async () => {
    try { await api("POST", "/logout"); } catch (e) { /* ignore */ }
    me = null;
    go("#/login");
  });
  $("#avatar").addEventListener("click", (ev) => {
    ev.stopPropagation();
    const p = $("#menu-panel");
    p.hidden = !p.hidden;
    $("#avatar").setAttribute("aria-expanded", String(!p.hidden));
  });
  $("#menu-panel").addEventListener("click", (ev) => ev.stopPropagation());
  document.addEventListener("click", closeMenu);
  $("#menu").addEventListener("click", () => {
    const open = !document.body.classList.contains("nav-open");
    document.body.classList.toggle("nav-open", open);
    $("#scrim").hidden = !open;
  });
  $("#scrim").addEventListener("click", () => { document.body.classList.remove("nav-open"); $("#scrim").hidden = true; });
  $("#gsearch").addEventListener("submit", (ev) => {
    ev.preventDefault();
    const q = $("#gq").value.trim();
    if (mayText(q)) {
      // Text searches never go in the address.
      pendingQuery = q;
      go("#/search");
      return;
    }
    go(q ? "#/search/" + enc(q) : "#/search");
  });
  document.addEventListener("keydown", (ev) => {
    const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement && document.activeElement.tagName);
    if (((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "k") || (ev.key === "/" && !typing)) {
      if ($("#gsearch").hidden) return;
      ev.preventDefault();
      $("#gq").focus();
      $("#gq").select();
    } else if (ev.key === "Escape") {
      closeMenu();
      if (document.activeElement === $("#gq")) $("#gq").blur();
    }
  });
  render();
});
