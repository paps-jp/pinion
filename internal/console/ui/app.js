// SPDX-License-Identifier: MIT OR Apache-2.0
// Pinion Console: plain JavaScript, no build step. All text is inserted with
// textContent (never innerHTML) so object keys cannot inject markup.
"use strict";

const I18N = {
  ja: {
    "nav.buckets": "バケット", "nav.setup": "セットアップ", "nav.protection": "保護レベル", "nav.users": "ユーザーと権限", "nav.approvals": "承認",
    "search.placeholder": "検索（例：tag.project=x size>1MB modified<7d key^logs/）", "search.button": "検索", "search.clear": "クリア",
    "search.results": "{n} 件（{s} 件を調べました）", "search.more": "さらに表示",
    "approvals.title": "AI エージェントの書き込みの承認", "approvals.none": "承認待ちの依頼はありません。", "approvals.approve": "承認して実行", "approvals.reject": "却下",
    "approvals.hint": "pinion mcp --allow-write で動く AI エージェントの書き込みは、ここで承認するまで実行されません。承認すると、エージェント自身の権限で実行されます。",
    "approvals.all": "すべて表示", "approvals.pending": "承認待ちのみ", "approvals.confirm": "{s}\n\nこの操作を実行しますか？",
    "col.requester": "依頼者", "col.user": "ユーザー", "col.summary": "内容", "col.expires": "期限",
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
    "prot.trashOff": "{name}：ゴミ箱を有効にする", "prot.offsite": "別のサーバーへ自動で写す：別の Pinion なら上の「バックアップを設定」で受け取りコードを入れるだけです。ほかの S3 なら、下の「レプリケーションの送り先」で送り先を登録し、各バケットの「設定」で有効にします",
    "prot.backupCfg": "IAM とバケットの設定をバックアップする：下の「設定のバックアップ」からダウンロードします",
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
    "search.title": "検索", "search.lead": "すべてのバケットから、キー・サイズ・更新日時・タグで探します。中身の検索を有効にしたバケットは、「中身も探す」に印を付けると、オブジェクトの中身からも探します。", "col.bucket": "バケット",
    "search.examples": "例", "buckets.lead": "{n} 個のバケット", "buckets.new": "バケットを作成",
    "buckets.emptyLead": "用途を選ぶだけで、おすすめの設定のバケットを作れます。",
    "about.title": "このサーバーについて", "about.version": "バージョン", "about.commit": "コミット", "about.deployment": "デプロイメント ID",
    "about.uptime": "稼働時間", "about.region": "リージョン", "about.buckets": "バケット数", "about.users": "IAM ユーザー数",
    "about.level": "保護レベル", "about.drives": "ドライブ", "about.dev": "開発モード", "about.noadmin": "サーバーの詳しい情報は管理者だけが見られます。",
    "about.docs": "ドキュメント", "about.signedIn": "サインイン中", "online": "稼働中",
    "search.contents": "中身も探す", "search.contentsHint": "文書・PDF・Office などの中身から、入れた言葉を探します（中身の検索を有効にしたバケットだけ）。",
    "search.indexing": "{b} は索引を作っている途中です（{p}%）。結果が欠けることがあります。",
    "search.byRelevance": "関連する順", "search.byName": "名前の順",
    "field.title": "表題", "field.heading": "見出し", "field.description": "説明", "field.alt": "画像の説明", "field.body": "本文",
    "docs.line": "{n} 行目", "docs.more": "ほかに {n} 件の文書",
    "ti.title": "中身の検索", "ti.desc": "このバケットのオブジェクトの中身（テキスト・Markdown・HTML・JSON・PDF・Office）を索引して、検索で探せるようにします。索引はこのサーバーの中にあり、オブジェクトからいつでも作り直せます。",
    "ti.enable": "中身で探せるようにする", "ti.disable": "無効にする", "ti.reindex": "作り直す", "ti.skipped": "索引できなかったオブジェクトを見る",
    "ti.estimate": "{bucket}：{n} 個のオブジェクトのうち、約 {t} 個が中身を索引できる形式です。索引の大きさは約 {size}、作り終えるまで {time}の見込みです。始めますか？",
    "ti.confirmDisable": "{bucket} の中身の検索を無効にし、索引を捨てます。よろしいですか？",
    "ti.confirmReindex": "{bucket} の索引を捨てて作り直します。終わるまで、中身の検索の結果が欠けます。よろしいですか？",
    "ti.enabled": "中身の検索を有効にしました。索引はバックグラウンドで作ります。", "ti.disabled": "中身の検索を無効にしました", "ti.reindexing": "作り直しを始めました",
    "ti.ready": "使えます", "ti.indexing": "索引中 {p}%", "ti.unavailable": "中身の検索のプラグイン（pinion-search-text）が動いていません。",
    "ti.stats": "索引したオブジェクト {n} 個・索引できなかったオブジェクト {k} 個・索引の大きさ {size}・最後の更新 {time}",
    "ti.bundles": "束の決まり {b} 個 ({m})・索引した文書 {n} 件",
    "ti.retry": "本文の取り出し処理が新しくなったので、{n} 個を索引し直しています。", "ti.none": "索引できなかったオブジェクトはありません。",
    "ti.minutes": "{n} 分ほど", "ti.seconds": "1 分未満", "ti.hours": "{n} 時間ほど",
    "reason.too-large": "大きすぎる", "reason.encrypted": "暗号化されている", "reason.encrypted-file": "暗号化されたファイル",
    "reason.unsupported-format": "読めない形式", "reason.unsupported-charset": "読めない文字コード", "reason.unsupported-font": "読めない字体",
    "reason.binary": "テキストを含まない形式", "reason.no-text": "文字が無い", "reason.damaged-file": "壊れている",
    "reason.extract-failed": "本文の取り出しに失敗", "reason.read-failed": "読めなかった", "reason.too-large-inflated": "展開すると大きすぎる",
    "create.text": "中身で探せるようにする",
    "about.plugins": "プラグイン", "col.state": "状態", "col.api": "拡張点", "col.calls": "呼び出し", "col.failures": "失敗",
    "iam.lead": "ユーザー、グループ、ポリシー、アクセスキーを管理します。", "iam.leadSelf": "自分のアクセスキーを管理します。",
    "iam.users": "ユーザー", "iam.groups": "グループ", "iam.policies": "ポリシー", "iam.keys": "アクセスキー",
    "iam.usersLead": "ユーザーの権限は、付けたポリシーと、入っているグループのポリシーを合わせたものです。",
    "iam.groupsLead": "グループに付けたポリシーは、メンバー全員に効きます。無効にしたグループのポリシーは効きません。",
    "iam.policiesLead": "ポリシーは、許す（または拒む）操作とバケットを JSON で書いたものです。組み込みのものは変えられません。",
    "iam.keysLead": "アクセスキー（サービスアカウント）は、持ち主の権限で動く別の鍵です。アプリや CI に渡し、要らなくなったら消せます。",
    "iam.keysLeadSelf": "自分の権限で動く別の鍵を作れます。アプリや CI に渡し、要らなくなったら消せます。",
    "iam.edit": "編集", "iam.view": "表示", "iam.save": "保存", "iam.nothing": "選べるものがありません。",
    "iam.editUser": "ユーザー {name} を編集", "iam.akHint": "英数字と = , . @ _ + - の 3〜128 文字。後から変えられません。",
    "iam.policiesHint": "何も付けないと、グループのポリシーだけが効きます。",
    "iam.newSecret": "鍵を作り直す", "iam.confirmSecret": "{name} のシークレットキーを作り直しますか？今の鍵はすぐに使えなくなります。",
    "iam.keyTitle": "新しい鍵", "iam.keyOnce": "シークレットキーは今だけ表示されます。コピーして安全な場所に保存してください。",
    "iam.copied": "コピーしました", "iam.copyFailed": "コピーできませんでした。選んでコピーしてください。",
    "iam.members": "メンバー", "iam.addGroup": "グループを追加", "iam.editGroup": "グループ {name} を編集",
    "iam.groupPoliciesHint": "メンバー全員に効きます。", "iam.confirmGroup": "グループ {name} を削除しますか？メンバーのユーザーは残ります。",
    "iam.noGroups": "グループはまだありません。", "iam.groupMark": "（グループ）",
    "iam.addPolicy": "ポリシーを追加", "iam.policyTitle": "ポリシー {name}", "iam.document": "ポリシーの文書（JSON）",
    "iam.documentHint": "AWS IAM と同じ書き方です。BUCKET を実際のバケット名に変えてください。",
    "iam.builtinHint": "組み込みのポリシーは変えられません。「コピーして新しく作る」で、これをもとにしたポリシーを作れます。", "iam.copyAs": "コピーして新しく作る",
    "iam.badJSON": "JSON として読めません：{e}", "iam.usedBy": "使っているユーザーとグループ", "iam.builtin": "組み込み",
    "iam.confirmPolicy": "ポリシー {name} を削除しますか？", "iam.addKey": "アクセスキーを作成", "iam.owner": "持ち主",
    "iam.ownerHint": "鍵は持ち主の権限で動きます。", "iam.description": "説明", "iam.expires": "有効期限",
    "iam.expiresHint": "空なら期限なし。その日の終わりに使えなくなります。", "iam.keyPolicy": "さらに絞るポリシー（任意）",
    "iam.keyPolicyHint": "持ち主の権限のうち、このポリシーでも許す操作だけができるようになります。",
    "iam.limited": "絞り込みあり", "iam.never": "なし", "iam.confirmKey": "アクセスキー {name} を削除しますか？この鍵はすぐに使えなくなります。",
    "iam.noKeys": "アクセスキーはまだありません。",
    "bucket.objects": "オブジェクト", "bucket.settings": "設定",
    "set.versioningDesc": "有効にすると、上書きや削除の前のバージョンを残します。ゴミ箱、Object Lock、レプリケーションに必要です。",
    "set.enable": "有効にする", "set.suspend": "一時停止", "set.confirmSuspend": "バージョニングを一時停止しますか？これからの上書きと削除では、前のバージョンが残りません（今あるバージョンは残ります）。",
    "set.lockKeepsVersioning": "Object Lock が有効なバケットでは、バージョニングを止められません。", "set.daysUnit": "日",
    "set.lock": "Object Lock", "set.lockDesc": "書いたバージョンを、決めた期間だけ消せない・書き換えられないようにします。ランサムウェアや誤操作からデータを守ります。",
    "set.lockForever": "Object Lock は一度有効にすると無効に戻せません。バージョニングも止められなくなります（既定の保持期間はあとから変えたり外したりできます）。",
    "set.mode": "モード", "set.mode.GOVERNANCE": "GOVERNANCE（権限があれば解除できる）", "set.mode.COMPLIANCE": "COMPLIANCE（誰も解除できない）",
    "set.modeHint": "既定の保持期間は、このあと書くバージョンに付きます。今あるバージョンは変わりません。",
    "set.enableLock": "Object Lock を有効にする", "set.clearDefault": "既定の保持期間を外す", "set.lockNoDefault": "有効（既定なし）", "set.years": "{n} 年",
    "set.confirmLock": "バケット {name} で Object Lock を有効にしますか？無効には戻せません。",
    "set.confirmCompliance": "COMPLIANCE モードでは、このあと書くバージョンを {n} 日間、root を含めて誰も消せません。よろしいですか？",
    "set.lc.title": "ライフサイクルのルール", "set.lc.desc": "条件に合うオブジェクトを自動で消すルールです（ゴミ箱のルールは上の「ゴミ箱」で設定します）。",
    "set.lc.add": "ルールを追加", "set.lc.actions": "すること", "set.lc.actionsHint": "使う欄にだけ数を入れます。同じ名前のルールは置き換わります。",
    "set.lc.expireIn": "日たったオブジェクトを消す", "set.lc.noncurrentIn": "日たった古いバージョンを消す", "set.lc.keepIn": "個の古いバージョンは日数に関係なく残す",
    "set.lc.abortIn": "日たっても終わらないアップロードを片付ける",
    "set.lc.expire": "{n} 日で消す", "set.lc.expireDate": "{d} に消す", "set.lc.noncurrent": "古いバージョンを {n} 日で消す",
    "set.lc.noncurrentKeep": "古いバージョンを {n} 日で消す（新しい {k} 個は残す）", "set.lc.markers": "不要な削除マーカーを消す",
    "set.lc.abort": "途中のアップロードを {n} 日で片付ける", "set.lc.other": "タグ・サイズの条件あり（CLI で設定）",
    "set.lc.confirmDelete": "ルール {name} を削除しますか？", "set.prefix": "対象のキーの先頭（prefix）", "set.prefixHint": "空ならバケットのすべてのキーが対象です。",
    "set.allKeys": "（すべて）",
    "set.rep.title": "レプリケーション", "set.rep.desc": "新しいバージョンを、別の S3 のバケットへ自動で写します（バージョニングを有効にします）。",
    "set.rep.add": "送り先を追加", "set.rep.target": "送り先", "set.rep.markers": "削除（削除マーカー）も写す",
    "set.rep.addHint": "このあと書いたバージョンから写します。今あるオブジェクトは「今あるオブジェクトを送る」で写します。",
    "set.rep.noTargets": "送り先がまだ登録されていません。「保護レベル」ページの「レプリケーションの送り先」で追加してください。",
    "set.rep.toProtection": "保護レベルのページを開く", "set.rep.withMarkers": "削除も写す", "set.rep.noMarkers": "削除は写さない",
    "set.rep.confirmDelete": "{name} へのレプリケーションをやめますか？送り先のデータは残ります。",
    "set.rep.resync": "今あるオブジェクトを送る", "set.rep.resyncDone": "{n} 個のバージョンを送る準備をしました", "set.rep.resyncRunning": "裏で続けています。進み具合は保護レベルのページで確かめられます。",
    "set.pol.access": "アクセス（バケットポリシー）", "set.pol.desc": "鍵を持たない人や、ほかのユーザーに許す操作を JSON で書きます。",
    "set.pol.custom": "設定あり", "set.pol.title": "バケットポリシー", "set.pol.hint": "AWS S3 のバケットポリシーと同じ書き方です。",
    "set.pol.add": "ポリシーを書く", "set.pol.makePublic": "誰でも読めるようにする", "set.pol.remove": "ポリシーを外す",
    "set.pol.confirmPublic": "バケット {name} のオブジェクトを、鍵なしで誰でも読めるようにしますか？", "set.pol.confirmDelete": "バケットポリシーを外しますか？",
    "rep.title": "レプリケーションの送り先", "rep.desc": "バケットを写す先の S3（別の Pinion や MinIO、AWS S3 など）を登録します。どのバケットを写すかは、各バケットの「設定」で決めます。",
    "rep.add": "送り先を登録", "rep.id": "名前", "rep.idHint": "英小文字・数字・- の 63 文字まで。", "rep.endpoint": "エンドポイント",
    "rep.bucket": "送り先のバケット", "rep.bucketHint": "送り先にあらかじめ作っておきます（バージョニングを有効にしておきます）。", "rep.region": "リージョン（任意）",
    "rep.keyHint": "送り先で書き込める鍵。暗号化して保存します。", "rep.ca": "CA 証明書（任意、PEM）", "rep.caHint": "送り先が自分で作った証明書を使うときに入れます。",
    "rep.insecure": "TLS の証明書を確かめない（試すときだけ）", "rep.dest": "送り先", "rep.queued": "待ち", "rep.completed": "完了", "rep.failed": "失敗", "rep.lag": "遅れ",
    "rep.none": "送り先はまだありません。", "rep.confirmDelete": "送り先 {name} の登録を消しますか？これを使うバケットのレプリケーションは止まります。",
    "rep.resyncLine": "{b} の再送：{s}、{n} 個のキーを確認、{q} 個のバージョンを送る準備", "rep.state.running": "実行中", "rep.state.finished": "完了", "rep.state.stopped": "停止", "rep.state.failed": "失敗",
    "pair.title": "サーバー間のバックアップ", "pair.desc": "別の Pinion にバケットのバックアップを送ります。送り先で受け取りコードを出し、ここで入れるだけです。ユーザー、鍵、受け取り用のバケットは自動で作られます。",
    "pair.setup": "バックアップを設定", "pair.receive": "バックアップを受け取る", "pair.none": "まだありません。",
    "pair.sendingTo": "{name} に送っています", "pair.receivingFrom": "{name} から受け取っています",
    "pair.code": "受け取りコード", "pair.address": "アドレス",
    "pair.codeHint": "送り先の「バックアップを受け取る」に出る 16 文字です。「まとめてコピー」した 1 行をそのまま貼ってもかまいません。",
    "pair.addressHint": "同じネットワークで見つからないときだけ入れます（例：http://192.168.1.20:9000）。",
    "pair.setupDesc": "送り先のサーバーの管理画面で「保護」→「バックアップを受け取る」を押し、出たコードを入れてください。",
    "pair.next": "次へ", "pair.start": "始める", "pair.dest": "送り先：{name}",
    "pair.pinned": "送り先の証明書をこのサーバーに記録し、毎回確かめます（自己署名の証明書でも安全に送れます）。",
    "pair.plain": "送り先は HTTP です。鍵は暗号化して受け取りますが、データは暗号化されずにネットワークを流れます。",
    "pair.buckets": "送るバケット", "pair.future": "あとで作るバケットも送る", "pair.deletes": "削除も送り先に反映する",
    "pair.deletesHint": "切のままなら、ここでオブジェクトを消しても送り先には残ります。誤って消したときや、ランサムウェアへの備えになります。",
    "pair.versioning": "送るバケットと受け取り用のバケットでは、バージョン管理を有効にします。上書きや削除の前の版が残るため、使う容量が増えます。",
    "pair.noneChosen": "バケットを 1 つ以上選んでください。", "pair.startedSend": "{name} へのバックアップを始めました",
    "pair.receiveTitle": "バックアップを受け取る", "pair.receiveDesc": "送り元のサーバーの管理画面で「保護」→「バックアップを設定」を押し、このコードを入れてください。",
    "pair.once": "15 分間、1 回だけ使えます。残り {t}", "pair.copyAll": "まとめてコピー", "pair.otherAddr": "ほかのアドレス",
    "pair.waiting": "送り元からの接続を待っています…", "pair.started": "{name} から受け取り始めました。",
    "pair.expired": "コードは使えなくなりました（期限切れ、または間違いが続いたため）。もう一度「バックアップを受け取る」を押してください。",
    "pair.state.waiting": "準備中", "pair.state.copying": "初回コピー中（{n} 件を確認）", "pair.state.sending": "送信中（残り {q} 件）",
    "pair.state.failing": "送れていません", "pair.state.ok": "最新です", "pair.sent": "{n} 件を送りました",
    "pair.addBuckets": "バケットを追加", "pair.stop": "やめる", "pair.noMore": "追加できるバケットはありません。",
    "pair.confirmStop": "{name} へのバックアップをやめますか？送り先にあるバックアップは残ります。",
    "pair.stopReceiving": "受け取りをやめる", "pair.confirmStopReceiving": "{name} からの受け取りをやめますか？送り元の鍵は使えなくなります。受け取ったデータは残ります。",
    "pair.forget": "一覧から消す", "pair.stoppedHere": "受け取りをやめました", "pair.stoppedSender": "送り元がやめました",
    "pair.last": "最後に受け取った時刻：{t}", "pair.lastNone": "まだ受け取っていません（サーバーを再起動したあとは、次に受け取るまで表示されません）",
    "pair.deletesOn": "削除も反映", "pair.badge": "バックアップ（{name}）",
    "pair.why.denied": "送り先が受け取りをやめたか、鍵が無効です。", "pair.why.unreachable": "送り先につながりません。電源、ネットワーク、ポートを確かめてください。",
    "pair.why.cert": "送り先の証明書が変わりました。バックアップを設定し直してください。", "pair.why.bucket": "送り先にバケットがありません。",
    "pair.err.BadCode": "コードが違うか、期限が切れています。送り先で新しいコードを出してください。",
    "pair.err.NotFound": "このネットワークで、このコードを出しているサーバーが見つかりません。送り先のアドレスも入れてください。",
    "pair.err.Unreachable": "送り先につながりません。アドレスと S3 のポート（ふつうは 9000）を確かめてください。",
    "pair.err.Certificate": "送り先の証明書が、送り先が名乗るものと違います。間に別の機器が入っているおそれがあります。",
    "pair.err.Refused": "送り先が断りました：", "pair.err.Stopped": "送り先が受け取りをやめています。",
    "bak.title": "設定のバックアップ", "bak.desc": "IAM（ユーザー、グループ、ポリシー、アクセスキー）と、すべてのバケットの設定を、パスフレーズで暗号化したファイルとしてダウンロードします。オブジェクトのデータは含みません。",
    "bak.pass": "パスフレーズ（12 文字以上）", "bak.passHint": "パスフレーズは保存しません。忘れると復元できないので、別の場所に控えてください。",
    "bak.download": "ダウンロード", "bak.downloaded": "バックアップをダウンロードしました", "bak.short": "パスフレーズは 12 文字以上にしてください",
    "bak.restore": "復元", "bak.restoreDesc": "バックアップのファイルから、IAM とバケットの設定を戻します。今の IAM はバックアップの内容で置き換わり、ないバケットは作られます。",
    "bak.restoreBtn": "復元する", "bak.noFile": "バックアップのファイルを選んでください",
    "bak.confirm": "IAM とバケットの設定を、このバックアップの内容に戻しますか？今のユーザーとポリシーは置き換わります。",
    "bak.restored": "復元しました（バケット {b} 個、ユーザー {u} 人）",
    "nav.cluster": "分散構成", "cl.nodes": "ノード", "cl.count": "{n} 台", "cl.node": "ノード", "cl.role": "メタデータでの役割", "cl.version": "版", "cl.self": "このノード",
    "cl.role.leader": "リーダー", "cl.role.voter": "投票メンバー", "cl.role.learner": "追従メンバー",
    "cl.meta": "メタデータ（Raft）：{state}・リーダー {leader}・任期 {term}",
    "cl.remove": "メンバーから外す", "cl.removed": "メンバーから外しました",
    "cl.confirmRemove": "ノード {node} を、メタデータのメンバーから外します。戻らなくなったノードを外すときだけ使ってください。続けるなら、ノードの URL をそのまま入力してください。",
    "cl.removeHint": "「メンバーから外す」は、壊れて戻らないノードをメタデータのグループから外す操作です（pinion cluster remove）。ドライブの構成は変わりません。",
    "cl.single": "このサーバーは 1 台で動いています。マシンを足す方法は、下の「マシンを足す」にあります。",
    "conv.title": "マシンを足す", "conv.desc": "このサーバーを、データ、ユーザー、設定を残したまま、クラスタのノード 1 にします。そのあと、新しいマシンを 1 行のコマンドで足せます。",
    "conv.host": "このサーバーのアドレス（ほかのマシンから届くもの）",
    "conv.step1": "このサーバーで実行します（サーバーは動かしたままで構いません）：",
    "conv.step2": "サーバーを再起動します。今までと同じコマンドで構いません。", "conv.step3": "このページに戻り、新しいマシンを足します。新しいマシンで「pinion join」を実行すると「新しいサーバー」に出ます（「ノードを追加」の 1 行でも足せます）。",
    "conv.addresses": "このサーバーのアドレス：{list}（ほかのマシンから届くものを選んでください）",
    "conv.https": "再起動のあと、S3 はクラスタの証明書による https になります。アプリの接続先を https:// にし、表示される ca.crt を信頼させてください（自分の証明書を使っているサーバーは、その証明書のままです）。",
    "conv.oneDrive": "ドライブが 1 つのサーバーは、そのままではクラスタのノードにできません。新しいマシンでクラスタを作り、pinion migrate でデータを移してから、アプリの接続先を切り替えます。",
    "tier.cold": "cold（HDD）", "tier.coldHint": "cold のプールには、新しいオブジェクトを置きません。ライフサイクルの Transition（StorageClass COLD）で移したものだけが入ります。",
    "tier.toCold": "cold にする", "tier.toStandard": "標準に戻す", "tier.confirmCold": "プール {n} を cold（HDD などの遅いドライブ）にします。新しいオブジェクトはほかのプールに置かれ、ライフサイクルの Transition で古いオブジェクトがここへ移ります。続けますか？",
    "tier.toColdDone": "cold にしました", "tier.toStandardDone": "標準に戻しました",
    "rl.title": "マシンをまたいで守る", "rl.exposed": "プール {pools} は、1 台のマシンが止まると読めなくなります（まだ空でも、新しいデータはそこにも入ります）。データが入る前に作り直すと、移す量が少なくて済みます。", "rl.atRiskBadge": "1 台に偏っています", "rl.safeBadge": "マシンをまたいでいます",
    "rl.atRisk": "マシンが 1 台止まると読めなくなるデータ：{size}（そのマシンが壊れると失われます）", "rl.safe": "どのマシンが 1 台止まっても、データは失われません。",
    "rl.desc": "全部のマシンにまたがる 1 つのプールに作り直します。RAID と同じ考え方で、2 台なら 1 台分、3 台なら 2 台分を使えます。S3 は使ったまま、データを新しいプールへ移します。",
    "rl.shape": "新しいプール：{drives} ドライブ（{nodes} 台）、{sets} 組 × {size}、パリティ {parity}（容量の {eff}% にデータを置けます）",
    "rl.survives.data": "1 台が止まっても、データは失われず、読み出しも続きます。書き込みは、そのマシンが戻るまで待ちます（立会い役があれば、設定の変更は続けられます）。",
    "rl.survives.service": "1 台が止まっても、読み書きを続けられます。",
    "rl.space": "データ {data}：今は {used} を使い、作り直したあとは {need} を使います。",
    "rl.drives": "ドライブ", "rl.free": "空き", "rl.need": "使う量", "rl.writes": "書く量", "rl.perDrive": "1 本あたり {size}",
    "rl.ssd": "書く量は、作り直しのあいだに各マシンの SSD へ書き込む量の見積もりです。消すのは古い断片だけで、書き込みにはなりません。",
    "rl.rate": "移す速さの上限（MB/s）", "rl.rateHint": "空欄なら上限なし。上限を付けると、ドライブの発熱や応答の遅れを抑えられます（書く総量は変わりません）。", "rl.noLimit": "上限なし",
    "rl.cleanTrash": "期限が過ぎたごみ箱を先に片付ける（移す量が減ります）", "rl.start": "作り直しを始める",
    "rl.confirmStart": "全部のマシンにまたがるプールに作り直します。古いプールのデータは新しいプールへ移り、終わると古いプールは撤去されます。途中で止めても、移したデータはそのまま読めます。始めますか？",
    "rl.started": "作り直しを始めました", "rl.phase.clean": "ごみ箱を片付けています。", "rl.phase.add": "新しいプールを用意しています。", "rl.phase.drain": "データを移しています。",
    "rl.progress": "{moved} 個（{size}）を移しました。", "rl.rateNow": "上限 {rate}/秒", "rl.retrying": "やり直しています：",
    "rl.setRate": "上限を変える", "rl.rateSet": "上限を変えました", "rl.stop": "止める", "rl.confirmStop": "作り直しを止めますか？移したデータは新しいプールに残り、そのまま読めます。", "rl.stopped": "作り直しを止めました",
    "rl.lastDone": "作り直しは終わりました（新しいプール {pool}）。",
    "rl.witnessHint": "2 台のときは、ドライブを持たない立会い役（小さな VM や Raspberry Pi）を 3 台目として足すと、1 台が止まっても設定の変更や作業を続けられます。",
    "rl.addWitness": "立会い役を足す", "rl.witnessOpened": "立会い役の参加を受け付けています",
    "ns.title": "新しいサーバー", "ns.count": "{n} 台が待っています", "ns.desc": "同じネットワークで「pinion join」を実行している新しいサーバーが、ここに出ます。追加するサーバーに印を付け、そのサーバーに表示されている 6 桁の確認コードを入れてください。",
    "ns.server": "サーバー", "ns.drives": "ドライブ", "ns.code": "確認コード", "ns.driveCount": "{n} 台", "ns.noDrive": "なし（立会い役のみ）",
    "ns.version": "版が違います（{v}、このクラスタは {mine}）。同じ版にしてください。",
    "ns.codeHint": "確認コードは、新しいサーバーの画面（Docker なら docker logs）に出ています。コードが合わないと追加できません。",
    "ns.addPool": "プールとして追加", "ns.addWitness": "立会い役として追加", "ns.chooseFirst": "追加するサーバーに印を付けてください", "ns.oneWitness": "立会い役は 1 台ずつ追加してください",
    "ns.wrongCode": "{name} の確認コードが合いません。{name} の画面（Docker なら docker logs）に出ている 6 桁を入れてください。",
    "ns.added": "追加を始めました。参加すると、新しいプールとして使い始めます", "ns.addedWitness": "立会い役の追加を始めました",
    "ns.none": "待っているサーバーはまだありません。",
    "ns.step1": "新しいサーバーに Pinion を入れて、次を実行します（トークンは要りません）。", "ns.step2": "数秒でここに出ます。印を付け、表示された確認コードを入れて追加します。",
    "ns.dockerHint": "--network host が要ります。ドライブは -v /data2:/data2 のように並べます。",
    "ns.address": "アドレスで探す", "ns.addressHint": "一覧に出ないとき（別のネットワーク、ファイアウォールなど）は、新しいサーバーに表示されたアドレスを入れます。新しいサーバーは TCP 9000 を、クラスタのノードは UDP 9078 を受けられるようにしてください。", "ns.find": "探す", "ns.foundOne": "見つかりました",
    "wit.title": "立会い役を足す", "wit.waiting": "参加待ち", "wit.desc": "立会い役はデータを持ちません。メタデータの投票とロックだけを受け持ち、2 台のうち 1 台が止まっても過半数を保ちます。",
    "wit.step1": "立会い役にするマシンに Pinion を入れて、次の 1 行を実行します。", "wit.step2": "加わると、ここに表示されます。", "wit.badge": "立会い役", "wit.role": "投票とロック",
    "cl.sets": "{sets} 組の Erasure Set（1 組 {size} ドライブ、パリティ {parity}）", "cl.oneDrive": "1 ドライブの構成です。ドライブを増やすと、イレイジャーコーディングで守れます。",
    "cl.heal": "修復と検査", "cl.running": "実行中",
    "cl.healDesc": "すべてのオブジェクトを確かめ、壊れたり足りなかったりする断片を、ほかのドライブから作り直します。「検査」は確かめるだけで、直しません。",
    "cl.lastHeal": "最後の修復：{t} に開始", "cl.lastVerify": "最後の検査：{t} に開始", "cl.checking": "{n} 個を確認中…", "cl.checked": "{n} 個を確認（{t} に終了）",
    "cl.noJob": "このサーバーが起動してから、修復も検査もまだ行っていません。", "cl.allBuckets": "すべてのバケット", "cl.deep": "中身まで読んで確かめる（時間がかかります）",
    "cl.startHeal": "修復を始める", "cl.startVerify": "検査する", "cl.stop": "止める",
    "cl.healHint": "読み出しで見つかった傷みは、自動でも直します。ここでの修復は、全体をまとめて確かめるときに使います。",
    "cl.pools": "プール", "cl.poolsDesc": "ドライブの組（プール）ごとの状態です。撤去（decommission）すると、そのプールのデータをほかのプールへ移します。",
    "cl.pool": "プール（最初のドライブ）", "cl.shape": "構成", "cl.data": "データ", "cl.decom": "撤去の進み具合",
    "cl.pool.active": "使用中", "cl.pool.decommissioning": "撤去中", "cl.pool.decommissioned": "撤去済み", "cl.absent": "ドライブなし",
    "cl.poolShape": "{d} 台・{s} 台ずつ・パリティ {p}", "cl.decomProgress": "{moved} 個（{size}）を移動・失敗 {failed}",
    "cl.st.ok": "正常", "cl.st.healed": "修復した", "cl.st.damaged": "傷みあり", "cl.st.failed": "直せない", "cl.st.removed": "書きかけを片付けた", "cl.decommission": "撤去する", "cl.decomStarted": "撤去を始めました。終わるまで S3 はそのまま使えます。",
    "cl.confirmDecom": "プール {n} を撤去し、データをほかのプールへ移します。終わるまで時間がかかります。続けるなら、プールの番号 {n} を入力してください。",
    "cl.grow": "構成を変える", "cl.growDesc": "ドライブ、ノード、プールの構成は、起動するときのコマンドラインで決まります。変えるときは、サーバーを止めて新しい構成で起動します。",
    "cl.growPool": "1 台のサーバーにドライブを足すときは、今のドライブの後ろに新しいプールとして並べます。", "cl.growDocs": "手順の詳細：", "cl.docs": "分散構成のドキュメント",
    "cl.pool.adding": "追加中",
    "cl.decomDone": "撤去が終わりました。このプールのドライブをコマンドラインから外して、再起動してください。",
    "cl.decomKeep": "撤去が終わりました（作り直しで空になりました）。同じディスクの中に、使用中のプールが入っています。このプールのドライブ（ディレクトリ）は、消したり、コマンドラインやノードの一覧から外したりしないでください。",
    "drives.retired": "撤去済み",
    "cl.decomDoneNodes": "撤去が終わりました。このプールだけを持つマシンはクラスタから外れたので、止めてかまいません。ほかのノードは、次の起動からこのプールなしで動きます（ノードの一覧を手で書いて起動している場合は、その一覧から外してください）。",
    "add.title": "ノードを追加", "add.desc": "新しいマシンを置いて、ここに出る 1 行を実行するだけで、新しいプールとして加わります。決めた台数がそろうと、自動で使い始めます。今あるデータは動かしません。",
    "add.nodes": "新しいマシンの台数", "add.nodesHint": "2 台以上にすると、1 台が止まってもデータを失いません。止まっている間も書き込みを続けるには 3 台以上にします。",
    "add.drives": "各マシンのドライブ", "add.drivesHint": "新しいマシンで使うディレクトリです。今のノードと同じパスを使います（各マシンで変えることもできます）。",
    "add.shape": "{n} 台 × {d} ドライブ = {total} ドライブ。{size} ドライブずつ {sets} 組に分けます（パリティ {p}）。", "add.capacity": "使える容量はおよそ {size} 増えます（今のドライブと同じ大きさなら）。",
    "add.nodeSafe": "マシンが 1 台止まっても読み書きを続けられます（1 組で {p} ドライブまで壊れても大丈夫）。",
    "add.nodeReadSafe": "マシンが 1 台止まっても、データは失われず読み出しも続きます。書き込みは、そのマシンが戻るまで待ちます（3 台以上なら書き込みも続きます）。",
    "add.nodeUnsafe": "この組み方では、マシンが 1 台止まるとこのプールが読み書きできなくなります。台数を増やすか、ドライブを減らしてください。",
    "add.oneNode": "1 台だけのプールは、そのマシンが止まると、このプールのデータが読めなくなります。",
    "add.badShape": "{n} ドライブは 2〜16 台ずつの組に分けられません。ドライブの数を変えてください。",
    "add.start": "受付を始める", "add.waiting": "参加待ち {j}/{n}",
    "add.openDesc": "{n} 台のマシン（各 {d} ドライブ）の参加を待っています。",
    "add.step1": "新しいマシンに Pinion を入れて、次の 1 行を実行します。", "add.docker": "Docker で動かす場合",
    "add.drivesNote": "ドライブ：{drives}（別のパスにするなら --drives で指定します）",
    "add.step2": "全台がそろうと、自動で新しいプールとして使い始めます。この画面は自動で更新されます。",
    "add.drivesCol": "ドライブ", "add.running": "動いています", "add.notAnswering": "応答なし",
    "add.notYet": "まだ追加できていません：", "add.secret": "この 1 行には管理者の認証情報を渡す鍵が入っています。管理者のパスワードと同じように扱い、参加が終わったら残さないでください。",
    "add.cancel": "受付を取り消す", "add.confirmCancel": "受付を取り消しますか？参加したマシンは、クラスタから外れます。",
    "add.canceled": "受付を取り消しました", "add.done": "新しいプールを追加しました",
    "add.static": "このクラスタは、ノードの一覧を手で書いて組んだものです。次の 2 つの手順でノードを足せます。",
    "add.static1": "新しいノードを、今の一覧の後ろに自分のドライブを足して起動します（待ち状態になります）。",
    "add.static2": "動いているノードで、新しいプールを足します。",
    "nav.topology": "トポロジー", "topo.title": "トポロジー",
    "topo.map.lead": "このサーバーと、同じネットワークの Pinion、つないでいるサーバーの地図です。線はバックアップで、矢印の向きにデータが流れます。",
    "topo.map.alt": "サーバーの地図", "topo.map.found": "見つかりました（未接続）", "topo.map.sending": "送っています", "topo.map.upToDate": "最新です",
    "topo.map.receivingFrom": "ここに送ってきます", "topo.map.waitingNo": "許可待ち {n}",
    "topo.map.dragHint": "「このサーバー」から相手の箱へドラッグすると、その相手にバックアップを送れます。相手の箱を押して「ここにバックアップを送る」でも同じです。",
    "topo.map.dropMiss": "線は Pinion の箱の上で離してください。", "topo.map.sendHere": "ここにバックアップを送る", "topo.map.openConsole": "相手の管理画面を開く",
    "topo.map.rescan": "探し直す", "topo.map.byAddress": "アドレスで追加",
    "topo.map.empty": "同じネットワークにほかの Pinion は見つかりませんでした。別のネットワークのサーバーは「アドレスで追加」から送れます。",
    "topo.map.discoveryOff": "このサーバーではネットワークの発見が止まっています（PINION_LAN_DISCOVERY=off）。「アドレスで追加」から送れます。",
    "topo.card.self": "このサーバーです。送り先 {send} 件、送り元 {recv} 件。",
    "topo.req.state.waiting": "相手の許可を待っています。番号", "topo.req.state.linking": "許可されました。設定しています…", "topo.req.state.done": "つながりました。バックアップを送り始めました。",
    "topo.req.state.declined": "断られたか、期限が切れました。", "topo.req.state.failed": "設定できませんでした。", "topo.req.state.expired": "10 分のうちに許可されませんでした。",
    "topo.req.state.canceled": "取り消しました。", "topo.req.canceled": "取り消しました",
    "topo.conn.title": "{name} にバックアップを送る", "topo.conn.connect": "つなぐ", "topo.conn.noBuckets": "送れるバケットがありません。先にバケットを作ってください。",
    "topo.conn.compare": "{name} の管理画面に、次の番号で許可を求める知らせが出ます。同じ番号なら「許可」を押すよう伝えてください。",
    "topo.conn.waiting": "{name} の許可を待っています（10 分まで）…", "topo.conn.closeOk": "この画面は閉じても構いません。許可されると、このサーバーが続きを進めます。",
    "topo.appr.banner": "{name}（{from}）が、このサーバーにバックアップを送りたいと言っています。", "topo.appr.check": "確かめる",
    "topo.appr.title": "バックアップの受け取りを許可しますか？", "topo.appr.who": "{name}（{from}）が、このサーバーにバックアップを送りたいと言っています。",
    "topo.appr.compare": "送り元の画面に同じ番号が出ていれば「許可」を押してください。違う番号なら、途中で誰かが入れ替わっています。「断る」を押してください。",
    "topo.appr.what": "許可すると、この連携専用のユーザーと、バージョン管理を有効にした受け取り用のバケットができます。",
    "topo.appr.approve": "許可", "topo.appr.decline": "断る", "topo.appr.approved": "{name} からの受け取りを許可しました", "topo.appr.declined": "断りました",
    "topo.addr.desc": "同じネットワークで見つからない Pinion（別の拠点など）のアドレスを入れてください。",
    "topo.fold": "詳しく見る", "topo.fold.desc": "集計、一覧、7 つのチェック、凡例",
    "topo.lead": "このサーバーと、レプリケーションでつながっているサーバーの全体です。",
    "topo.clusterNote": "このサーバーは {n} ノードのクラスターです。キューの数と最後に受信した時刻は、いま応答したノードのものです。",
    "topo.fromProtection": "トポロジーのページで、つながりの全体と状態を見る",
    "topo.na": "取得できません", "topo.naHint": "相手のサーバーに問い合わせる機能はまだありません。このサーバーだけではわからない項目です。",
    "topo.never": "まだありません", "topo.sep": "：", "topo.listSep": "、",
    "topo.dur.s": "{n} 秒", "topo.dur.m": "{n} 分", "topo.dur.h": "{h} 時間", "topo.dur.hm": "{h} 時間 {m} 分", "topo.dur.d": "{d} 日", "topo.dur.dh": "{d} 日 {h} 時間",
    "topo.state.ok": "正常", "topo.state.degraded": "注意", "topo.state.down": "停止", "topo.state.unknown": "確認できません", "topo.state.up": "稼働中",
    "topo.reason.failing": "失敗が続いています", "topo.reason.retrying": "再試行中", "topo.reason.lag": "レプリケーション遅延",
    "topo.reason.resync-failed": "再同期 (resync) に失敗しました", "topo.reason.stopped": "バックアップは止めてあります",
    "topo.reason.no-recent-replica": "この 1 時間は受信がありません", "topo.reason.no-replica-yet": "このサーバーが起動してから、まだ受信がありません", "topo.reason.not-registered": "レプリケーションはまだ始まっていません",
    "topo.reason.pending": "レプリケーションを始められません（再試行します）", "topo.reason.no-rule": "このターゲットを使うバケットがありません",
    "topo.reason.rule-disabled": "レプリケーションルールが無効です",
    "topo.role.self": "このサーバー", "topo.role.replication-target": "レプリケーション先", "topo.role.replication-source": "レプリケーション元",
    "topo.kind.pinion": "Pinion のサーバー", "topo.kind.s3": "S3 互換のサーバー",
    "topo.kind.s3.note": "手で登録したレプリケーション先です。相手が Pinion かどうかは、このサーバーからはまだ確かめられません。",
    "topo.sum.replication": "レプリケーション", "topo.sum.retention": "バージョニングの保持", "topo.sum.none": "未設定", "topo.sum.unlimited": "無期限",
    "topo.sum.okLag": "正常（レプリケーション遅延 {lag}）", "topo.sum.lag": "レプリケーション遅延 {lag}", "topo.sum.noBuckets": "バケットなし",
    "topo.sum.offBuckets": "未設定（{k} バケット）", "topo.sum.someBuckets": "{n} バケットのうち {k} バケット。いちばん短い値",
    "topo.sum.scope": "このサーバーのバケット。いちばん短い値", "topo.sum.sending": "このサーバーから送る分",
    "topo.diagram": "構成図",
    "topo.diagram.alt": "構成図。左がレプリケーション元、中央がこのサーバー、右がレプリケーション先です。矢印はレプリケーションの向きで、状態は各サーバーの 2 行目に文字で出ます。同じ内容が下の「サーバーの一覧」にあります。",
    "topo.diagram.more": "ほか {n} 台", "topo.diagram.flows": "{n} バケット", "topo.diagram.arrow": "{from} から {to} へレプリケーション：{state}",
    "topo.diagram.empty": "レプリケーション先もレプリケーション元もまだありません。", "topo.diagram.setup": "「保護レベル」のページで登録する",
    "topo.list": "サーバーの一覧", "topo.col.server": "サーバー", "topo.col.role": "役割", "topo.detail": "{name} の詳細",
    "topo.n.free": "空き容量", "topo.n.freeOf": "{free} / {total}", "topo.n.lastReceived": "最後に受信した時刻",
    "topo.sec.sending": "レプリケーション（送信）", "topo.sec.receiving": "レプリケーション（受信）", "topo.sec.buckets": "バケット",
    "topo.sec.protection": "データ保護", "topo.sec.replicaProtection": "レプリカの保護", "topo.sec.endpoints": "エンドポイント",
    "topo.sec.events": "イベント", "topo.sec.actions": "操作",
    "topo.sending.none": "このサーバーから送るレプリケーションはありません。",
    "topo.receiving.hint": "受信の状態は、このサーバーが起動してからレプリカを受け取った時刻で判断します。キューとレプリケーション遅延はレプリケーション元でしかわかりません。",
    "topo.flow.pair": "バケット → ターゲットのバケット", "topo.flow.pairIn": "レプリケーション元のバケット → バケット",
    "topo.flow.retrying": "再試行待ち", "topo.flow.failed": "失敗", "topo.flow.completed": "完了", "topo.flow.sendTime": "送信時間",
    "topo.flow.workers": "ワーカー数", "topo.flow.deletes": "削除マーカーの複製",
    "topo.flow.shared": "同じターゲットを複数のバケットのレプリケーションルールが使っています。キューと失敗の数は、それらのバケットの合計です。",
    "topo.flow.rules": "このターゲットへのレプリケーションルールが {n} 本あります（1 つにまとめて表示しています）",
    "topo.ep.container": "コンテナの中のアドレスです。ほかのマシンから接続するアドレスは、コンテナの公開ポートの設定で決まります。PINION_SERVER_URL を設定すると、そのアドレスをここに表示します。",
    "topo.resync.line": "{s}（{n} 個のキーを確認、{q} 個のバージョンをキューに追加）", "topo.resync.stop": "再同期を止める",
    "topo.resync.confirmStop": "{b} の再同期 (resync) を止めますか？止めたあとに続きから再開することはできません。",
    "topo.bucket.lifecycle": "ライフサイクル", "topo.bucket.text": "全文検索", "topo.bucket.receiving": "受信", "topo.bucket.replicated": "送信",
    "topo.bucket.lockNoDefault": "有効（既定の保持なし）",
    "topo.prot.redundancy": "冗長性", "topo.prot.keys": "ターゲットのアクセスキーの権限",
    "topo.prot.srcKey": "レプリケーション元のアクセスキーでレプリカを削除できるか", "topo.replica.here": "レプリカは、このサーバーの次のバケットにあります。",
    "topo.ep.clients": "クライアントのホスト数", "topo.ep.from": "接続元",
    "topo.act.replication": "レプリケーションの設定",
    "topo.link.pinned": "証明書の固定", "topo.link.future": "あとで作るバケットも送る",
    "topo.link.stopped.here": "このサーバーで受信を止めました", "topo.link.stopped.sender": "レプリケーション元が送信を止めました",
    "topo.checks": "ランサムウェアへの備え",
    "topo.checks.desc": "上の項目ほど効き目があります。このサーバーだけでは判定できない項目は「確認できません」とし、正常にも要対応にもしません。",
    "topo.check.state.ok": "正常", "topo.check.state.warn": "注意", "topo.check.state.fail": "要対応", "topo.check.state.unknown": "確認できません",
    "topo.check.replica": "別のサーバーにレプリカがある", "topo.check.versions": "削除・上書きされても前のバージョンが残る",
    "topo.check.object-lock": "レプリカは管理者でも期間内は削除できない", "topo.check.source-compromise": "レプリケーション元が侵害されてもレプリカは残る",
    "topo.check.lag": "レプリケーションが遅れていない", "topo.check.expected": "スケジュール受信が届いている", "topo.check.config-backup": "設定のバックアップがある",
    "topo.check.replica.ok": "すべてのバケットに有効なレプリケーションルールがあり、レプリケーション先へ送れています。",
    "topo.check.replica.target-down": "レプリケーション先へ送れていないバケット：{list}",
    "topo.check.replica.no-replication": "どのバケットにも有効なレプリケーションルールがありません：{list}",
    "topo.check.replica.some-buckets": "有効なレプリケーションルールがないバケット：{list}",
    "topo.check.replica.fix": "レプリケーション先を登録", "topo.check.versions.fix": "バージョニングの保持期間を設定",
    "topo.check.versions.ok.days": "すべてのバケットでバージョニングが有効です。バージョニングの保持期間は、いちばん短いバケットで {days} 日です。",
    "topo.check.versions.ok.unlimited": "すべてのバケットでバージョニングが有効で、前のバージョンは無期限に残ります。",
    "topo.check.versions.versioning-off": "バージョニングが有効でないバケット：{list}",
    "topo.check.versions.short-retention": "バージョニングの保持期間が {n} 日より短いバケット：{list}",
    "topo.check.lag.ok": "レプリケーション遅延は {lag} です（閾値 {limit}）。失敗は続いていません。",
    "topo.check.lag.lag": "レプリケーション遅延が {lag} で、閾値の {limit} を超えています。",
    "topo.check.lag.retrying": "送れなかったものを再試行しています（レプリケーション遅延 {lag}）。",
    "topo.check.lag.failing": "レプリケーション先への送信が失敗し続けています（レプリケーション遅延 {lag}）。",
    "topo.check.lag.resync-failed": "再同期 (resync) に失敗しました。もう一度実行してください。",
    "topo.check.lag.no-replication": "有効なレプリケーションがないため、判定できません。",
    "topo.check.why.no-buckets": "判定するバケットがありません。",
    "topo.check.why.needs-peer-info": "レプリケーション先に問い合わせる機能がまだないため、このサーバーからは判定できません。",
    "topo.check.why.not-available": "スケジュール受信の見張りは、まだ登録できません。",
    "topo.check.why.not-recorded": "設定のバックアップを最後に取った日時は記録していません。定期的に取ってください。",
    "topo.check.partial": "このサーバーのバケットだけで判定しました。レプリケーション先の設定は確認できません。",
    "topo.check.more": " ほか {n} 個", "topo.check.onProtection": "（「保護レベル」のページ）",
    "topo.legend": "凡例", "topo.legend.ok": "緑：正常", "topo.legend.degraded": "黄：注意（レプリケーション遅延または再試行中）",
    "topo.legend.down": "赤：停止（失敗が 10 分以上続いている）", "topo.legend.unknown": "灰：確認できません",
    "topo.legend.arrow": "実線の矢印はレプリケーション（非同期）です。矢印の色は状態だけを表し、同じ状態を文字でも出します。",
    "topo.terms": "用語の説明",
    "topo.term.replication": "レプリケーション", "topo.term.target": "レプリケーション先（ターゲット）/ レプリケーション元", "topo.term.lag": "レプリケーション遅延",
    "topo.term.queue": "キュー", "topo.term.resync": "再同期 (resync)", "topo.term.retention": "バージョニングの保持期間", "topo.term.lock": "Object Lock",
    "topo.term.endpoint": "エンドポイント", "topo.term.accessKey": "アクセスキー",
    "topo.tip.replication": "レプリケーション（非同期）は、書き込みが終わったあとに、オブジェクトを別のサーバーへ送り続ける仕組みです。",
    "topo.tip.target": "レプリケーション先（ターゲット）はレプリカを受け取るサーバー、レプリケーション元はそれを送るサーバーです。",
    "topo.tip.lag": "レプリケーション遅延は、まだ送れていないもののうち、いちばん古いものが待っている時間です。",
    "topo.tip.queue": "キューは、レプリケーション先へ送るのを待っているバージョンの数です。",
    "topo.tip.resync": "再同期 (resync) は、バケットにすでにあるオブジェクトを調べ直して、レプリケーション先へ送り直す処理です。",
    "topo.tip.retention": "バージョニングの保持期間は、削除や上書きをされた前のバージョンが残る日数です。",
    "topo.tip.lock": "Object Lock は、決めた期間はだれもそのバージョンを削除できなくする設定です。",
    "topo.tip.endpoint": "エンドポイントは、S3 API や Console に接続するためのアドレス（URL）です。",
    "topo.tip.accessKey": "アクセスキーは、S3 API を使うときに自分を示す ID で、シークレットキーと組にして使います。",
  },
  en: {
    "nav.buckets": "Buckets", "nav.setup": "Setup", "nav.protection": "Protection", "nav.users": "Users & access", "nav.approvals": "Approvals",
    "search.placeholder": "Search (e.g. tag.project=x size>1MB modified<7d key^logs/)", "search.button": "Search", "search.clear": "Clear",
    "search.results": "{n} match(es) ({s} scanned)", "search.more": "Show more",
    "approvals.title": "Approve AI agent writes", "approvals.none": "No requests are waiting.", "approvals.approve": "Approve and run", "approvals.reject": "Reject",
    "approvals.hint": "Writes by AI agents running pinion mcp --allow-write wait here until someone approves them; they then run with the agent's own permissions.",
    "approvals.all": "Show all", "approvals.pending": "Pending only", "approvals.confirm": "{s}\n\nRun this action?",
    "col.requester": "Requester", "col.user": "User", "col.summary": "Action", "col.expires": "Expires",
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
    "prot.trashOff": "{name}: enable the trash", "prot.offsite": "Copy to another server automatically: to another Pinion, press Set up a backup above and enter its receiving code; to another S3, register a destination under Replication destinations below, then turn it on in a bucket's Settings",
    "prot.backupCfg": "Back up IAM and the bucket settings: download a backup under Configuration backup below",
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
    "search.title": "Search", "search.lead": "Find objects in every bucket by key, size, modification time and tags. In buckets with text search, Search contents too looks in the contents of objects as well.", "col.bucket": "Bucket",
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
    "iam.lead": "Manage users, groups, policies and access keys.", "iam.leadSelf": "Manage your own access keys.",
    "iam.users": "Users", "iam.groups": "Groups", "iam.policies": "Policies", "iam.keys": "Access keys",
    "iam.usersLead": "A user may do what its own policies and the policies of its groups allow.",
    "iam.groupsLead": "The policies of a group apply to all its members. A disabled group grants nothing.",
    "iam.policiesLead": "A policy is a JSON document of the actions and buckets it allows (or denies). Built-in policies cannot be changed.",
    "iam.keysLead": "An access key (service account) is a further key that acts with its owner's rights. Give it to an app or CI and delete it when it is no longer needed.",
    "iam.keysLeadSelf": "Create further keys that act with your rights. Give them to an app or CI and delete them when they are no longer needed.",
    "iam.edit": "Edit", "iam.view": "View", "iam.save": "Save", "iam.nothing": "Nothing to choose from.",
    "iam.editUser": "Edit user {name}", "iam.akHint": "3 to 128 letters, digits and = , . @ _ + -. It cannot be changed later.",
    "iam.policiesHint": "Without any, only the policies of the user's groups apply.",
    "iam.newSecret": "New secret", "iam.confirmSecret": "Make a new secret key for {name}? The current one stops working at once.",
    "iam.keyTitle": "New key", "iam.keyOnce": "The secret key is shown only now. Copy it and keep it somewhere safe.",
    "iam.copied": "Copied", "iam.copyFailed": "Could not copy; select the text and copy it.",
    "iam.members": "Members", "iam.addGroup": "Add group", "iam.editGroup": "Edit group {name}",
    "iam.groupPoliciesHint": "They apply to every member.", "iam.confirmGroup": "Delete group {name}? Its users stay.",
    "iam.noGroups": "No groups yet.", "iam.groupMark": "(group)",
    "iam.addPolicy": "Add policy", "iam.policyTitle": "Policy {name}", "iam.document": "Policy document (JSON)",
    "iam.documentHint": "Written as in AWS IAM. Replace BUCKET with the bucket name.",
    "iam.builtinHint": "Built-in policies cannot be changed. Use \"Copy as new\" to start a policy from this one.", "iam.copyAs": "Copy as new",
    "iam.badJSON": "Not valid JSON: {e}", "iam.usedBy": "Used by", "iam.builtin": "built-in",
    "iam.confirmPolicy": "Delete policy {name}?", "iam.addKey": "Create access key", "iam.owner": "Owner",
    "iam.ownerHint": "The key acts with its owner's rights.", "iam.description": "Description", "iam.expires": "Expires",
    "iam.expiresHint": "Leave empty for no expiry. The key stops working at the end of that day.", "iam.keyPolicy": "Narrowing policy (optional)",
    "iam.keyPolicyHint": "The key may then do only what both its owner's rights and this policy allow.",
    "iam.limited": "narrowed", "iam.never": "never", "iam.confirmKey": "Delete access key {name}? It stops working at once.",
    "iam.noKeys": "No access keys yet.",
    "bucket.objects": "Objects", "bucket.settings": "Settings",
    "set.versioningDesc": "Keeps the previous version on every overwrite and delete. The trash, Object Lock and replication need it.",
    "set.enable": "Enable", "set.suspend": "Suspend", "set.confirmSuspend": "Suspend versioning? Overwrites and deletes from now on keep no previous version (existing versions stay).",
    "set.lockKeepsVersioning": "Versioning cannot be suspended on a bucket with Object Lock.", "set.daysUnit": "days",
    "set.lock": "Object Lock", "set.lockDesc": "Keeps every version from being deleted or overwritten for a set time: a guard against ransomware and mistakes.",
    "set.lockForever": "Object Lock cannot be turned off once enabled, and versioning can then no longer be suspended (the default retention can be changed or removed later).",
    "set.mode": "Mode", "set.mode.GOVERNANCE": "GOVERNANCE (can be lifted with a permission)", "set.mode.COMPLIANCE": "COMPLIANCE (nobody can lift it)",
    "set.modeHint": "The default retention applies to versions written from now on; existing versions keep theirs.",
    "set.enableLock": "Enable Object Lock", "set.clearDefault": "Remove default retention", "set.lockNoDefault": "on (no default)", "set.years": "{n} years",
    "set.confirmLock": "Enable Object Lock on bucket {name}? It cannot be turned off again.",
    "set.confirmCompliance": "In COMPLIANCE mode nobody, root included, can delete the versions written from now on for {n} days. Continue?",
    "set.lc.title": "Lifecycle rules", "set.lc.desc": "Rules that delete matching objects automatically (the trash has its own panel above).",
    "set.lc.add": "Add rule", "set.lc.actions": "Actions", "set.lc.actionsHint": "Fill in only the lines you need. A rule with the same name is replaced.",
    "set.lc.expireIn": "days: delete objects this old", "set.lc.noncurrentIn": "days: delete old versions this old", "set.lc.keepIn": "old versions: always keep this many",
    "set.lc.abortIn": "days: clean up uploads not finished by then",
    "set.lc.expire": "delete after {n} days", "set.lc.expireDate": "delete on {d}", "set.lc.noncurrent": "delete old versions after {n} days",
    "set.lc.noncurrentKeep": "delete old versions after {n} days (keep the newest {k})", "set.lc.markers": "remove useless delete markers",
    "set.lc.abort": "clean up uploads after {n} days", "set.lc.other": "tag or size conditions (set with the CLI)",
    "set.lc.confirmDelete": "Delete rule {name}?", "set.prefix": "Key prefix", "set.prefixHint": "Leave empty for every key of the bucket.",
    "set.allKeys": "(all)",
    "set.rep.title": "Replication", "set.rep.desc": "Copies new versions to a bucket on another S3 server automatically (enables versioning).",
    "set.rep.add": "Add destination", "set.rep.target": "Destination", "set.rep.markers": "Replicate deletes (delete markers) too",
    "set.rep.addHint": "Versions written from now on are copied. Copy the existing objects with \"Send existing objects\".",
    "set.rep.noTargets": "No destination is registered yet. Add one under Replication destinations on the Protection page.",
    "set.rep.toProtection": "Open the Protection page", "set.rep.withMarkers": "deletes too", "set.rep.noMarkers": "no deletes",
    "set.rep.confirmDelete": "Stop replicating to {name}? The data at the destination stays.",
    "set.rep.resync": "Send existing objects", "set.rep.resyncDone": "{n} version(s) queued for replication", "set.rep.resyncRunning": "It continues in the background; follow it on the Protection page.",
    "set.pol.access": "Access (bucket policy)", "set.pol.desc": "A JSON document of what anonymous visitors and other users may do with this bucket.",
    "set.pol.custom": "set", "set.pol.title": "Bucket policy", "set.pol.hint": "Written as an AWS S3 bucket policy.",
    "set.pol.add": "Write a policy", "set.pol.makePublic": "Make readable by anyone", "set.pol.remove": "Remove policy",
    "set.pol.confirmPublic": "Let anyone read the objects of bucket {name} without a key?", "set.pol.confirmDelete": "Remove the bucket policy?",
    "rep.title": "Replication destinations", "rep.desc": "Register the S3 servers to copy buckets to (another Pinion, MinIO, AWS S3 and so on). Which buckets go where is set in each bucket's Settings.",
    "rep.add": "Register destination", "rep.id": "Name", "rep.idHint": "Up to 63 lowercase letters, digits and dashes.", "rep.endpoint": "Endpoint",
    "rep.bucket": "Destination bucket", "rep.bucketHint": "Create it at the destination first, with versioning on.", "rep.region": "Region (optional)",
    "rep.keyHint": "A key that can write at the destination; it is stored encrypted.", "rep.ca": "CA certificate (optional, PEM)", "rep.caHint": "For a destination with a self-made certificate.",
    "rep.insecure": "Do not verify the TLS certificate (for tests only)", "rep.dest": "Destination", "rep.queued": "Queued", "rep.completed": "Done", "rep.failed": "Failed", "rep.lag": "Lag",
    "rep.none": "No destinations yet.", "rep.confirmDelete": "Remove destination {name}? Buckets replicating to it stop replicating.",
    "rep.resyncLine": "Resync of {b}: {s}, {n} key(s) looked at, {q} version(s) queued", "rep.state.running": "running", "rep.state.finished": "finished", "rep.state.stopped": "stopped", "rep.state.failed": "failed",
    "pair.title": "Backups between servers", "pair.desc": "Send backups of buckets to another Pinion. Show a receiving code on that server and enter it here: the user, the keys and the receiving buckets are created for you.",
    "pair.setup": "Set up a backup", "pair.receive": "Receive backups", "pair.none": "None yet.",
    "pair.sendingTo": "Sending to {name}", "pair.receivingFrom": "Receiving from {name}",
    "pair.code": "Receiving code", "pair.address": "Address",
    "pair.codeHint": "The 16 characters shown by Receive backups on the other server. You can paste the line copied with Copy all.",
    "pair.addressHint": "Only needed when the server is not found on this network (for example http://192.168.1.20:9000).",
    "pair.setupDesc": "On the server that keeps the backups, open Protection and press Receive backups, then enter the code it shows.",
    "pair.next": "Next", "pair.start": "Start", "pair.dest": "Destination: {name}",
    "pair.pinned": "This server records the destination's certificate and checks it every time (safe with a self-signed certificate).",
    "pair.plain": "The destination uses HTTP: the keys arrive encrypted, but the data crosses the network unencrypted.",
    "pair.buckets": "Buckets to send", "pair.future": "Also send buckets created later", "pair.deletes": "Also apply deletions to the backup",
    "pair.deletesHint": "Left off, an object deleted here stays in the backup: a safeguard against mistakes and ransomware.",
    "pair.versioning": "Versioning is turned on for the buckets sent and the receiving buckets: versions before an overwrite or a deletion are kept, so they use more space.",
    "pair.noneChosen": "Choose at least one bucket.", "pair.startedSend": "Backups to {name} started",
    "pair.receiveTitle": "Receive backups", "pair.receiveDesc": "On the server whose buckets are backed up, open Protection, press Set up a backup and enter this code.",
    "pair.once": "Valid for 15 minutes, once. {t} left", "pair.copyAll": "Copy all", "pair.otherAddr": "Other addresses",
    "pair.waiting": "Waiting for the other server…", "pair.started": "Receiving backups from {name}.",
    "pair.expired": "The code can no longer be used (it expired, or too many wrong attempts). Press Receive backups again.",
    "pair.state.waiting": "Setting up", "pair.state.copying": "First copy ({n} checked)", "pair.state.sending": "Sending ({q} left)",
    "pair.state.failing": "Not sent", "pair.state.ok": "Up to date", "pair.sent": "{n} sent",
    "pair.addBuckets": "Add buckets", "pair.stop": "Stop", "pair.noMore": "No other bucket can be added.",
    "pair.confirmStop": "Stop the backups to {name}? The backups already there stay.",
    "pair.stopReceiving": "Stop receiving", "pair.confirmStopReceiving": "Stop receiving from {name}? Its keys stop working. The data received stays.",
    "pair.forget": "Remove from the list", "pair.stoppedHere": "Receiving stopped", "pair.stoppedSender": "The sender stopped",
    "pair.last": "Last received: {t}", "pair.lastNone": "Nothing received yet (after a restart, shown again once something arrives)",
    "pair.deletesOn": "deletions applied", "pair.badge": "backup ({name})",
    "pair.why.denied": "The destination stopped receiving, or the keys are no longer valid.", "pair.why.unreachable": "The destination cannot be reached: check its power, the network and the port.",
    "pair.why.cert": "The destination's certificate changed: set the backup up again.", "pair.why.bucket": "The bucket is missing on the destination.",
    "pair.err.BadCode": "The code is wrong or expired: show a new one on the destination.",
    "pair.err.NotFound": "No server on this network shows this code: enter the destination's address too.",
    "pair.err.Unreachable": "The destination cannot be reached: check the address and its S3 port (usually 9000).",
    "pair.err.Certificate": "The destination's certificate is not the one it states: something between the servers may be answering in its place.",
    "pair.err.Refused": "The destination refused: ", "pair.err.Stopped": "The destination no longer receives backups from this server.",
    "bak.title": "Configuration backup", "bak.desc": "Download IAM (users, groups, policies, access keys) and the settings of every bucket as a file encrypted with a passphrase. Object data is not included.",
    "bak.pass": "Passphrase (12+ characters)", "bak.passHint": "The passphrase is not stored. Without it the backup cannot be restored, so keep it somewhere else.",
    "bak.download": "Download", "bak.downloaded": "Backup downloaded", "bak.short": "Use a passphrase of at least 12 characters",
    "bak.restore": "Restore", "bak.restoreDesc": "Bring IAM and the bucket settings back from a backup file. The current IAM is replaced by the backup, and missing buckets are created.",
    "bak.restoreBtn": "Restore", "bak.noFile": "Choose a backup file",
    "bak.confirm": "Restore IAM and the bucket settings from this backup? The current users and policies are replaced.",
    "bak.restored": "Restored ({b} bucket(s), {u} user(s))",
    "nav.cluster": "Cluster", "cl.nodes": "Nodes", "cl.count": "{n} node(s)", "cl.node": "Node", "cl.role": "Metadata role", "cl.version": "Version", "cl.self": "this node",
    "cl.role.leader": "leader", "cl.role.voter": "voter", "cl.role.learner": "learner",
    "cl.meta": "Metadata (Raft): {state}, leader {leader}, term {term}",
    "cl.remove": "Remove member", "cl.removed": "Member removed",
    "cl.confirmRemove": "Remove node {node} from the metadata membership? Use this only for a node that will not come back. Type the node URL to continue.",
    "cl.removeHint": "Remove member takes a node that is gone for good out of the metadata group (pinion cluster remove). It does not change the drive layout.",
    "cl.single": "This server runs alone. Add machines below shows how to grow it.",
    "conv.title": "Add machines", "conv.desc": "Make this server node 1 of a cluster, keeping its data, users and settings. New machines then join with one command.",
    "conv.host": "Address of this server (reachable from the other machines)",
    "conv.step1": "Run on this server (it may keep running):",
    "conv.step2": "Restart the server. The same command works.", "conv.step3": "Come back to this page and add the new machines: one that runs `pinion join` shows under New servers (the line of Add nodes works too).",
    "conv.addresses": "This server's addresses: {list} (choose one the other machines reach)",
    "conv.https": "After the restart, S3 is served over HTTPS with the cluster certificate: point the applications to https:// and have them trust the ca.crt it names (a server with its own certificate keeps it).",
    "conv.oneDrive": "A server with one drive cannot become a cluster node as it is. Create a cluster on the new machines, copy the data with pinion migrate, then point the applications to it.",
    "tier.cold": "cold (HDD)", "tier.coldHint": "A cold pool takes no new object; only the objects a lifecycle Transition (StorageClass COLD) moves go there.",
    "tier.toCold": "Make cold", "tier.toStandard": "Make standard", "tier.confirmCold": "Put pool {n} in the cold tier (slower drives such as HDDs)? New objects go to the other pools, and lifecycle Transitions move old objects here.",
    "tier.toColdDone": "The pool is cold", "tier.toStandardDone": "The pool is standard again",
    "rl.title": "Protect across machines", "rl.exposed": "Pool {pools} becomes unreadable while one machine is down (empty for now, but new data goes there too). Laid out again before data arrives, less moves.", "rl.atRiskBadge": "on one machine", "rl.safeBadge": "across machines",
    "rl.atRisk": "Data unreadable while one machine is down: {size} (lost if that machine breaks)", "rl.safe": "Any one machine can stop without losing data.",
    "rl.desc": "Lay the pools out again as one pool over every machine. Like a RAID: two machines give one machine's worth of space, three give two. S3 keeps serving while the data moves.",
    "rl.shape": "New pool: {drives} drives on {nodes} machines, {sets} set(s) of {size}, parity {parity} ({eff}% of the space holds data)",
    "rl.survives.data": "A machine that stops loses no data and reads go on; writes wait until it is back (with a witness, settings can still change).",
    "rl.survives.service": "A machine that stops: reads and writes go on.",
    "rl.space": "Data {data}: it takes {used} now and {need} after.",
    "rl.drives": "Drives", "rl.free": "Free", "rl.need": "Needs", "rl.writes": "Writes", "rl.perDrive": "{size} per drive",
    "rl.ssd": "Writes estimates what each machine's SSDs write during the re-layout. Old shards are only deleted, which writes nothing.",
    "rl.rate": "Speed limit (MB/s)", "rl.rateHint": "Empty: no limit. A limit keeps the drives cooler and responsive (the total written stays the same).", "rl.noLimit": "no limit",
    "rl.cleanTrash": "Empty the expired trash first (less to move)", "rl.start": "Start the re-layout",
    "rl.confirmStart": "Lay the pools out again over every machine? The data of the old pools moves to the new pool, then the old pools are decommissioned. If you stop, the data moved so far stays readable.",
    "rl.started": "Re-layout started", "rl.phase.clean": "Emptying the trash.", "rl.phase.add": "Preparing the new pool.", "rl.phase.drain": "Moving the data.",
    "rl.progress": "{moved} objects ({size}) moved.", "rl.rateNow": "At most {rate}/s", "rl.retrying": "Retrying:",
    "rl.setRate": "Change the limit", "rl.rateSet": "Limit changed", "rl.stop": "Stop", "rl.confirmStop": "Stop the re-layout? The data moved stays in the new pool and stays readable.", "rl.stopped": "Re-layout stopped",
    "rl.lastDone": "The re-layout is done (new pool {pool}).",
    "rl.witnessHint": "With two machines, a witness with no drive (a small VM or a Raspberry Pi) as a third machine keeps settings and operations going when one machine stops.",
    "rl.addWitness": "Add a witness", "rl.witnessOpened": "Waiting for the witness to join",
    "ns.title": "New servers", "ns.count": "{n} waiting", "ns.desc": "New servers running `pinion join` on this network show here. Tick the ones to add and enter the 6-digit code each one shows.",
    "ns.server": "Server", "ns.drives": "Drives", "ns.code": "Code", "ns.driveCount": "{n} drives", "ns.noDrive": "none (witness only)",
    "ns.version": "Another version ({v}; this cluster runs {mine}). Run the same version.",
    "ns.codeHint": "The code is on the new server's screen (docker logs for a container). A server is added only with its code.",
    "ns.addPool": "Add as a pool", "ns.addWitness": "Add as a witness", "ns.chooseFirst": "Tick the servers to add", "ns.oneWitness": "Add one witness at a time",
    "ns.wrongCode": "The code for {name} does not match. Enter the 6 digits {name} shows (docker logs for a container).",
    "ns.added": "Adding: once they joined, the new pool takes data", "ns.addedWitness": "Adding the witness",
    "ns.none": "No server is waiting yet.",
    "ns.step1": "Install Pinion on the new server and run (no token needed):", "ns.step2": "It shows here within seconds. Tick it, enter the code it shows, and add it.",
    "ns.dockerHint": "--network host is needed. List its drives as -v /data2:/data2 and so on.",
    "ns.address": "Find by address", "ns.addressHint": "Not listed (another network, a firewall)? Enter an address the new server shows. The new server must accept TCP 9000, and the cluster's nodes UDP 9078.", "ns.find": "Find", "ns.foundOne": "Found",
    "wit.title": "Add a witness", "wit.waiting": "waiting", "wit.desc": "A witness holds no data: it only votes in the metadata and holds locks, so that one of two machines keeps a majority when the other stops.",
    "wit.step1": "Install Pinion on the witness machine and run:", "wit.step2": "It shows here once it joined.", "wit.badge": "witness", "wit.role": "votes and locks",
    "cl.sets": "{sets} erasure set(s) of {size} drives, parity {parity}", "cl.oneDrive": "A single drive. With more drives, erasure coding protects the data.",
    "cl.heal": "Heal and verify", "cl.running": "running",
    "cl.healDesc": "Checks every object and rebuilds damaged or missing fragments from the other drives. Verify only checks and repairs nothing.",
    "cl.lastHeal": "Last heal: started {t}", "cl.lastVerify": "Last verify: started {t}", "cl.checking": "{n} checked so far…", "cl.checked": "{n} checked (finished {t})",
    "cl.noJob": "No heal or verify has run since the server started.", "cl.allBuckets": "All buckets", "cl.deep": "Read the contents too (slower)",
    "cl.startHeal": "Start heal", "cl.startVerify": "Verify", "cl.stop": "Stop",
    "cl.healHint": "Damage found by reads is repaired automatically too; run a heal here to check everything at once.",
    "cl.pools": "Pools", "cl.poolsDesc": "The state of every pool (group of drives). Decommissioning a pool moves its data to the other pools.",
    "cl.pool": "Pool (first drive)", "cl.shape": "Layout", "cl.data": "Data", "cl.decom": "Decommission",
    "cl.pool.active": "active", "cl.pool.decommissioning": "decommissioning", "cl.pool.decommissioned": "decommissioned", "cl.absent": "drives absent",
    "cl.poolShape": "{d} drives, sets of {s}, parity {p}", "cl.decomProgress": "{moved} moved ({size}), {failed} failed",
    "cl.st.ok": "ok", "cl.st.healed": "healed", "cl.st.damaged": "damaged", "cl.st.failed": "cannot repair", "cl.st.removed": "leftover removed", "cl.decommission": "Decommission", "cl.decomStarted": "Decommission started. S3 keeps working until it ends.",
    "cl.confirmDecom": "Decommission pool {n} and move its data to the other pools? This takes a while. Type the pool number {n} to continue.",
    "cl.grow": "Change the layout", "cl.growDesc": "Drives, nodes and pools are set by the command line the server starts with. To change them, stop the server and start it with the new layout.",
    "cl.growPool": "To add drives to a single server, list them as a new pool after the existing drives.", "cl.growDocs": "Details:", "cl.docs": "distributed setup documentation",
    "cl.pool.adding": "adding",
    "cl.decomDone": "Decommissioned. Remove the pool's drives from the command line and restart.",
    "cl.decomKeep": "Decommissioned (emptied by a re-layout). The same disks hold a pool in use: do not delete this pool's drives (directories) or remove them from the command line or the node list.",
    "drives.retired": "decommissioned",
    "cl.decomDoneNodes": "Decommissioned. The machines that held only this pool left the cluster and can be turned off; the other nodes start without the pool from now on (if they start with a hand-written node list, remove the pool from it).",
    "add.title": "Add nodes", "add.desc": "Set up new machines and run the one line shown here on each: they join as a new pool, which is used once all of them are up. Existing data stays where it is.",
    "add.nodes": "New machines", "add.nodesHint": "With 2 or more, a machine that stops loses no data; with 3 or more, writes go on while it is down.",
    "add.drives": "Drives of each machine", "add.drivesHint": "The directories the new machines use: the same paths as this node (each machine can use others).",
    "add.shape": "{n} machines × {d} drives = {total} drives, in {sets} set(s) of {size} drives with parity {p}.", "add.capacity": "About {size} more usable space (with drives as large as the current ones).",
    "add.nodeSafe": "The pool keeps working when one machine stops ({p} drives of a set may fail).",
    "add.nodeReadSafe": "A machine that stops loses no data and reads go on; writes wait until it is back (with three machines or more, writes go on too).",
    "add.nodeUnsafe": "With this layout, the pool stops working when one machine stops. Add machines or use fewer drives.",
    "add.oneNode": "A pool of one machine cannot be read while that machine is down.",
    "add.badShape": "{n} drives cannot be divided into sets of 2 to 16. Change the number of drives.",
    "add.start": "Start", "add.waiting": "{j}/{n} joined",
    "add.openDesc": "Waiting for {n} machines with {d} drives each.",
    "add.step1": "Install Pinion on each new machine and run:", "add.docker": "With Docker",
    "add.drivesNote": "Drives: {drives} (give others with --drives)",
    "add.step2": "Once all of them run, the pool is added and used. This page updates by itself.",
    "add.drivesCol": "Drives", "add.running": "running", "add.notAnswering": "not answering",
    "add.notYet": "Not added yet:", "add.secret": "This line carries a key that hands out the root credentials: treat it like the root password and do not keep it once the machines joined.",
    "add.cancel": "Cancel", "add.confirmCancel": "Cancel the request? The machines that joined leave the cluster.",
    "add.canceled": "Request canceled", "add.done": "The new pool was added",
    "add.static": "This cluster was started with a hand-written node list. Add nodes in two steps:",
    "add.static1": "Start the new nodes with the current list followed by their own drives (they wait).",
    "add.static2": "On a running node, add them as a pool:",
    "nav.topology": "Topology", "topo.title": "Topology",
    "topo.map.lead": "A map of this server, the Pinion servers on the same network and the servers it is linked to. A wire is a backup; data flows the way the arrow points.",
    "topo.map.alt": "Map of the servers", "topo.map.found": "Found (not linked)", "topo.map.sending": "Sending", "topo.map.upToDate": "Up to date",
    "topo.map.receivingFrom": "Sends here", "topo.map.waitingNo": "Waiting {n}",
    "topo.map.dragHint": "Drag from This server to another box to send backups there. Or press a box and choose Send backups here.",
    "topo.map.dropMiss": "Drop the wire on a Pinion box.", "topo.map.sendHere": "Send backups here", "topo.map.openConsole": "Open its Console",
    "topo.map.rescan": "Look again", "topo.map.byAddress": "Add by address",
    "topo.map.empty": "No other Pinion was found on this network. To send to a server on another network, use Add by address.",
    "topo.map.discoveryOff": "Network discovery is off on this server (PINION_LAN_DISCOVERY=off). Use Add by address.",
    "topo.card.self": "This server. Sends to {send}, receives from {recv}.",
    "topo.req.state.waiting": "Waiting for approval. Number", "topo.req.state.linking": "Approved. Setting up…", "topo.req.state.done": "Linked. Backups are on their way.",
    "topo.req.state.declined": "Declined, or it expired.", "topo.req.state.failed": "Could not be set up.", "topo.req.state.expired": "Not approved within 10 minutes.",
    "topo.req.state.canceled": "Canceled.", "topo.req.canceled": "Canceled",
    "topo.conn.title": "Send backups to {name}", "topo.conn.connect": "Link", "topo.conn.noBuckets": "There is no bucket to send. Create one first.",
    "topo.conn.compare": "{name}'s Console now asks for approval with this number. Ask its administrator to press Approve if the number is the same.",
    "topo.conn.waiting": "Waiting for {name} to approve (up to 10 minutes)…", "topo.conn.closeOk": "You can close this window. Once approved, this server finishes the setup.",
    "topo.appr.banner": "{name} ({from}) wants to send its backups here.", "topo.appr.check": "Review",
    "topo.appr.title": "Receive backups from this server?", "topo.appr.who": "{name} ({from}) wants to send its backups here.",
    "topo.appr.compare": "Approve if the sending server shows the same number. If it shows another number, something in between took its place: decline.",
    "topo.appr.what": "Approving creates a user for this link only and receiving buckets with versioning on.",
    "topo.appr.approve": "Approve", "topo.appr.decline": "Decline", "topo.appr.approved": "Receiving backups from {name} approved", "topo.appr.declined": "Declined",
    "topo.addr.desc": "Enter the address of a Pinion the network does not show (at another site, for example).",
    "topo.fold": "More details", "topo.fold.desc": "summary, list, seven checks, legend",
    "topo.lead": "This server and the servers it replicates with.",
    "topo.clusterNote": "This server is a cluster of {n} nodes. The queue counts and the last received time are those of the node that answered.",
    "topo.fromProtection": "See every connection and its state on the Topology page",
    "topo.na": "not available", "topo.naHint": "Asking the other server is not possible yet, and this server cannot know this on its own.",
    "topo.never": "nothing yet", "topo.sep": ": ", "topo.listSep": ", ",
    "topo.dur.s": "{n} s", "topo.dur.m": "{n} min", "topo.dur.h": "{h} h", "topo.dur.hm": "{h} h {m} min", "topo.dur.d": "{d} d", "topo.dur.dh": "{d} d {h} h",
    "topo.state.ok": "OK", "topo.state.degraded": "Attention", "topo.state.down": "Down", "topo.state.unknown": "Cannot be checked", "topo.state.up": "Running",
    "topo.reason.failing": "keeps failing", "topo.reason.retrying": "retrying", "topo.reason.lag": "replication lag",
    "topo.reason.resync-failed": "the resync failed", "topo.reason.stopped": "the backup is stopped",
    "topo.reason.no-recent-replica": "nothing received in the last hour", "topo.reason.no-replica-yet": "nothing received since this server started", "topo.reason.not-registered": "replication has not started yet",
    "topo.reason.pending": "replication cannot start (it is retried)", "topo.reason.no-rule": "no bucket uses this target",
    "topo.reason.rule-disabled": "the replication rule is disabled",
    "topo.role.self": "This server", "topo.role.replication-target": "Replication target", "topo.role.replication-source": "Replication source",
    "topo.kind.pinion": "Pinion server", "topo.kind.s3": "S3-compatible server",
    "topo.kind.s3.note": "A replication target registered by hand. This server cannot tell yet whether it is a Pinion.",
    "topo.sum.replication": "Replication", "topo.sum.retention": "Version retention", "topo.sum.none": "Not set", "topo.sum.unlimited": "Unlimited",
    "topo.sum.okLag": "OK (replication lag {lag})", "topo.sum.lag": "Replication lag {lag}", "topo.sum.noBuckets": "No buckets",
    "topo.sum.offBuckets": "Not set ({k} bucket(s))", "topo.sum.someBuckets": "{k} of {n} buckets; the shortest value",
    "topo.sum.scope": "Buckets of this server; the shortest value", "topo.sum.sending": "What this server sends",
    "topo.diagram": "Diagram",
    "topo.diagram.alt": "Diagram: replication sources on the left, this server in the middle, replication targets on the right. Arrows show the direction of replication, and the second line of every server states its state in words. The server list below holds the same.",
    "topo.diagram.more": "{n} more", "topo.diagram.flows": "{n} bucket(s)", "topo.diagram.arrow": "Replication from {from} to {to}: {state}",
    "topo.diagram.empty": "No replication targets or sources yet.", "topo.diagram.setup": "Register one on the Protection page",
    "topo.list": "Servers", "topo.col.server": "Server", "topo.col.role": "Role", "topo.detail": "Details of {name}",
    "topo.n.free": "Free space", "topo.n.freeOf": "{free} of {total}", "topo.n.lastReceived": "Last received",
    "topo.sec.sending": "Replication (sending)", "topo.sec.receiving": "Replication (receiving)", "topo.sec.buckets": "Buckets",
    "topo.sec.protection": "Data protection", "topo.sec.replicaProtection": "Protection of the replicas", "topo.sec.endpoints": "Endpoints",
    "topo.sec.events": "Events", "topo.sec.actions": "Actions",
    "topo.sending.none": "This server sends no replication.",
    "topo.receiving.hint": "The state of receiving is judged from the time a replica last arrived since this server started. The queue and the replication lag are known only to the replication source.",
    "topo.flow.pair": "Bucket → target bucket", "topo.flow.pairIn": "Source bucket → bucket",
    "topo.flow.retrying": "Waiting to retry", "topo.flow.failed": "Failed", "topo.flow.completed": "Done", "topo.flow.sendTime": "Send time",
    "topo.flow.workers": "Workers", "topo.flow.deletes": "Delete markers replicated",
    "topo.flow.shared": "Replication rules of more than one bucket use the same target. The queue and failure counts are the totals of those buckets.",
    "topo.flow.rules": "{n} replication rules send this bucket to this target (shown as one)",
    "topo.ep.container": "These are the addresses inside the container. The address other machines connect to depends on the ports the container publishes. Set PINION_SERVER_URL to show that address here.",
    "topo.resync.line": "{s} ({n} key(s) looked at, {q} version(s) queued)", "topo.resync.stop": "Stop the resync",
    "topo.resync.confirmStop": "Stop the resync of {b}? A stopped resync cannot be continued from where it stopped.",
    "topo.bucket.lifecycle": "Lifecycle", "topo.bucket.text": "Full-text search", "topo.bucket.receiving": "Receiving", "topo.bucket.replicated": "Sending",
    "topo.bucket.lockNoDefault": "On (no default retention)",
    "topo.prot.redundancy": "Redundancy", "topo.prot.keys": "Permissions of the target's access key",
    "topo.prot.srcKey": "Whether the replication source's access key can delete the replicas", "topo.replica.here": "The replicas are in these buckets of this server.",
    "topo.ep.clients": "Client hosts", "topo.ep.from": "Connects from",
    "topo.act.replication": "Replication settings",
    "topo.link.pinned": "Certificate pinned", "topo.link.future": "Buckets created later are sent too",
    "topo.link.stopped.here": "Receiving was stopped on this server", "topo.link.stopped.sender": "The replication source stopped sending",
    "topo.checks": "Protection against ransomware",
    "topo.checks.desc": "The items higher up matter more. An item this server cannot judge on its own says so; it counts neither as passed nor as failed.",
    "topo.check.state.ok": "OK", "topo.check.state.warn": "Attention", "topo.check.state.fail": "Action needed", "topo.check.state.unknown": "Cannot be checked",
    "topo.check.replica": "Another server holds a replica", "topo.check.versions": "Earlier versions stay after a delete or an overwrite",
    "topo.check.object-lock": "Not even an administrator can delete the replicas within the period", "topo.check.source-compromise": "The replicas stay when the replication source is compromised",
    "topo.check.lag": "Replication is not late", "topo.check.expected": "Scheduled arrivals come in", "topo.check.config-backup": "There is a configuration backup",
    "topo.check.replica.ok": "Every bucket has an enabled replication rule and reaches its replication target.",
    "topo.check.replica.target-down": "Buckets that do not reach their replication target: {list}",
    "topo.check.replica.no-replication": "No bucket has an enabled replication rule: {list}",
    "topo.check.replica.some-buckets": "Buckets without an enabled replication rule: {list}",
    "topo.check.replica.fix": "Register a replication target", "topo.check.versions.fix": "Set how long versions are kept",
    "topo.check.versions.ok.days": "Versioning is on for every bucket. The shortest version retention is {days} days.",
    "topo.check.versions.ok.unlimited": "Versioning is on for every bucket, and earlier versions are kept without a limit.",
    "topo.check.versions.versioning-off": "Buckets without versioning: {list}",
    "topo.check.versions.short-retention": "Buckets that keep earlier versions for less than {n} days: {list}",
    "topo.check.lag.ok": "The replication lag is {lag} (threshold {limit}), and nothing keeps failing.",
    "topo.check.lag.lag": "The replication lag is {lag}, over the threshold of {limit}.",
    "topo.check.lag.retrying": "What could not be sent is being retried (replication lag {lag}).",
    "topo.check.lag.failing": "Sending to a replication target keeps failing (replication lag {lag}).",
    "topo.check.lag.resync-failed": "A resync failed. Run it again.",
    "topo.check.lag.no-replication": "Nothing is replicated, so this cannot be judged.",
    "topo.check.why.no-buckets": "There are no buckets to judge.",
    "topo.check.why.needs-peer-info": "Asking the replication target is not possible yet, so this server cannot judge it.",
    "topo.check.why.not-available": "Scheduled arrivals cannot be registered yet.",
    "topo.check.why.not-recorded": "The time of the last configuration backup is not recorded. Take one regularly.",
    "topo.check.partial": "Judged from the buckets of this server only. The settings of the replication target cannot be checked.",
    "topo.check.more": " and {n} more", "topo.check.onProtection": " (Protection page)",
    "topo.legend": "Legend", "topo.legend.ok": "Green: OK", "topo.legend.degraded": "Amber: attention (replication lag, or retrying)",
    "topo.legend.down": "Red: down (failing for 10 minutes or longer)", "topo.legend.unknown": "Grey: cannot be checked",
    "topo.legend.arrow": "A solid arrow is replication (asynchronous). Its color shows the state only, and the same state is written in words.",
    "topo.terms": "Terms",
    "topo.term.replication": "Replication", "topo.term.target": "Replication target / replication source", "topo.term.lag": "Replication lag",
    "topo.term.queue": "Queue", "topo.term.resync": "Resync", "topo.term.retention": "Version retention", "topo.term.lock": "Object Lock",
    "topo.term.endpoint": "Endpoint", "topo.term.accessKey": "Access key",
    "topo.tip.replication": "Replication (asynchronous) keeps sending objects to another server after each write has finished.",
    "topo.tip.target": "A replication target is the server that receives the replicas; the replication source is the server that sends them.",
    "topo.tip.lag": "The replication lag is how long the oldest version that is not sent yet has been waiting.",
    "topo.tip.queue": "The queue is the number of versions waiting to be sent to the replication target.",
    "topo.tip.resync": "A resync walks the objects already in a bucket and sends them to the replication target again.",
    "topo.tip.retention": "The version retention is the number of days an earlier version stays after a delete or an overwrite.",
    "topo.tip.lock": "Object Lock keeps anyone from deleting a version for a set period.",
    "topo.tip.endpoint": "An endpoint is the address (URL) for reaching the S3 API or the Console.",
    "topo.tip.accessKey": "An access key is the ID that names you to the S3 API; it goes with a secret key.",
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
  server: ["M4 4h16v6H4z", "M4 14h16v6H4z", "M8 7h.01M8 17h.01"],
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
  topology: ["M3 9h6v6H3z", "M15 9h6v6h-6z", "M9 12h6", "M12.5 9.5 15 12l-2.5 2.5"],
  cloud: ["M7 18a4 4 0 0 1-.5-8A5.5 5.5 0 0 1 17 9.5a4.25 4.25 0 0 1 .5 8.5H7Z"],
  lock: ["M6 11h12v9H6z", "M8.5 11V8a3.5 3.5 0 0 1 7 0v3"],
  network: ["M9 3h6v5H9z", "M3 16h6v5H3z", "M15 16h6v5h-6z", "M12 8v4M6 16v-4h12v4"],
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
  const panel = h("section", { class: "panel" });
  main.append(crumbs, bucketTabs(bucket, "objects"), panel);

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

}

// bucketTabs is the tab bar of a bucket: its objects and its settings.
function bucketTabs(bucket, current) {
  return h("nav", { class: "tabs", "aria-label": bucket }, [["objects", "#/b/" + enc(bucket) + "/", "bucket.objects"], ["settings", "#/bs/" + enc(bucket), "bucket.settings"]]
    .map(([k, href, label]) => h("a", { href, class: k === current ? "active" : "", "aria-current": k === current ? "page" : null }, t(label))));
}

// numInput is a small number field.
function numInput(value, min, max) {
  return h("input", { type: "number", min: String(min), max: String(max), value: value ? String(value) : "", class: "num-in" });
}

const PUBLIC_READ = (bucket) => ({
  Version: "2012-10-17",
  Statement: [{ Effect: "Allow", Principal: "*", Action: ["s3:GetObject"], Resource: ["arn:aws:s3:::" + bucket + "/*"] }],
});

async function viewBucketSettings(main, bucket) {
  main.append(h("div", { class: "crumbs" }, h("a", { href: "#/buckets" }, t("nav.buckets")), " / ", h("a", { href: "#/b/" + enc(bucket) + "/" }, bucket)),
    bucketTabs(bucket, "settings"));
  const base = "/buckets/" + enc(bucket);
  const [s, list] = await Promise.all([api("GET", base + "/settings"), api("GET", "/buckets")]);
  const info = list.buckets.find((b) => b.name === bucket) || {};
  const section = (title, badge, desc, ...rest) => h("section", { class: "panel" }, h("h2", {}, title, " ", badge || ""), desc ? h("p", { class: "muted" }, desc) : "", ...rest);

  // Versioning.
  const locked = s.lock.enabled;
  main.append(section(t("col.versioning"), versioningBadge(s.versioning), t("set.versioningDesc"),
    h("div", { class: "row" },
      s.versioning !== "Enabled" ? h("button", { onclick: () => act(() => api("POST", base + "/versioning", { status: "Enabled" })) }, t("set.enable")) : "",
      s.versioning === "Enabled" && !locked ? h("button", { class: "ghost", onclick: () => confirm(t("set.confirmSuspend")) &&
        act(() => api("POST", base + "/versioning", { status: "Suspended" })) }, t("set.suspend")) : "",
      locked ? h("span", { class: "muted" }, t("set.lockKeepsVersioning")) : "")));

  // Trash.
  const days = numInput(info.trashDays || 7, 1, 3650);
  main.append(section(t("trash.title"), info.trashDays ? h("span", { class: "badge on" }, t("days", { n: info.trashDays })) : h("span", { class: "badge" }, t("off")),
    t("trash.desc"),
    h("div", { class: "row" }, days, h("span", { class: "muted" }, t("set.daysUnit")),
      h("button", { onclick: () => act(() => api("POST", base + "/trash", { days: parseInt(days.value, 10) || 0 }), t("trash.saved")) }, t("trash.apply")),
      info.trashDays ? h("button", { class: "ghost", onclick: () => act(() => api("POST", base + "/trash", { days: 0 }), t("trash.saved")) }, t("trash.disable")) : "")));

  // Object Lock.
  const mode = h("select", { "aria-label": t("set.mode") }, ["GOVERNANCE", "COMPLIANCE"].map((m) => h("option", { value: m, selected: m === (s.lock.mode || "GOVERNANCE") }, t("set.mode." + m))));
  const ldays = numInput(s.lock.days || (s.lock.years ? s.lock.years * 365 : 30), 1, 36500);
  const lockBadge = !locked ? h("span", { class: "badge" }, t("off"))
    : s.lock.mode ? h("span", { class: "badge on" }, s.lock.mode + " " + (s.lock.days ? t("days", { n: s.lock.days }) : t("set.years", { n: s.lock.years })))
      : h("span", { class: "badge warn" }, t("set.lockNoDefault"));
  main.append(section(t("set.lock"), lockBadge, t("set.lockDesc"),
    locked ? "" : h("p", { class: "notice" }, t("set.lockForever")),
    h("div", { class: "row" }, mode, ldays, h("span", { class: "muted" }, t("set.daysUnit")),
      h("button", { onclick: () => {
        const n = parseInt(ldays.value, 10) || 0;
        if (!locked && !confirm(t("set.confirmLock", { name: bucket }))) return;
        if (mode.value === "COMPLIANCE" && !confirm(t("set.confirmCompliance", { n }))) return;
        act(() => api("POST", base + "/lock", { mode: mode.value, days: n }));
      } }, locked ? t("trash.apply") : t("set.enableLock")),
      locked && s.lock.mode ? h("button", { class: "ghost", onclick: () => act(() => api("POST", base + "/lock", {})) }, t("set.clearDefault")) : ""),
    h("p", { class: "hint" }, t("set.modeHint"))));

  // Lifecycle rules (the trash rules are managed above).
  const ruleText = (r) => [r.expireDays ? t("set.lc.expire", { n: r.expireDays }) : "", r.expireDate ? t("set.lc.expireDate", { d: r.expireDate }) : "",
    r.noncurrentDays ? t(r.keepVersions ? "set.lc.noncurrentKeep" : "set.lc.noncurrent", { n: r.noncurrentDays, k: r.keepVersions }) : "",
    r.expiredMarkers ? t("set.lc.markers") : "", r.abortDays ? t("set.lc.abort", { n: r.abortDays }) : ""].filter(Boolean).join(" · ");
  const lcEditor = () => {
    const id = h("input", { type: "text", required: true, maxlength: "255", autocomplete: "off" });
    const prefix = h("input", { type: "text", placeholder: "logs/", autocomplete: "off" });
    const exp = numInput(0, 1, 36500), nc = numInput(0, 1, 36500), keep = numInput(0, 1, 100), abort = numInput(0, 1, 3650);
    const line = (input, label) => h("div", { class: "row" }, input, h("span", {}, label));
    modal(t("set.lc.add"), [field(t("col.name"), id), field(t("set.prefix"), prefix, t("set.prefixHint")),
      field(t("set.lc.actions"), h("div", { class: "stack" }, line(exp, t("set.lc.expireIn")), line(nc, t("set.lc.noncurrentIn")),
        line(keep, t("set.lc.keepIn")), line(abort, t("set.lc.abortIn"))), t("set.lc.actionsHint"))],
    t("create.submit"), async () => {
      const n = (el) => parseInt(el.value, 10) || 0;
      await api("POST", base + "/lifecycle", { id: id.value.trim(), prefix: prefix.value, expireDays: n(exp), noncurrentDays: n(nc), keepVersions: n(keep), abortDays: n(abort) });
      toast(t("saved")); render();
    });
  };
  const own = s.lifecycle.filter((r) => !r.trash);
  main.append(section(t("set.lc.title"), own.length ? h("span", { class: "badge on" }, String(own.length)) : h("span", { class: "badge" }, t("off")), t("set.lc.desc"),
    own.length ? h("table", {}, h("tbody", {}, own.map((r) => h("tr", {},
      h("td", { class: "mono" }, r.id), h("td", { class: "mono" }, r.prefix || t("set.allKeys")),
      h("td", {}, ruleText(r), r.other ? h("span", { class: "badge warn" }, t("set.lc.other")) : "", r.status !== "Enabled" ? h("span", { class: "badge" }, t("off")) : ""),
      h("td", { class: "num" }, h("button", { class: "danger", onclick: () => confirm(t("set.lc.confirmDelete", { name: r.id })) &&
        act(() => api("DELETE", base + "/lifecycle?id=" + enc(r.id)), t("objects.deleted")) }, t("delete"))))))) : "",
    h("div", { class: "row" }, btn("plus", t("set.lc.add"), { class: "ghost", onclick: lcEditor }))));

  // Replication (targets are registered on the Protection page).
  const repEditor = async () => {
    let targets = [];
    try { targets = (await adm("GET", "/replication/targets")).targets || []; } catch (e) { showErr(e); return; }
    if (!targets.length) { modal(t("set.rep.add"), [h("p", {}, t("set.rep.noTargets")), h("a", { href: "#/protection" }, t("set.rep.toProtection"))]); return; }
    const target = h("select", {}, targets.map((x) => h("option", { value: x.id }, x.id + " → " + x.endpoint + "/" + x.bucket)));
    const prefix = h("input", { type: "text", autocomplete: "off" });
    const markers = h("input", { type: "checkbox" });
    modal(t("set.rep.add"), [field(t("set.rep.target"), target), field(t("set.prefix"), prefix, t("set.prefixHint")),
      h("label", { class: "check" }, markers, h("span", {}, t("set.rep.markers"))), h("p", { class: "hint" }, t("set.rep.addHint"))],
    t("create.submit"), async () => {
      await api("POST", base + "/replication", { target: target.value, prefix: prefix.value, deleteMarkers: markers.checked });
      toast(t("saved")); render();
    });
  };
  main.append(section(t("set.rep.title"), s.replication.length ? h("span", { class: "badge on" }, t("on")) : h("span", { class: "badge" }, t("off")), t("set.rep.desc"),
    s.replication.length ? h("table", {}, h("tbody", {}, s.replication.map((r) => h("tr", {},
      h("td", { class: "mono" }, r.target + " → " + r.destBucket), h("td", { class: "mono" }, r.prefix || t("set.allKeys")),
      h("td", {}, r.deleteMarkers ? t("set.rep.withMarkers") : t("set.rep.noMarkers"), r.status !== "Enabled" ? h("span", { class: "badge" }, t("off")) : ""),
      h("td", { class: "num" }, h("button", { class: "danger", onclick: () => confirm(t("set.rep.confirmDelete", { name: r.target })) &&
        act(() => api("DELETE", base + "/replication?rule=" + enc(r.id)), t("objects.deleted")) }, t("delete"))))))) : "",
    h("div", { class: "row" }, btn("plus", t("set.rep.add"), { class: "ghost", onclick: repEditor }),
      s.replication.length ? h("button", { class: "ghost", onclick: async () => {
        try {
          const r = await adm("POST", "/replication/resync?bucket=" + enc(bucket) + "&wait=5");
          toast(r.state === "running" ? t("set.rep.resyncRunning") : t("set.rep.resyncDone", { n: r.queued || 0 }));
        } catch (e) { showErr(e); }
      } }, t("set.rep.resync")) : "")));

  // Quota (needs the admin:GetBucketQuota permission; hidden without it).
  try {
    const q = await api("GET", base + "/quota");
    const size = h("input", { type: "text", value: q.size ? fmtSize(q.size).replace(/\s+/g, "") : "", placeholder: "500GiB", "aria-label": t("quota.title") });
    const pct = q.size ? Math.min(100, Math.round(100 * q.used / q.size)) : 0;
    const setQuota = (v) => act(() => api("POST", base + "/quota", { size: v.trim() }), t("quota.saved"));
    main.append(section(t("quota.title"), q.size ? h("span", { class: "badge" + (pct >= 90 ? " warn" : " on") }, pct + "%") : h("span", { class: "badge" }, t("off")),
      t("quota.desc"),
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
  // Access: the bucket policy.
  const polEditor = (start) => {
    const doc = h("textarea", { class: "mono code", rows: "16", spellcheck: "false" });
    doc.value = JSON.stringify(start, null, 2);
    modal(t("set.pol.title"), [field(t("iam.document"), doc, t("set.pol.hint"))], t("iam.save"), async () => {
      let text;
      try { text = JSON.stringify(JSON.parse(doc.value)); } catch (e) { throw new Error(t("iam.badJSON", { e: e.message })); }
      await api("PUT", base + "/policy", undefined, text);
      toast(t("saved")); render();
    }, { wide: true });
  };
  let current = null;
  try { current = s.policy ? JSON.parse(s.policy) : null; } catch (e) { /* shown as is */ }
  main.append(section(t("set.pol.access"), info.public ? h("span", { class: "badge warn" }, t("public")) : s.policy ? h("span", { class: "badge" }, t("set.pol.custom")) : h("span", { class: "badge" }, t("private")),
    t("set.pol.desc"),
    s.policy ? h("pre", { class: "pv-text policy" }, current ? JSON.stringify(current, null, 2) : s.policy) : "",
    h("div", { class: "row" },
      h("button", { class: "ghost", onclick: () => polEditor(current || PUBLIC_READ(bucket)) }, s.policy ? t("iam.edit") : t("set.pol.add")),
      !s.policy ? h("button", { class: "ghost", onclick: () => confirm(t("set.pol.confirmPublic", { name: bucket })) &&
        act(() => api("PUT", base + "/policy", undefined, JSON.stringify(PUBLIC_READ(bucket)))) }, t("set.pol.makePublic")) : "",
      s.policy ? h("button", { class: "danger", onclick: () => confirm(t("set.pol.confirmDelete")) && act(() => api("DELETE", base + "/policy"), t("objects.deleted")) }, t("set.pol.remove")) : "")));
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
    if (!confirm(t("ti.estimate", { bucket, n: (e.objects || 0).toLocaleString(), t: (e.indexableObjects || 0).toLocaleString(), size: fmtSize(e.estimatedIndexBytes || 0), time: fmtDuration(e.estimatedSeconds || 0) }))) return false;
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
  sec.append(h("p", {}, t("ti.stats", { n: (st.objects || 0).toLocaleString(), k: (st.skipped || 0).toLocaleString(), size: fmtSize(st.diskBytes || 0), time: st.updated ? fmtDate(st.updated) : "-" })));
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
  if (level < 3) next.append(h("li", {}, t("prot.offsite")));
  next.append(h("li", {}, t("prot.backupCfg")));
  main.append(h("section", { class: "panel" }, h("h1", {}, t("prot.title")),
    h("p", {}, h("strong", {}, t("prot.current", { n: level })), " ", allTrash ? h("span", { class: "badge on" }, t("trash.title") + " ✓") : ""),
    info.server && info.server.protection ? h("p", { class: "muted" }, info.server.protection) : "", levels));
  if (me && me.admin) await backupLinks(main);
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
  if (me && me.admin) {
    await replicationTargets(main);
    main.append(backupPanel());
  }
}

// ---------------------------------------------------------------- distributed setup

// driveTable lists the drives of an erasure-coded server; retired (a Set of
// endpoints) marks the drives of decommissioned pools.
function driveTable(srv, retired) {
  return h("table", { class: "drives" }, h("tbody", {}, srv.driveStatus.map((d) => h("tr", {},
    h("td", { class: "nowrap" }, "d" + String(d.set * srv.erasure.setSize + d.index + 1)),
    h("td", { class: "mono path" }, d.endpoint),
    h("td", { class: "nowrap" }, retired && retired.has(d.endpoint) ? h("span", { class: "badge" }, t("drives.retired"))
      : d.online ? h("span", { class: "badge on" }, t("drives.online"))
      : h("span", { class: "badge danger", title: d.error || "" }, t("drives.offline"))),
    h("td", { class: "num nowrap" }, d.online ? fmtSize(d.free) + " " + t("drives.free") : "")))));
}

// soft calls the admin API and returns null instead of failing when the
// feature does not apply to this server (one node, one pool, no job yet).
async function soft(path, codes) {
  try { return await adm("GET", path); } catch (e) { if (codes.includes(e.code)) return null; throw e; }
}

async function viewCluster(main) {
  if (!me || !me.admin) { main.append(h("section", { class: "panel" }, h("p", {}, t("users.noadmin")))); return; }
  const [info, cl, pools, buckets] = await Promise.all([api("GET", "/info"), soft("/cluster", ["NotClustered"]),
    soft("/pools", ["OnePool"]), api("GET", "/buckets")]);
  const srv = info.server || {};
  const level = srv.protectionLevel || 0;
  main.append(pageHead(t("nav.cluster"), t("prot.current", { n: level }) + " — " + t("prot.l" + level)));

  // Nodes.
  if (cl) {
    const md = cl.metadata || {};
    main.append(h("section", { class: "panel" }, h("h2", {}, t("cl.nodes"), " ", h("span", { class: "badge" }, t("cl.count", { n: (cl.nodes || []).length }))),
      h("p", { class: "muted" }, t("cl.meta", { state: md.state || "?", leader: md.leader || "—", term: md.term || 0 })),
      h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("cl.node")), h("th", {}, t("col.status")), h("th", {}, t("cl.role")), h("th", {}, t("cl.version")), h("th", {}))),
        h("tbody", {}, (cl.nodes || []).map((n) => h("tr", {},
          h("td", { class: "mono" }, n.url, n.self ? h("span", { class: "badge" }, t("cl.self")) : ""),
          h("td", {}, n.online ? h("span", { class: "badge on" }, t("online")) : h("span", { class: "badge danger" }, t("drives.offline"))),
          h("td", {}, n.raft ? t("cl.role." + n.raft) : "—"),
          h("td", { class: "mono" }, n.version
            ? (n.version === srv.version ? n.version : h("span", { class: "badge warn" }, n.version))
            : "—"),
          h("td", { class: "num" }, n.self ? "" : h("button", { class: "danger", onclick: () => {
            if (prompt(t("cl.confirmRemove", { node: n.url })) !== n.url) return;
            act(() => adm("POST", "/cluster/remove?node=" + enc(n.url)), t("cl.removed"));
          } }, t("cl.remove"))))),
          (cl.witnesses || []).map((w) => h("tr", {}, h("td", { class: "mono" }, w), h("td", {}, h("span", { class: "badge" }, t("wit.badge"))),
            h("td", {}, t("wit.role")), h("td", {}), h("td", {}))))),
      h("p", { class: "hint" }, t("cl.removeHint"))));
  } else {
    main.append(h("section", { class: "panel" }, h("h2", {}, t("cl.nodes")), h("p", { class: "muted" }, t("cl.single"))));
  }

  // Drives.
  if (srv.driveStatus && srv.driveStatus.length) {
    main.append(h("section", { class: "panel" }, h("h2", {}, t("drives.title")),
      srv.erasure && !pools ? h("p", { class: "muted" }, t("cl.sets", { sets: srv.erasure.sets || 1, size: srv.erasure.setSize, parity: srv.erasure.parity })) : "",
      driveTable(srv, new Set(((pools && pools.pools) || []).filter((p) => p.state === "decommissioned").flatMap((p) => p.endpoints || [])))));
  } else {
    main.append(h("section", { class: "panel" }, h("h2", {}, t("drives.title")), h("p", { class: "muted" }, (srv.drives || []).join(", ")),
      h("p", { class: "hint" }, t("cl.oneDrive"))));
  }

  // Healing and verification.
  const healPanel = h("section", { class: "panel" });
  main.append(healPanel);
  const bucketSel = h("select", { "aria-label": t("col.bucket") }, h("option", { value: "" }, t("cl.allBuckets")), buckets.buckets.map((b) => h("option", { value: b.name }, b.name)));
  const deep = h("input", { type: "checkbox" });
  const opts = () => "?bucket=" + enc(bucketSel.value) + (deep.checked ? "&deep=1" : "");
  const start = async (kind) => {
    try { await adm("POST", "/" + kind + opts() + (kind === "verify" && !deep.checked ? "&deep=0" : "")); drawHeal(); } catch (e) { showErr(e); }
  };
  async function drawHeal() {
    let j = null;
    try { j = await soft("/heal", ["NoJob"]); } catch (e) { healPanel.replaceChildren(h("h2", {}, t("cl.heal")), h("p", { class: "error" }, e.message)); return; }
    const counts = j ? Object.entries(j.counts || {}).map(([k, v]) => h("span", { class: "badge" + (k === "ok" || k === "healed" ? " on" : k === "failed" || k === "damaged" ? " warn" : "") }, (I18N.en["cl.st." + k] ? t("cl.st." + k) : k) + " " + v)) : [];
    healPanel.replaceChildren(h("h2", {}, t("cl.heal"), " ", j && j.running ? h("span", { class: "badge warn" }, t("cl.running")) : ""),
      h("p", { class: "muted" }, t("cl.healDesc")),
      j ? h("div", { class: "job" },
        h("p", {}, t(j.kind === "verify" ? "cl.lastVerify" : "cl.lastHeal", { t: fmtDate(j.started) }), " · ",
          j.running ? t("cl.checking", { n: (j.checked || 0).toLocaleString() }) : t("cl.checked", { n: (j.checked || 0).toLocaleString(), t: fmtDate(j.finished) })),
        h("div", {}, counts), j.error ? h("p", { class: "error" }, j.error) : "",
        (j.items || []).length ? h("table", { class: "small" }, h("tbody", {}, j.items.slice(0, 50).map((it) => h("tr", {},
          h("td", { class: "mono" }, it.bucket + "/" + (it.key || "")), h("td", {}, h("span", { class: "badge" + (it.state === "healed" || it.state === "removed" ? " on" : " warn") }, I18N.en["cl.st." + it.state] ? t("cl.st." + it.state) : it.state)),
          h("td", { class: "muted" }, (it.drives || []).join(", "), it.detail ? " " + it.detail : ""))))) : "")
        : h("p", { class: "muted" }, t("cl.noJob")),
      h("div", { class: "row" }, bucketSel, h("label", { class: "check" }, deep, h("span", {}, t("cl.deep"))),
        j && j.running ? h("button", { class: "danger", onclick: async () => { try { await adm("DELETE", "/heal"); drawHeal(); } catch (e) { showErr(e); } } }, t("cl.stop"))
          : [h("button", { onclick: () => start("heal") }, t("cl.startHeal")), h("button", { class: "ghost", onclick: () => start("verify") }, t("cl.startVerify"))]),
      h("p", { class: "hint" }, t("cl.healHint")));
    if (j && j.running) setTimeout(() => { if (healPanel.isConnected) drawHeal(); }, 2000);
  }
  await drawHeal();

  // Pools.
  if (pools) {
    // A pool can be decommissioned while another one takes the data.
    const active = (pools.pools || []).filter((p) => p.state === "active" && p.present).length;
    const tbody = h("tbody", {}, (pools.pools || []).map((p) => {
      const d = p.decommission;
      const progress = d ? t("cl.decomProgress", { moved: (d.moved || 0).toLocaleString(), size: fmtSize(d.bytes || 0), failed: d.failed || 0 }) : "";
      return h("tr", {},
        h("td", {}, h("strong", {}, "#" + p.index), h("div", { class: "mono small muted break" }, p.first || "")),
        h("td", {}, h("span", { class: "badge" + (p.state === "active" ? " on" : " warn") }, t("cl.pool." + p.state)), p.present ? "" : h("span", { class: "badge" }, t("cl.absent")),
          p.tier === "cold" ? [" ", h("span", { class: "badge", title: t("tier.coldHint") }, t("tier.cold"))] : ""),
        h("td", { class: "nowrap" }, t("cl.poolShape", { d: p.drives, s: p.setSize, p: p.parity })),
        h("td", { class: "num nowrap" }, (p.objects || 0).toLocaleString() + " · " + fmtSize(p.bytes || 0)),
        h("td", {}, progress, d && d.lastError ? h("div", { class: "error small" }, d.lastError) : "",
          p.state === "decommissioned" ? h("div", { class: p.keepDrives ? "notice small" : "hint" }, t(p.keepDrives ? "cl.decomKeep" : cl ? "cl.decomDoneNodes" : "cl.decomDone")) : ""),
        h("td", { class: "num" }, p.state === "active" && p.present ? tierButton(p, pools.pools) : "", " ",
          p.state === "active" && p.present && active > 1 ? h("button", { class: "danger", onclick: () => {
          if (prompt(t("cl.confirmDecom", { n: p.index })) !== String(p.index)) return;
          act(() => adm("POST", "/pools/" + p.index + "/decommission"), t("cl.decomStarted"));
        } }, t("cl.decommission")) : p.state === "decommissioning" ? h("button", { class: "ghost", onclick: () =>
          act(() => adm("POST", "/pools/" + p.index + "/cancel")) }, t("cancel")) : ""));
    }));
    main.append(h("section", { class: "panel" }, h("h2", {}, t("cl.pools")), h("p", { class: "muted" }, t("cl.poolsDesc")),
      h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("cl.pool")), h("th", {}, t("col.status")), h("th", {}, t("cl.shape")),
        h("th", { class: "num" }, t("cl.data")), h("th", {}, t("cl.decom")), h("th", {}))), tbody)));
  }

  if (cl && pools) await relayoutPanel(main, cl);
  if (cl) await newServersPanel(main);
  await growPanel(main, cl, srv);
}

// newServersPanel lists the new servers waiting on the network (`pinion
// join` without a token) and adds them with the code each one shows.
async function newServersPanel(main) {
  const panel = h("section", { class: "panel" });
  main.append(panel);
  const state = {}; // id -> {checked, code}, kept across refreshes
  const addr = h("input", { type: "text", class: "mono", placeholder: "192.168.1.23", autocomplete: "off", spellcheck: "false", "aria-label": t("ns.address") });
  let busy = false;
  async function adopt(as) {
    const ids = Object.keys(state).filter((id) => state[id].checked);
    if (!ids.length) { toast(t("ns.chooseFirst"), true); return; }
    if (as === "witness" && ids.length !== 1) { toast(t("ns.oneWitness"), true); return; }
    busy = true;
    try {
      await adm("POST", "/cluster/discover/adopt", { machines: ids.map((id) => ({ id, code: state[id].code || "" })), as });
      ids.forEach((id) => delete state[id]);
      toast(t(as === "witness" ? "ns.addedWitness" : "ns.added"));
      render();
    } catch (e) {
      const m = e.code === "WrongCode" && /code for (.+) does not match/.exec(e.message || "");
      if (m) toast(t("ns.wrongCode", { name: m[1] }), true); else showErr(e);
    } finally { busy = false; }
  }
  async function draw() {
    if (!panel.isConnected) return;
    if (busy || (document.activeElement && panel.contains(document.activeElement) && document.activeElement.tagName === "INPUT")) {
      setTimeout(draw, 3000); // do not redraw under the cursor
      return;
    }
    let st;
    try { st = await adm("GET", "/cluster/discover"); } catch (e) { panel.remove(); return; }
    const servers = st.servers || [];
    const docker = "docker run -d --name pinion --restart unless-stopped --network host -v pinion:/home/nonroot/.pinion -v /data1:/data1 ghcr.io/paps-jp/pinion:" + (st.version || "latest") + " join";
    const parts = [h("h2", {}, t("ns.title"), " ", servers.length ? h("span", { class: "badge warn" }, t("ns.count", { n: servers.length })) : ""),
      h("p", { class: "muted" }, t("ns.desc"))];
    if (servers.length) {
      parts.push(h("table", {}, h("thead", {}, h("tr", {}, h("th", {}), h("th", {}, t("ns.server")), h("th", {}, t("ns.drives")), h("th", {}, t("ns.code")))),
        h("tbody", {}, servers.map((sv) => {
          const s = state[sv.id] || (state[sv.id] = { checked: false, code: "" });
          const box = h("input", { type: "checkbox", "aria-label": sv.name });
          box.checked = s.checked;
          box.addEventListener("change", () => { s.checked = box.checked; });
          const code = h("input", { type: "text", inputmode: "numeric", maxlength: "7", placeholder: "000 000", class: "mono code-input", value: s.code, "aria-label": t("ns.code") });
          code.addEventListener("input", () => { s.code = code.value; if (code.value.replace(/\D/g, "").length === 6) { s.checked = true; box.checked = true; } });
          const host = (sv.url || "").replace(/^https:\/\//, "");
          return h("tr", {},
            h("td", {}, box),
            h("td", {}, h("strong", {}, sv.name || sv.id), h("div", { class: "mono small muted" }, host),
              sv.compatible ? "" : h("div", { class: "warn small" }, t("ns.version", { v: sv.version, mine: st.version }))),
            h("td", {}, (sv.drives || []).length ? h("span", { title: sv.drives.join(" ") }, t("ns.driveCount", { n: sv.drives.length })) : h("span", { class: "muted" }, t("ns.noDrive"))),
            h("td", {}, code));
        }))),
        h("p", { class: "hint" }, t("ns.codeHint")),
        h("div", { class: "row" }, h("button", { onclick: () => adopt("pool") }, t("ns.addPool")), h("button", { class: "ghost", onclick: () => adopt("witness") }, t("ns.addWitness"))));
    } else {
      parts.push(h("p", {}, t("ns.none")),
        h("ol", { class: "steps" },
          h("li", {}, t("ns.step1"), h("div", { class: "row" }, h("code", { class: "mono break cmd" }, "pinion join"), copyBtn("pinion join")),
            h("details", {}, h("summary", {}, t("add.docker")), h("div", { class: "row" }, h("code", { class: "mono break cmd small" }, docker), copyBtn(docker)),
              h("p", { class: "hint" }, t("ns.dockerHint")))),
          h("li", {}, t("ns.step2"))));
    }
    parts.push(h("div", { class: "row find-row" }, field(t("ns.address"), addr, t("ns.addressHint")),
      h("button", { class: "ghost", onclick: async () => {
        if (!addr.value.trim()) return;
        try { await adm("POST", "/cluster/discover/probe", { address: addr.value.trim() }); addr.value = ""; toast(t("ns.foundOne")); draw(); } catch (e) { showErr(e); }
      } }, t("ns.find"))));
    panel.replaceChildren(...parts);
    setTimeout(draw, 3000);
  }
  await draw();
}

// tierButton puts an active pool in the cold tier (HDDs: only the objects a
// lifecycle Transition moves go there) or takes it out.
function tierButton(p, all) {
  if (p.tier === "cold") {
    return h("button", { class: "ghost", onclick: () => act(() => adm("POST", "/pools/" + p.index + "/tier?tier=standard"), t("tier.toStandardDone")) }, t("tier.toStandard"));
  }
  const others = all.filter((o) => o.index !== p.index && o.state === "active" && o.present && o.tier !== "cold").length;
  if (!others) return "";
  return h("button", { class: "ghost", title: t("tier.coldHint"), onclick: () => {
    if (!confirm(t("tier.confirmCold", { n: p.index }))) return;
    act(() => adm("POST", "/pools/" + p.index + "/tier?tier=cold"), t("tier.toColdDone"));
  } }, t("tier.toCold"));
}

// relayoutPanel shows the data that one machine stopping makes unreadable
// and lays the pools out again over every machine (`pinion cluster
// relayout`), with what each machine writes; with two machines it offers a
// witness.
async function relayoutPanel(main, cl) {
  const panel = h("section", { class: "panel" });
  main.append(panel);
  const rate = h("input", { type: "number", min: "0", step: "10", placeholder: t("rl.noLimit"), class: "num-input" });
  const clean = h("input", { type: "checkbox" });
  let rateTouched = false;
  let wasRunning = false;
  rate.addEventListener("input", () => { rateTouched = true; });
  async function draw() {
    let st;
    try { st = await adm("GET", "/cluster/relayout"); } catch (e) { panel.remove(); return; }
    const p = st.plan || {};
    const r = st.relayout;
    const running = r && ["clean", "add", "drain"].includes(r.phase);
    // Once it ends, the pools and drives above changed too: draw the page
    // again.
    if (wasRunning && !running) { render(); return; }
    wasRunning = running;
    const nodes = p.nodes || [];
    // A pool on one machine is exposed even while it is empty: new data goes
    // to it too.
    const exposed = p.atRisk > 0 || (p.exposed || []).length > 0;
    const head = [h("h2", {}, t("rl.title"), " ", exposed ? h("span", { class: "badge warn" }, t("rl.atRiskBadge")) : h("span", { class: "badge on" }, t("rl.safeBadge")))];
    const parts = [];
    if (running) {
      parts.push(h("p", {}, h("strong", {}, t("rl.phase." + r.phase)), " ", t("rl.progress", { moved: (r.moved || 0).toLocaleString(), size: fmtSize(r.movedBytes || 0) })),
        r.rate ? h("p", { class: "muted" }, t("rl.rateNow", { rate: fmtSize(r.rate) })) : "",
        r.error ? h("p", { class: "error small" }, t("rl.retrying"), " ", r.error) : "");
      if (!rateTouched) rate.value = r.rate ? String(Math.round(r.rate / 1048576)) : "";
      parts.push(h("div", { class: "row" }, field(t("rl.rate"), rate),
        h("button", { class: "ghost", onclick: async () => {
          try { await adm("PATCH", "/cluster/relayout", { rate: Math.round((parseFloat(rate.value) || 0) * 1048576) }); rateTouched = false; toast(t("rl.rateSet")); draw(); } catch (e) { showErr(e); }
        } }, t("rl.setRate")),
        h("button", { class: "ghost danger", onclick: async () => {
          if (!confirm(t("rl.confirmStop"))) return;
          try { await adm("DELETE", "/cluster/relayout"); toast(t("rl.stopped")); draw(); } catch (e) { showErr(e); }
        } }, t("rl.stop"))));
      setTimeout(() => { if (panel.isConnected) draw(); }, 2000);
    } else {
      if (r && r.phase === "done") parts.push(h("p", { class: "muted" }, t("rl.lastDone", { pool: r.pool })));
      parts.push(h("p", { class: exposed ? "warn" : "muted" }, p.atRisk > 0 ? t("rl.atRisk", { size: fmtSize(p.atRisk) })
        : exposed ? t("rl.exposed", { pools: p.exposed.map((i) => "#" + i).join(", ") }) : t("rl.safe")));
      if (exposed && nodes.length > 1) {
        parts.push(h("p", { class: "muted" }, t("rl.desc")),
          h("p", {}, t("rl.shape", { drives: p.drives, nodes: nodes.length, sets: p.sets, size: p.setSize, parity: p.parity, eff: Math.round((p.efficiency || 0) * 100) })),
          h("p", { class: p.survives === "service" ? "muted" : "warn" }, t("rl.survives." + p.survives)),
          h("p", { class: "muted" }, t("rl.space", { data: fmtSize(p.bytes || 0), used: fmtSize(p.used || 0), need: fmtSize(p.need || 0) })),
          h("table", { class: "small" }, h("thead", {}, h("tr", {}, h("th", {}, t("cl.node")), h("th", { class: "num" }, t("rl.drives")), h("th", { class: "num" }, t("rl.free")),
            h("th", { class: "num" }, t("rl.need")), h("th", { class: "num" }, t("rl.writes")))),
            h("tbody", {}, nodes.map((n) => h("tr", {}, h("td", { class: "mono" }, n.url), h("td", { class: "num" }, String(n.drives)), h("td", { class: "num" }, fmtSize(n.free || 0)),
              h("td", { class: "num" }, fmtSize(n.need || 0)), h("td", { class: "num" }, fmtSize(n.writes || 0), h("div", { class: "hint" }, t("rl.perDrive", { size: fmtSize(n.drives ? n.writes / n.drives : 0) }))))))),
          h("p", { class: "hint" }, t("rl.ssd")));
        if ((p.problems || []).length) {
          parts.push(h("ul", { class: "error" }, p.problems.map((x) => h("li", {}, x))));
        } else {
          parts.push(h("div", { class: "row" }, field(t("rl.rate"), rate, t("rl.rateHint")),
            h("label", { class: "check" }, clean, h("span", {}, t("rl.cleanTrash"))),
            h("button", { onclick: async () => {
              if (!confirm(t("rl.confirmStart"))) return;
              try {
                await adm("POST", "/cluster/relayout", { rate: Math.round((parseFloat(rate.value) || 0) * 1048576), cleanTrash: clean.checked });
                toast(t("rl.started")); draw();
              } catch (e) { showErr(e); }
            } }, t("rl.start"))));
        }
      }
      if (p.survives === "data" && !p.witnesses && nodes.length === 2) {
        parts.push(h("p", { class: "hint" }, t("rl.witnessHint")),
          h("div", { class: "row" }, h("button", { class: "ghost", onclick: async () => {
            try { await adm("POST", "/cluster/add", { witness: true }); toast(t("rl.witnessOpened")); render(); } catch (e) { showErr(e); }
          } }, t("rl.addWitness"))));
      }
    }
    panel.replaceChildren(...head, ...parts);
  }
  await draw();
}

// newPoolShape is the layout of a new pool of n nodes with d drives each, as
// the server forms it: the drives interleaved over the nodes, sets of the
// largest size from 16 to 2 that divides them, the default parity.
function newPoolShape(n, d) {
  const total = n * d;
  let size = 0;
  for (let s = 16; s >= 2; s--) if (s <= total && total % s === 0) { size = s; break; }
  if (!size) return null;
  const parity = size <= 3 ? 1 : size <= 5 ? 2 : size <= 7 ? 3 : 4;
  // Drive i of the list is drive floor(i/n) of node i%n.
  let worst = 0;
  for (let set = 0; set < total / size; set++) {
    const per = new Array(n).fill(0);
    for (let i = set * size; i < (set + 1) * size; i++) per[i % n]++;
    worst = Math.max(worst, ...per);
  }
  // Writes need k drives of a set, or k+1 when data and parity are equal
  // (two halves could otherwise both write).
  const k = size - parity;
  const writeQuorum = k === parity ? k + 1 : k;
  return { total, size, sets: total / size, parity, nodeSafe: worst <= parity, writeSafe: size - worst >= writeQuorum };
}

// growPanel adds nodes to the deployment: new machines join with one
// command and become a new pool (deployments created with `pinion cluster
// init`); other deployments get the commands to run.
async function growPanel(main, cl, srv) {
  const docs = h("a", { href: "https://paps-jp.github.io/pinion/" + (lang === "ja" ? "ja/" : "") + "distributed/", target: "_blank", rel: "noopener" }, t("cl.docs"));
  const panel = h("section", { class: "panel" });
  main.append(panel);
  if (!cl) {
    // A server that runs alone: with two drives or more it becomes node 1 of
    // a cluster (`pinion cluster init --advertise URL DIR...`).
    const drives = srv.drives || [];
    if (drives.length < 2) {
      panel.append(h("h2", {}, t("conv.title")), h("p", { class: "muted" }, t("conv.oneDrive")), h("p", { class: "hint" }, t("cl.growDocs"), " ", docs));
      return;
    }
    // Opened on the server itself (localhost), the browser's host name means
    // nothing to the other machines: suggest the server's own name.
    const loopback = /^(localhost|127\.|\[::1\]$|::1$)/.test(location.hostname);
    const name = loopback && srv.hostname ? srv.hostname : location.hostname;
    const host = h("input", { type: "text", class: "mono", value: "https://" + name + ":9000", "aria-label": t("conv.host") });
    const cmd = h("code", { class: "mono break cmd small" });
    const copy = h("span");
    const quote = (p) => /[\s"'$`\\]/.test(p) && !/^[A-Za-z]:\\/.test(p) ? "'" + p.replace(/'/g, "'\\''") + "'" : p;
    const update = () => {
      const line = "pinion cluster init --advertise " + host.value.trim() + " " + drives.map(quote).join(" ");
      cmd.textContent = line;
      copy.replaceChildren(copyBtn(line));
    };
    host.addEventListener("input", update);
    update();
    panel.append(h("h2", {}, t("conv.title")), h("p", { class: "muted" }, t("conv.desc")),
      field(t("conv.host"), host, (srv.addresses || []).length ? t("conv.addresses", { list: srv.addresses.join(", ") }) : ""),
      h("ol", {},
        h("li", {}, t("conv.step1"), h("div", { class: "row" }, cmd, copy)),
        h("li", {}, t("conv.step2")),
        h("li", {}, t("conv.step3"))),
      h("p", { class: "notice" }, t("conv.https")),
      h("p", { class: "hint" }, t("cl.growPool"), " ", h("span", { class: "mono small" }, "pinion server /data{1...4} /data{5...8}")),
      h("p", { class: "hint" }, t("cl.growDocs"), " ", docs));
    return;
  }
  let first = true;
  async function draw() {
    let st;
    try { st = await adm("GET", "/cluster/add"); } catch (e) { panel.replaceChildren(h("h2", {}, t("add.title")), h("p", { class: "error" }, e.message)); return; }
    if (!st.joinable) {
      panel.replaceChildren(h("h2", {}, t("add.title")), h("p", { class: "muted" }, t("add.static")),
        h("ol", {}, h("li", {}, t("add.static1"), h("div", { class: "mono small" }, "pinion server http://node{1...4}:9000/data{1...4} http://node{5...8}:9000/data{1...4}")),
          h("li", {}, t("add.static2"), h("div", { class: "mono small" }, "pinion admin pool add ALIAS http://node{5...8}:9000/data{1...4}"))),
        h("p", { class: "hint" }, t("cl.growDocs"), " ", docs));
      return;
    }
    const r = st.request;
    if (!r) {
      if (!first) { toast(t("add.done")); render(); return; }
      const avg = (() => {
        const ds = (srv.driveStatus || []).filter((d) => d.online && d.total);
        return ds.length ? ds.reduce((a, d) => a + d.total, 0) / ds.length : 0;
      })();
      const nodes = numInput(Math.max(2, (cl.nodes || []).length), 1, 64);
      const drives = h("input", { type: "text", autocomplete: "off", spellcheck: "false", value: (st.drives || []).join(" "), class: "mono" });
      const preview = h("div", { class: "shape-preview" });
      const update = () => {
        const n = parseInt(nodes.value, 10) || 0;
        const d = drives.value.trim().split(/[\s,]+/).filter(Boolean).length;
        const s = n > 0 && d > 0 ? newPoolShape(n, d) : null;
        if (!s) { preview.replaceChildren(h("p", { class: "error" }, t("add.badShape", { n: n * d }))); return; }
        const cap = avg ? " " + t("add.capacity", { size: fmtSize(avg * s.total * (s.size - s.parity) / s.size) }) : "";
        preview.replaceChildren(
          h("p", {}, t("add.shape", { n, d, total: s.total, sets: s.sets, size: s.size, p: s.parity }) + cap),
          h("p", { class: s.nodeSafe && n > 1 ? "muted" : "warn" }, n === 1 ? t("add.oneNode") : s.nodeSafe && s.writeSafe ? t("add.nodeSafe", { p: s.parity }) : s.nodeSafe ? t("add.nodeReadSafe") : t("add.nodeUnsafe")));
      };
      nodes.addEventListener("input", update);
      drives.addEventListener("input", update);
      update();
      panel.replaceChildren(h("h2", {}, t("add.title")), h("p", { class: "muted" }, t("add.desc")),
        h("div", { class: "stack" }, field(t("add.nodes"), nodes, t("add.nodesHint")), field(t("add.drives"), drives, t("add.drivesHint")), preview,
          h("div", { class: "row" }, h("button", { onclick: async () => {
            const list = drives.value.trim().split(/[\s,]+/).filter(Boolean);
            try { await adm("POST", "/cluster/add", { nodes: parseInt(nodes.value, 10) || 0, drives: list }); first = false; draw(); } catch (e) { showErr(e); }
          } }, t("add.start")))),
        h("p", { class: "hint" }, t("cl.growDocs"), " ", docs));
      return;
    }
    first = false;
    if (r.witness) {
      panel.replaceChildren(h("h2", {}, t("wit.title"), " ", h("span", { class: "badge warn" }, t("wit.waiting"))),
        h("p", { class: "muted" }, t("wit.desc")),
        h("ol", { class: "steps" },
          h("li", {}, t("wit.step1"), h("div", { class: "row" }, h("code", { class: "mono break cmd" }, r.command), copyBtn(r.command)),
            h("details", {}, h("summary", {}, t("add.docker")), h("div", { class: "row" }, h("code", { class: "mono break cmd small" }, r.docker), copyBtn(r.docker)))),
          h("li", {}, t("wit.step2"))),
        h("p", { class: "warn" }, t("add.secret")),
        h("div", { class: "row" }, h("button", { class: "ghost danger", onclick: async () => {
          try { await adm("DELETE", "/cluster/add"); toast(t("add.canceled")); first = true; draw(); } catch (e) { showErr(e); }
        } }, t("add.cancel"))));
      setTimeout(() => { if (panel.isConnected) draw(); }, 3000);
      return;
    }
    const joined = r.joined || [];
    panel.replaceChildren(h("h2", {}, t("add.title"), " ", h("span", { class: "badge warn" }, t("add.waiting", { j: joined.length, n: r.nodes }))),
      h("p", { class: "muted" }, t("add.openDesc", { n: r.nodes, d: (r.drives || []).length })),
      h("ol", { class: "steps" },
        h("li", {}, t("add.step1"), h("div", { class: "row" }, h("code", { class: "mono break cmd" }, r.command), copyBtn(r.command)),
          h("details", {}, h("summary", {}, t("add.docker")), h("div", { class: "row" }, h("code", { class: "mono break cmd small" }, r.docker), copyBtn(r.docker))),
          h("p", { class: "hint" }, t("add.drivesNote", { drives: (r.drives || []).join(" ") }))),
        h("li", {}, t("add.step2"))),
      joined.length ? h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("cl.node")), h("th", {}, t("add.drivesCol")), h("th", {}, t("col.status")))),
        h("tbody", {}, joined.map((j) => h("tr", {}, h("td", { class: "mono" }, j.node), h("td", { class: "num" }, String((j.drives || []).length)),
          h("td", {}, j.online ? h("span", { class: "badge on" }, t("add.running")) : h("span", { class: "badge warn" }, t("add.notAnswering"))))))) : "",
      r.lastError ? h("p", { class: "error" }, t("add.notYet"), " ", r.lastError) : "",
      h("p", { class: "warn" }, t("add.secret")),
      h("div", { class: "row" }, h("button", { class: "ghost danger", onclick: async () => {
        if (!confirm(t("add.confirmCancel"))) return;
        try { await adm("DELETE", "/cluster/add"); toast(t("add.canceled")); first = true; draw(); } catch (e) { showErr(e); }
      } }, t("add.cancel"))));
    setTimeout(() => { if (panel.isConnected) draw(); }, 3000);
  }
  await draw();
}

// replicationTargets lists the replication destinations (absent when
// replication is not enabled on the server).
async function replicationTargets(main) {
  let st;
  try { st = await adm("GET", "/replication/targets"); } catch (e) { return; }
  const targets = st.targets || [];
  const editor = () => {
    const id = h("input", { type: "text", required: true, pattern: "[a-z0-9][a-z0-9\\-]{0,62}", autocomplete: "off", placeholder: "dr-site" });
    const endpoint = h("input", { type: "text", required: true, autocomplete: "off", placeholder: "https://s3.example.com:9000" });
    const bucket = h("input", { type: "text", required: true, autocomplete: "off" });
    const region = h("input", { type: "text", autocomplete: "off", placeholder: "us-east-1" });
    const ak = h("input", { type: "text", required: true, autocomplete: "off", spellcheck: "false" });
    const sk = h("input", { type: "password", required: true, autocomplete: "new-password" });
    const insecure = h("input", { type: "checkbox" });
    const ca = h("textarea", { class: "mono code", rows: "4", spellcheck: "false", placeholder: "-----BEGIN CERTIFICATE-----" });
    modal(t("rep.add"), [field(t("rep.id"), id, t("rep.idHint")), field(t("rep.endpoint"), endpoint), field(t("rep.bucket"), bucket, t("rep.bucketHint")),
      field(t("rep.region"), region), field(t("login.ak"), ak), field(t("login.sk"), sk, t("rep.keyHint")),
      field(t("rep.ca"), ca, t("rep.caHint")), h("label", { class: "check" }, insecure, h("span", {}, t("rep.insecure")))],
    t("create.submit"), async () => {
      await adm("POST", "/replication/targets", { id: id.value.trim(), endpoint: endpoint.value.trim(), bucket: bucket.value.trim(), region: region.value.trim(),
        accessKey: ak.value.trim(), secretKey: sk.value, insecure: insecure.checked, ca: ca.value.trim() });
      toast(t("saved")); render();
    }, { wide: true });
  };
  const lag = (s) => s >= 3600 ? Math.round(s / 360) / 10 + " h" : s >= 60 ? Math.round(s / 60) + " min" : Math.round(s) + " s";
  main.append(h("section", { class: "panel" }, h("h2", {}, t("rep.title")), h("p", { class: "muted" }, t("rep.desc")),
    h("p", {}, h("a", { class: "name", href: "#/topology" }, icon("topology"), t("topo.fromProtection"))),
    targets.length ? h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("rep.id")), h("th", {}, t("rep.dest")), h("th", { class: "num" }, t("rep.queued")),
      h("th", { class: "num hide-sm" }, t("rep.completed")), h("th", { class: "num hide-sm" }, t("rep.failed")), h("th", { class: "num" }, t("rep.lag")), h("th", {}))),
    h("tbody", {}, targets.map((x) => h("tr", {},
      h("td", { class: "mono" }, x.id, x.link ? h("div", {}, h("span", { class: "badge" }, t("pair.badge", { name: x.peer || "" }))) : ""),
      h("td", {}, h("div", { class: "mono break" }, x.endpoint + "/" + x.bucket), x.lastError ? h("div", { class: "error small" }, x.lastError) : ""),
      h("td", { class: "num" }, String(x.queued || 0)), h("td", { class: "num hide-sm" }, String(x.completed || 0)),
      h("td", { class: "num hide-sm" }, String(x.failed || 0)), h("td", { class: "num" }, x.queued ? lag(x.oldestSeconds || 0) : "—"),
      h("td", { class: "num" }, h("button", { class: "danger", onclick: () => confirm(t("rep.confirmDelete", { name: x.id })) &&
        act(() => adm("DELETE", "/replication/targets/" + enc(x.id)), t("objects.deleted")) }, t("delete"))))))) : h("p", { class: "muted" }, t("rep.none")),
    (st.resyncs || []).length ? h("ul", { class: "small" }, st.resyncs.map((r) => h("li", {}, t("rep.resyncLine", { b: r.bucket, s: I18N.en["rep.state." + r.state] ? t("rep.state." + r.state) : r.state, n: r.scanned || 0, q: r.queued || 0 })))) : "",
    h("div", { class: "row" }, btn("plus", t("rep.add"), { class: "ghost", onclick: editor }))));
}

// pairErr turns an error of the backup setup into words (the server's codes).
function pairErr(e) {
  if (!e || !e.code || !I18N.en["pair.err." + e.code]) return e;
  const msg = e.code === "Refused" ? t("pair.err.Refused") + e.message : t("pair.err." + e.code);
  return new Error(msg);
}

// pairWhy explains the last error of a bucket that is not sent.
function pairWhy(msg) {
  if (!msg) return "";
  if (/AccessDenied|InvalidAccessKeyId|SignatureDoesNotMatch|\b403\b/.test(msg)) return t("pair.why.denied");
  if (/certificate/i.test(msg)) return t("pair.why.cert");
  if (/NoSuchBucket/.test(msg)) return t("pair.why.bucket");
  if (/refused|no such host|timeout|timed out|unreachable|EOF|reset by peer|no route/i.test(msg)) return t("pair.why.unreachable");
  return msg;
}

// pairState describes a bucket of a backup link.
function pairState(b) {
  const badge = { ok: "on", copying: "", sending: "", waiting: "", failing: "danger" }[b.state];
  let label = t("pair.state." + b.state, { n: (b.resync && b.resync.scanned) || 0, q: b.queued || 0 });
  if (!I18N.en["pair.state." + b.state]) label = b.state;
  const why = b.state === "failing" ? pairWhy(b.lastError) : b.state === "waiting" ? pairWhy(b.pending) : "";
  return [h("span", { class: "badge " + (badge || ""), title: b.lastError || b.pending || "" }, label),
    why ? h("div", { class: "error small" }, why) : "",
    b.completed ? h("div", { class: "muted small" }, t("pair.sent", { n: b.completed })) : ""];
}

// backupLinks shows the backups between Pinion servers set up by code: the
// servers this one sends to and the ones that send here.
async function backupLinks(main) {
  let send, recv;
  try { [send, recv] = await Promise.all([adm("GET", "/backup/links"), adm("GET", "/backup/receive")]); } catch (e) { return; }
  const panel = h("section", { class: "panel" });
  main.append(panel);
  const receivingBuckets = (r) => new Set((r.links || []).flatMap((l) => (l.buckets || []).map((b) => b.bucket)));
  const draw = () => {
    const out = [h("h2", {}, t("pair.title")), h("p", { class: "muted" }, t("pair.desc")),
      h("div", { class: "row" }, btn("plus", t("pair.setup"), { onclick: () => pairWizard(receivingBuckets(recv)) }),
        btn("download", t("pair.receive"), { class: "ghost", onclick: () => receiveDialog() }))];
    for (const l of send.links || []) {
      out.push(h("h3", {}, t("pair.sendingTo", { name: l.peer })),
        h("p", { class: "muted small" }, h("span", { class: "mono" }, l.endpoint),
          l.pinned ? " · 🔒" : "", l.deletes ? " · " + t("pair.deletesOn") : ""),
        h("table", {}, h("tbody", {}, (l.buckets || []).map((b) => h("tr", {},
          h("td", { class: "mono" }, b.source + (b.bucket ? " → " + b.bucket : "")),
          h("td", {}, pairState(b)))))),
        h("div", { class: "row" },
          h("button", { class: "ghost", onclick: () => addPairBuckets(l, receivingBuckets(recv)) }, t("pair.addBuckets")),
          h("button", { class: "danger", onclick: () => confirm(t("pair.confirmStop", { name: l.peer })) &&
            act(() => adm("DELETE", "/backup/links/" + enc(l.id))) }, t("pair.stop"))));
    }
    for (const l of recv.links || []) {
      const stopped = l.stopped === "here" ? t("pair.stoppedHere") : l.stopped === "sender" ? t("pair.stoppedSender") : "";
      out.push(h("h3", {}, t("pair.receivingFrom", { name: l.source }), stopped ? " " : "", stopped ? h("span", { class: "badge" }, stopped) : ""),
        h("p", { class: "muted small" }, l.from ? h("span", { class: "mono" }, l.from) : "", l.from ? " · " : "",
          l.lastReceived ? t("pair.last", { t: fmtDate(l.lastReceived) }) : t("pair.lastNone")),
        h("ul", { class: "small" }, (l.buckets || []).map((b) => h("li", { class: "mono" }, b.source + " → ", h("a", { href: "#/buckets/" + enc(b.bucket) }, b.bucket)))),
        h("div", { class: "row" }, l.stopped
          ? h("button", { class: "ghost", onclick: () => act(() => adm("DELETE", "/backup/receive/" + enc(l.id) + "?forget=1")) }, t("pair.forget"))
          : h("button", { class: "danger", onclick: () => confirm(t("pair.confirmStopReceiving", { name: l.source })) &&
            act(() => adm("DELETE", "/backup/receive/" + enc(l.id))) }, t("pair.stopReceiving"))));
    }
    if (!(send.links || []).length && !(recv.links || []).length) out.push(h("p", { class: "muted" }, t("pair.none")));
    panel.replaceChildren(...out);
  };
  draw();
  const refresh = async () => {
    if (!panel.isConnected) return;
    if (!document.querySelector("dialog[open]")) {
      try { [send, recv] = await Promise.all([adm("GET", "/backup/links"), adm("GET", "/backup/receive")]); draw(); } catch (e) { /* keep the last state */ }
    }
    setTimeout(refresh, 5000);
  };
  setTimeout(refresh, 5000);
}

// receiveDialog shows a receiving code until a server uses it.
async function receiveDialog() {
  let before, v;
  try {
    before = await adm("GET", "/backup/receive");
    v = await adm("POST", "/backup/receive/code");
  } catch (e) { showErr(e); return; }
  const known = new Set((before.links || []).map((l) => l.id));
  const host = location.hostname;
  const loopback = !host || host === "localhost" || host === "127.0.0.1" || host === "::1" || host === "[::1]";
  const addr = loopback ? ((v.urls || [])[0] || "") : v.scheme + "://" + (host.includes(":") && !host.startsWith("[") ? "[" + host + "]" : host) + ":" + v.port;
  const line = (addr ? addr + " " : "") + v.code;
  const left = h("span");
  const status = h("p", { class: "notice" }, t("pair.waiting"));
  const copy = h("button", { type: "button", onclick: async () => {
    try { await navigator.clipboard.writeText(line); toast(t("iam.copied")); } catch (e) { toast(t("iam.copyFailed"), true); }
  } }, t("pair.copyAll"));
  const row = (k, val) => h("tr", {}, h("th", {}, k), h("td", { class: "mono break" }, val));
  const others = (v.urls || []).filter((u) => u !== addr);
  const dlg = modal(t("pair.receiveTitle"), [h("p", {}, t("pair.receiveDesc")),
    h("table", { class: "kv" }, h("tbody", {}, row(t("pair.code"), h("strong", { class: "pair-code" }, v.code)), addr ? row(t("pair.address"), addr) : "")),
    h("p", { class: "hint" }, left), h("div", { class: "row" }, copy),
    others.length ? h("details", {}, h("summary", {}, t("pair.otherAddr")), h("ul", { class: "small" }, others.map((u) => h("li", { class: "mono" }, u)))) : "",
    status]);
  let done = false;
  const expires = new Date(v.expires).getTime();
  const tick = () => {
    const s = Math.max(0, Math.round((expires - Date.now()) / 1000));
    left.textContent = t("pair.once", { t: Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0") });
  };
  tick();
  const timer = setInterval(tick, 1000);
  const poll = async () => {
    if (done || !dlg.isConnected) return;
    try {
      const r = await adm("GET", "/backup/receive");
      const l = (r.links || []).find((x) => !known.has(x.id));
      if (l) {
        done = true;
        clearInterval(timer);
        left.textContent = "";
        status.textContent = t("pair.started", { name: l.source });
        status.className = "notice ok";
        return;
      }
      if (!r.code) {
        done = true;
        clearInterval(timer);
        left.textContent = "";
        status.textContent = t("pair.expired");
        status.className = "error";
        return;
      }
    } catch (e) { /* try again */ }
    setTimeout(poll, 3000);
  };
  setTimeout(poll, 3000);
  dlg.addEventListener("close", () => {
    clearInterval(timer);
    if (!done) adm("DELETE", "/backup/receive/code").catch(() => {});
    render();
  });
}

// pairWizard sets up backups to the server that shows a receiving code.
function pairWizard(receiving) {
  const code = h("input", { type: "text", required: true, autocomplete: "off", spellcheck: "false", class: "mono", placeholder: "K7QM-2XRD-9FPA-HT3W" });
  const address = h("input", { type: "text", autocomplete: "off", spellcheck: "false", placeholder: "http://192.168.1.20:9000" });
  const addrField = field(t("pair.address"), address, t("pair.addressHint"));
  addrField.hidden = true;
  const body = h("div", {}, h("p", {}, t("pair.setupDesc")), field(t("pair.code"), code, t("pair.codeHint")), addrField);
  let peer, list, future, deletes;
  const dlg = modal(t("pair.setup"), body, t("pair.next"), async () => {
    if (!peer) {
      try {
        peer = await adm("POST", "/backup/links/hello", { code: code.value, address: address.value.trim() || undefined });
      } catch (e) {
        if (e.code === "NotFound") addrField.hidden = false;
        throw pairErr(e);
      }
      const names = (peer.buckets || []).filter((b) => !receiving.has(b));
      list = checklist(names, names, t("pair.buckets"));
      future = h("input", { type: "checkbox", checked: true });
      deletes = h("input", { type: "checkbox" });
      body.replaceChildren(
        h("p", {}, h("strong", {}, t("pair.dest", { name: peer.name })), " ", h("span", { class: "muted mono" }, peer.url + " · " + peer.version)),
        peer.pinned ? h("p", { class: "hint" }, t("pair.pinned")) : !peer.secure ? h("p", { class: "hint" }, t("pair.plain")) : "",
        field(t("pair.buckets"), list),
        h("label", { class: "check" }, future, h("span", {}, t("pair.future"))),
        h("label", { class: "check" }, deletes, h("span", {}, t("pair.deletes"))),
        h("p", { class: "hint" }, t("pair.deletesHint")),
        h("p", { class: "notice" }, t("pair.versioning")));
      dlg.querySelector("button[type=submit]").textContent = t("pair.start");
      return false;
    }
    const chosen = list.values();
    if (!chosen.length) throw new Error(t("pair.noneChosen"));
    try {
      await adm("POST", "/backup/links", { code: code.value, address: peer.url, buckets: chosen, future: future.checked, deletes: deletes.checked });
    } catch (e) { throw pairErr(e); }
    toast(t("pair.startedSend", { name: peer.name }));
    render();
  }, { wide: true });
}

// addPairBuckets sends more buckets over a link.
async function addPairBuckets(l, receiving) {
  let data;
  try { data = await api("GET", "/buckets"); } catch (e) { showErr(e); return; }
  const have = new Set((l.buckets || []).map((b) => b.source));
  const names = data.buckets.map((b) => b.name).filter((n) => !have.has(n) && !receiving.has(n));
  if (!names.length) { toast(t("pair.noMore")); return; }
  const list = checklist(names, [], t("pair.buckets"));
  modal(t("pair.addBuckets"), [h("p", {}, t("pair.sendingTo", { name: l.peer })), list], t("pair.start"), async () => {
    const chosen = list.values();
    if (!chosen.length) throw new Error(t("pair.noneChosen"));
    try { await adm("POST", "/backup/links/" + enc(l.id) + "/buckets", { buckets: chosen }); } catch (e) { throw pairErr(e); }
    toast(t("saved"));
    render();
  });
}

// backupPanel downloads and restores the encrypted configuration backup
// (IAM and the settings of every bucket).
function backupPanel() {
  const pass = h("input", { type: "password", minlength: "12", autocomplete: "new-password", "aria-label": t("bak.pass"), placeholder: t("bak.pass") });
  const rpass = h("input", { type: "password", minlength: "12", autocomplete: "off", "aria-label": t("bak.pass"), placeholder: t("bak.pass") });
  const file = h("input", { type: "file", accept: ".json,application/json" });
  const send = async (method, body) => {
    const resp = await fetch("api/admin/config/" + (method === "GET" ? "backup" : "restore"), { method, body, credentials: "same-origin",
      headers: { "X-Pinion-Console": "1", "X-Pinion-Passphrase": method === "GET" ? pass.value : rpass.value } });
    if (!resp.ok) throw new APIError(resp.status, await resp.json().catch(() => ({})));
    return resp;
  };
  return h("section", { class: "panel" }, h("h2", {}, t("bak.title")), h("p", { class: "muted" }, t("bak.desc")),
    h("form", { class: "row", onsubmit: async (ev) => {
      ev.preventDefault();
      if (pass.value.length < 12) { toast(t("bak.short"), true); return; }
      try {
        const blob = await (await send("GET")).blob();
        const a = h("a", { href: URL.createObjectURL(blob), download: "pinion-config-backup-" + new Date().toISOString().slice(0, 10) + ".json" });
        document.body.append(a); a.click(); a.remove();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
        pass.value = "";
        toast(t("bak.downloaded"));
      } catch (e) { showErr(e); }
    } }, pass, btn("download", t("bak.download"), { type: "submit" })),
    h("p", { class: "hint" }, t("bak.passHint")),
    h("h2", { class: "sub2" }, t("bak.restore")), h("p", { class: "muted" }, t("bak.restoreDesc")),
    h("form", { class: "row", onsubmit: async (ev) => {
      ev.preventDefault();
      if (!file.files.length) { toast(t("bak.noFile"), true); return; }
      if (!confirm(t("bak.confirm"))) return;
      try {
        const r = await (await send("POST", file.files[0])).json();
        rpass.value = "";
        toast(t("bak.restored", { b: r.buckets || 0, u: r.users || 0 }));
        render();
      } catch (e) { showErr(e); }
    } }, file, rpass, btn("upload", t("bak.restoreBtn"), { type: "submit", class: "ghost" })));
}

// ---------------------------------------------------------------- topology

// The Topology page: this server and the servers it replicates with, in a
// diagram and a list, from one call (GET /topology). What only the other
// server knows (its version, its free space, the settings of its buckets) is
// shown as not available: no other server is asked yet.

const TOPO_MAX = 8; // servers drawn on each side of the diagram
const TOPO_BADGE = { ok: "on", degraded: "warn", down: "danger", warn: "warn", fail: "danger" };
// The server whose details are open ("self" or the id of a peer).
let topoSelected = "self";

// One icon for each kind, used in the diagram, the list and the details.
function topoKindIcon(kind) { return kind === "pinion" ? "server" : "cloud"; }

// topoDur writes a number of seconds as a length of time.
function topoDur(sec) {
  sec = Math.max(0, Math.round(sec || 0));
  if (sec < 60) return t("topo.dur.s", { n: sec });
  if (sec < 3600) return t("topo.dur.m", { n: Math.floor(sec / 60) });
  const d = Math.floor(sec / 86400), hr = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60);
  if (sec < 86400) return m ? t("topo.dur.hm", { h: hr, m }) : t("topo.dur.h", { h: hr });
  return hr ? t("topo.dur.dh", { d, h: hr }) : t("topo.dur.d", { d });
}

// topoStateText names a state and, when there is one, its reason.
function topoStateText(state, reason, lag) {
  const base = t("topo.state." + state);
  const k = "topo.reason." + reason;
  if (!reason || !I18N.en[k]) return base;
  return base + t("topo.sep") + t(k) + (reason === "lag" && lag ? " " + topoDur(lag) : "");
}

// topoPeerText is the state of a peer with the reason of the flow that
// gives it.
function topoPeerText(p) {
  const f = (p.flows || []).find((x) => x.state === p.state) || {};
  return topoStateText(p.state, f.reason, f.lagSeconds);
}

function topoCap(s) { return s.charAt(0).toUpperCase() + s.slice(1); }
function topoNA() { return h("span", { class: "topo-na", title: t("topo.naHint") }, t("topo.na")); }
function topoBadge(state, text) { return h("span", { class: "badge " + (TOPO_BADGE[state] || "") }, text); }
// topoTerm is a technical term with its explanation (one sentence).
function topoTerm(key) { return h("span", { class: "term", title: t("topo.tip." + key) }, t("topo.term." + key)); }
function topoNum(v) { return v === undefined || v === null ? "—" : Number(v).toLocaleString(); }
function topoKV(rows) { return h("table", { class: "kv" }, h("tbody", {}, rows.map(([k, v]) => h("tr", {}, h("th", {}, k), h("td", {}, v))))); }
function topoSection(ico, title, ...body) { return h("section", { class: "topo-sec" }, h("h3", {}, icon(ico), title), body.flat()); }
function topoStat(label, value, note) {
  return h("div", { class: "stat" }, h("div", { class: "k" }, label), h("div", { class: "v" }, value), note ? h("div", { class: "muted small" }, note) : "");
}
function topoRoles(p) { return (p.roles || []).map((r) => h("span", { class: "badge" }, t("topo.role." + r))); }

// topoSummary is the row at the top: replication, how long old versions
// are kept, and Object Lock.
function topoSummary(tp) {
  const check = (id) => (tp.checks || []).find((c) => c.id === id) || { state: "unknown" };
  const cell = (ico, label, state, value, note) => h("div", { class: "stat st-" + state },
    h("div", { class: "k" }, icon(ico), label), h("div", { class: "v" }, value), note ? h("div", { class: "muted small" }, note) : "");
  const lag = check("lag"), ver = check("versions"), bs = tp.self.buckets || [];

  let rs = "degraded", rv = t("topo.sum.none");
  if (lag.state === "ok") { rs = "ok"; rv = lag.lagSeconds >= 60 ? t("topo.sum.okLag", { lag: topoDur(lag.lagSeconds) }) : t("topo.state.ok"); }
  else if (lag.state === "fail") { rs = "down"; rv = t("topo.state.down"); }
  else if (lag.state === "warn") rv = lag.reason === "lag" ? t("topo.sum.lag", { lag: topoDur(lag.lagSeconds) }) : topoCap(t("topo.reason." + lag.reason));

  let vs = "degraded", vv;
  if (ver.state === "unknown") { vs = "unknown"; vv = t("topo.sum.noBuckets"); }
  else if (ver.state === "fail") vv = t("topo.sum.offBuckets", { k: ver.count || 0 });
  else { if (ver.state === "ok") vs = "ok"; vv = ver.days ? t("days", { n: ver.days }) : t("topo.sum.unlimited"); }

  const locked = bs.filter((b) => b.objectLock && b.objectLock.days > 0);
  let ls = "degraded", lv = t("topo.sum.none"), ln = t("topo.sum.scope");
  if (!bs.length) { ls = "unknown"; lv = t("topo.sum.noBuckets"); }
  else if (locked.length) {
    lv = t("days", { n: Math.min(...locked.map((b) => b.objectLock.days)) });
    if (locked.length === bs.length) ls = "ok"; else ln = t("topo.sum.someBuckets", { k: locked.length, n: bs.length });
  }
  return h("div", { class: "stats topo-sum" },
    cell("refresh", t("topo.sum.replication"), rs, rv, t("topo.sum.sending")),
    cell("history", t("topo.sum.retention"), vs, vv, t("topo.sum.scope")),
    cell("lock", "Object Lock", ls, lv, ln));
}

// topoSendTable lists flows this server sends. rows: [{p, f}].
function topoSendTable(rows, withPeer) {
  const has = (f) => f.queued !== undefined;
  const resync = (f) => {
    const r = f.resync;
    if (!r) return "—";
    return [t("topo.resync.line", { s: I18N.en["rep.state." + r.state] ? t("rep.state." + r.state) : r.state, n: topoNum(r.scanned || 0), q: topoNum(r.queued || 0) }),
      r.state === "running" ? h("div", {}, h("button", { class: "danger", onclick: () => confirm(t("topo.resync.confirmStop", { b: f.sourceBucket })) &&
        act(() => adm("DELETE", "/replication/resync?bucket=" + enc(f.sourceBucket))) }, t("topo.resync.stop"))) : ""];
  };
  const shared = rows.some(({ f }) => f.sharedTarget);
  return [h("table", { class: "topo-flows" }, h("thead", {}, h("tr", {},
    h("th", {}, t("topo.flow.pair")), withPeer ? h("th", {}, t("topo.role.replication-target")) : "", h("th", {}, t("col.state")),
    h("th", { class: "num" }, topoTerm("queue")), h("th", { class: "num" }, t("topo.flow.retrying")),
    h("th", { class: "num hide-sm" }, t("topo.flow.failed")), h("th", { class: "num hide-sm" }, t("topo.flow.completed")),
    h("th", { class: "num" }, topoTerm("lag")), h("th", { class: "num hide-sm" }, t("topo.flow.sendTime")),
    h("th", { class: "num hide-sm" }, t("topo.flow.workers")), h("th", { class: "hide-sm" }, t("topo.flow.deletes")), h("th", {}, topoTerm("resync")))),
  h("tbody", {}, rows.map(({ p, f }) => h("tr", {},
    h("td", {}, h("div", { class: "mono break" }, f.sourceBucket ? h("a", { href: "#/bs/" + enc(f.sourceBucket) }, f.sourceBucket) : "—", " → ", f.targetBucket || "—"),
      f.rules > 1 ? h("div", { class: "muted small" }, t("topo.flow.rules", { n: f.rules })) : "",
      f.lastError && f.retrying ? h("div", { class: "error small" }, f.lastError) : "", f.pending ? h("div", { class: "error small" }, f.pending) : ""),
    withPeer ? h("td", {}, h("span", { class: "name" }, icon(topoKindIcon(p.kind)), p.name)) : "",
    h("td", {}, topoBadge(f.state, topoStateText(f.state, f.reason, f.lagSeconds))),
    h("td", { class: "num" }, has(f) ? topoNum(f.queued) : "—"), h("td", { class: "num" }, has(f) ? topoNum(f.retrying) : "—"),
    h("td", { class: "num hide-sm" }, has(f) ? topoNum(f.failed) : "—"), h("td", { class: "num hide-sm" }, has(f) ? topoNum(f.completed) : "—"),
    h("td", { class: "num nowrap" }, has(f) && f.queued ? topoDur(f.lagSeconds) : "—"),
    h("td", { class: "num hide-sm nowrap" }, f.avgSendMs ? Math.round(f.avgSendMs).toLocaleString() + " ms" : "—"),
    h("td", { class: "num hide-sm" }, has(f) ? topoNum(f.workers) : "—"),
    h("td", { class: "hide-sm" }, f.deletes ? t("on") : t("off")),
    h("td", { class: "small" }, resync(f)))))),
  shared ? h("p", { class: "notice" }, t("topo.flow.shared")) : ""];
}

// topoReceiveTable lists flows this server receives.
function topoReceiveTable(rows, withPeer) {
  return h("table", { class: "topo-flows" }, h("thead", {}, h("tr", {},
    h("th", {}, t("topo.flow.pairIn")), withPeer ? h("th", {}, t("topo.role.replication-source")) : "", h("th", {}, t("col.state")),
    h("th", {}, t("topo.n.lastReceived")), h("th", { class: "hide-sm" }, t("topo.flow.deletes")))),
  h("tbody", {}, rows.map(({ p, f }) => h("tr", {},
    h("td", { class: "mono break" }, f.sourceBucket, " → ", h("a", { href: "#/b/" + enc(f.targetBucket) + "/" }, f.targetBucket)),
    withPeer ? h("td", {}, h("span", { class: "name" }, icon(topoKindIcon(p.kind)), p.name)) : "",
    h("td", {}, topoBadge(f.state, topoStateText(f.state, f.reason))),
    h("td", { class: "nowrap" }, f.lastReceived ? fmtDate(f.lastReceived) : t("topo.never")),
    h("td", { class: "hide-sm" }, f.deletes ? t("on") : t("off"))))));
}

function topoHead(kind, name, badges, version, state, text) {
  return h("div", { class: "topo-head" }, h("span", { class: "topo-ico" + (kind === "pinion" ? " pinion" : "") }, icon(topoKindIcon(kind))),
    h("div", { class: "topo-txt" }, h("h2", {}, name), h("div", {}, badges, h("span", { class: "muted small" }, t("topo.kind." + kind)))),
    h("div", { class: "spacer" }),
    h("div", { class: "topo-head-side" }, h("div", { class: "small" }, h("span", { class: "muted" }, t("about.version") + " "), version), topoBadge(state, text)));
}

// topoLockCell and topoKeep show the Object Lock of a bucket of this server
// and how long it keeps earlier versions.
function topoLockCell(b) {
  if (!b.objectLock) return h("span", { class: "badge" }, t("off"));
  if (!b.objectLock.days) return h("span", { class: "badge warn" }, t("topo.bucket.lockNoDefault"));
  return h("span", { class: "badge on" }, b.objectLock.mode + " · " + t("days", { n: b.objectLock.days }));
}
function topoKeep(b) { return b.versioning !== "Enabled" ? "—" : b.noncurrentDays ? t("days", { n: b.noncurrentDays }) : t("topo.sum.unlimited"); }

// topoLocal completes what a server in a container cannot know with what the
// browser used to reach it. The container's host name is the id the runtime
// gave it (12 hex digits) unless a name was set, and its Console listens on
// an address inside the container: the page shows the browser's instead.
function topoLocal(tp) {
  const s = tp.self || {};
  if (!s.container) return tp;
  const loopback = /^(localhost|127\.|\[::1\]$|::1$)/.test(location.hostname);
  if (!loopback && /^[0-9a-f]{12}$/.test(s.name || "")) s.name = location.hostname;
  s.endpoints = s.endpoints || {};
  s.endpoints.console = [location.origin];
  return tp;
}

// topoInner tells whether the S3 addresses of this server are those inside a
// container (no PINION_SERVER_URL): other machines may reach it elsewhere.
function topoInner(s) { return !!(s.container && !(s.endpoints || {}).configured); }

// topoSelfPanel is the detail panel of this server.
function topoSelfPanel(tp) {
  const s = tp.self, cap = s.capacity, lag = (tp.checks || []).find((c) => c.id === "lag") || {};
  const flows = (dir) => tp.peers.flatMap((p) => (p.flows || []).filter((f) => f.direction === dir).map((f) => ({ p, f })));
  const sending = flows("send"), receiving = flows("receive"), level = s.protectionLevel || 0;
  const flag = (on) => on ? h("span", { class: "badge on" }, t("on")) : h("span", { class: "badge" }, t("off"));
  const urls = (list) => (list || []).length ? h("div", { class: "stack" }, list.map((u) => h("span", { class: "mono break" }, u))) : h("span", { class: "muted" }, t("off"));
  return h("section", { class: "panel topo-detail", "aria-label": t("topo.detail", { name: s.name }) },
    topoHead("pinion", s.name, h("span", { class: "badge on" }, t("topo.role.self")), s.version || "?", "ok", t("topo.state.up")),
    h("div", { class: "stats" },
      topoStat(t("topo.n.free"), cap ? t("topo.n.freeOf", { free: fmtSize(cap.freeBytes), total: fmtSize(cap.totalBytes) }) : topoNA()),
      topoStat(topoTerm("lag"), lag.state && lag.state !== "unknown" ? topoDur(lag.lagSeconds) : "—"),
      topoStat(t("about.level"), String(level))),
    topoSection("refresh", t("topo.sec.sending"), sending.length ? topoSendTable(sending, true) : h("p", { class: "muted" }, t("topo.sending.none"))),
    receiving.length ? topoSection("refresh", t("topo.sec.receiving"), topoReceiveTable(receiving, true)) : "",
    topoSection("bucket", t("topo.sec.buckets"), (s.buckets || []).length ? h("table", {}, h("thead", {}, h("tr", {},
      h("th", {}, t("col.name")), h("th", {}, t("col.versioning")), h("th", {}, topoTerm("retention")), h("th", {}, topoTerm("lock")),
      h("th", { class: "hide-sm" }, t("topo.bucket.lifecycle")), h("th", { class: "hide-sm" }, t("topo.bucket.text")), h("th", {}, t("topo.sum.replication")))),
    h("tbody", {}, s.buckets.map((b) => h("tr", {},
      h("td", {}, h("a", { class: "name", href: "#/bs/" + enc(b.name) }, icon("bucket"), b.name)), h("td", {}, versioningBadge(b.versioning)), h("td", {}, topoKeep(b)), h("td", {}, topoLockCell(b)),
      h("td", { class: "hide-sm" }, flag(b.lifecycle)), h("td", { class: "hide-sm" }, flag(b.textIndex)),
      h("td", {}, b.receiving ? h("span", { class: "badge" }, t("topo.bucket.receiving")) : b.replicated ? h("span", { class: "badge on" }, t("topo.bucket.replicated")) : h("span", { class: "badge warn" }, t("topo.sum.none"))))))) : h("p", { class: "muted" }, t("buckets.empty"))),
    topoSection("shield", t("topo.sec.protection"), topoKV([
      [t("topo.prot.redundancy"), [h("strong", {}, t("prot.current", { n: level })), " ", t("prot.l" + level), " — ", t("prot.l" + level + ".d")]],
      [t("topo.prot.keys"), topoNA()]])),
    topoSection("network", t("topo.sec.endpoints"), topoKV([
      ["S3 API", [urls(s.endpoints && s.endpoints.s3), topoInner(s) ? h("div", { class: "muted small" }, t("topo.ep.container")) : ""]], ["Console", urls(s.endpoints && s.endpoints.console)],
      ["TLS", s.tls ? h("span", { class: "badge on" }, t("on")) : h("span", { class: "badge warn" }, t("off"))],
      [t("topo.ep.clients"), topoNA()]])),
    topoSection("history", t("topo.sec.events"), h("p", {}, topoNA())),
    topoSection("wand", t("topo.sec.actions"), h("div", { class: "row" },
      h("a", { class: "btn", href: "#/protection" }, icon("refresh"), t("topo.act.replication")),
      h("a", { class: "btn", href: "#/protection" }, icon("download"), t("bak.title")))));
}

// topoPeerPanel is the detail panel of another server: what this server
// knows about it.
function topoPeerPanel(tp, p) {
  const target = (p.roles || []).includes("replication-target");
  const rows = (p.flows || []).map((f) => ({ p, f }));
  const sum = (k) => (p.flows || []).reduce((n, f) => n + (f[k] || 0), 0);
  const lag = Math.max(0, ...(p.flows || []).map((f) => f.queued ? f.lagSeconds || 0 : 0));
  const yes = (v) => v ? t("on") : t("off");
  const links = (p.links || []).map((l) => topoKV([
    ["ID", h("span", { class: "mono" }, l.id)], [t("col.created"), fmtDate(l.created)], [t("topo.flow.deletes"), yes(l.deletes)],
    ...(target ? [[t("topo.link.pinned"), yes(l.pinned)], [t("topo.link.future"), yes(l.future)]] : []),
    ...(l.stopped ? [[t("col.state"), t("topo.link.stopped." + l.stopped) + (l.stoppedAt ? " · " + fmtDate(l.stoppedAt) : "")]] : [])]));
  return h("section", { class: "panel topo-detail", "aria-label": t("topo.detail", { name: p.name }) },
    topoHead(p.kind, p.name, topoRoles(p), topoNA(), p.state, topoPeerText(p)),
    p.kind === "s3" ? h("p", { class: "muted small" }, t("topo.kind.s3.note")) : "",
    h("div", { class: "stats" },
      target ? topoStat(topoTerm("lag"), sum("queued") ? topoDur(lag) : "—", [topoTerm("queue"), " " + topoNum(sum("queued"))])
        : topoStat(t("topo.n.lastReceived"), p.lastReceived ? fmtDate(p.lastReceived) : t("topo.never")),
      topoStat(t("topo.n.free"), topoNA()), topoStat(topoTerm("retention"), topoNA())),
    target ? topoSection("refresh", t("topo.sec.sending"), topoSendTable(rows, false))
      : topoSection("refresh", t("topo.sec.receiving"), topoReceiveTable(rows, false), h("p", { class: "hint" }, t("topo.receiving.hint"))),
    links.length ? topoSection("check", t("pair.title"), links) : "",
    target ? topoSection("lock", t("topo.sec.replicaProtection"), topoKV([
      [topoTerm("retention"), topoNA()], [topoTerm("lock"), topoNA()], [t("topo.prot.keys"), topoNA()]]))
      : topoSection("lock", t("topo.sec.replicaProtection"), h("p", { class: "hint" }, t("topo.replica.here")),
        h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, t("col.name")), h("th", {}, t("col.versioning")), h("th", {}, topoTerm("retention")), h("th", {}, topoTerm("lock")))),
          h("tbody", {}, [...new Set((p.flows || []).map((f) => f.targetBucket))].map((name) => (tp.self.buckets || []).find((b) => b.name === name)).filter(Boolean).map((b) => h("tr", {},
            h("td", {}, h("a", { class: "name", href: "#/bs/" + enc(b.name) }, icon("bucket"), b.name)), h("td", {}, versioningBadge(b.versioning)), h("td", {}, topoKeep(b)), h("td", {}, topoLockCell(b)))))),
        topoKV([[t("topo.prot.srcKey"), topoNA()]])),
    topoSection("network", t("topo.sec.endpoints"), topoKV([
      [topoTerm("endpoint"), (p.endpoints || []).length ? h("div", { class: "stack" }, p.endpoints.map((u) => h("span", { class: "mono break" }, u))) : topoNA()],
      ...(p.from ? [[t("topo.ep.from"), h("span", { class: "mono" }, p.from)]] : [])])),
    topoSection("history", t("topo.sec.events"), h("p", {}, topoNA())),
    topoSection("wand", t("topo.sec.actions"), h("div", { class: "row" },
      h("a", { class: "btn", href: "#/protection" }, icon("refresh"), t("topo.act.replication")))));
}

// topoChecks is the checklist of the protection against ransomware. A
// check this server cannot judge says so; it is neither passed nor failed.
function topoChecks(tp) {
  const names = (c) => (c.buckets || []).join(t("topo.listSep")) + (c.count > (c.buckets || []).length ? t("topo.check.more", { n: c.count - c.buckets.length }) : "");
  const text = (c) => {
    const vars = { list: names(c), n: c.thresholdDays || 0, days: c.days || 0, lag: topoDur(c.lagSeconds), limit: topoDur(c.thresholdSeconds) };
    let k = "topo.check." + c.id + "." + (c.reason || c.state);
    if (c.id === "versions" && c.state === "ok") k += c.days ? ".days" : ".unlimited";
    if (!I18N.en[k]) k = "topo.check.why." + c.reason;
    return I18N.en[k] ? t(k, vars) : c.reason || "";
  };
  const fix = { replica: "topo.check.replica.fix", versions: "topo.check.versions.fix", "config-backup": "bak.title" };
  return h("section", { class: "panel" }, h("h2", {}, t("topo.checks")), h("p", { class: "muted" }, t("topo.checks.desc")),
    h("ol", { class: "topo-checks" }, (tp.checks || []).map((c) => h("li", { class: "st-" + ({ ok: "ok", warn: "degraded", fail: "down" }[c.state] || "unknown") },
      h("span", { class: "n", "aria-hidden": "true" }, String(c.n)),
      h("div", { class: "body" }, h("strong", {}, t("topo.check." + c.id)), h("div", { class: "muted" }, text(c)),
        c.partial ? h("div", { class: "muted small" }, t("topo.check.partial")) : "",
        fix[c.id] && c.state !== "ok" ? h("div", {}, h("a", { href: "#/protection" }, t(fix[c.id]), t("topo.check.onProtection"))) : ""),
      topoBadge(c.state, t("topo.check.state." + c.state))))));
}

// topoLegend explains the icons, the arrows and the terms.
function topoLegend() {
  const item = (ico, label) => h("li", {}, icon(ico), label);
  const line = (state) => h("li", {}, h("span", { class: "topo-swatch st-" + state }), t("topo.legend." + state));
  const terms = ["replication", "target", "lag", "queue", "resync", "retention", "lock", "endpoint", "accessKey"];
  return h("section", { class: "panel topo-legend" }, h("h2", {}, t("topo.legend")),
    h("ul", {}, item("server", t("topo.kind.pinion")), item("cloud", t("topo.kind.s3")), item("bucket", t("nav.buckets")), item("refresh", t("topo.term.replication")),
      item("history", t("topo.sum.retention")), item("lock", "Object Lock"), item("network", t("topo.term.endpoint"))),
    h("ul", {}, line("ok"), line("degraded"), line("down"), line("unknown")),
    h("p", { class: "muted small" }, t("topo.legend.arrow")),
    h("details", {}, h("summary", {}, t("topo.terms")),
      h("dl", {}, terms.flatMap((k) => [h("dt", {}, t("topo.term." + k)), h("dd", {}, t("topo.tip." + k))]))));
}

// ---------------------------------------------------------------- topology map

// The map at the top of the Topology page: this server in the middle, and
// around it the other Pinion servers on the network and the servers it
// replicates with. A wire is a backup: its arrow points the way the data
// goes, its color is its state, and it moves while data is being sent.
// Dragging a wire from this server to another one asks that server to
// receive backups; an administrator there compares a number and approves.

// The map is a wide frame, or a tall one on a narrow screen (the same
// width as .topo-map's aspect-ratio in style.css).
const TOPO_WIDE = { w: 1000, h: 600, rx: 360, ry: 212, start: 0, max: 12 };
const TOPO_TALL = { w: 600, h: 860, rx: 190, ry: 320, start: -Math.PI / 2, max: 8 };
let topoFoldOpen = false;

function topoHostPort(u) { return String(u || "").replace(/^[a-z]+:\/\//i, "").split("/")[0].toLowerCase(); }
function topoIP(u) {
  const hp = topoHostPort(u);
  return hp.startsWith("[") ? hp.slice(1, hp.indexOf("]")) : hp.split(":")[0];
}

// topoNodes merges what the topology, the network and the requests tell into
// the boxes of the map, the busiest first.
function topoNodes(m) {
  const nodes = [];
  const add = (n) => { const x = { peers: [], sending: false, receiving: false, flowing: false, ...n }; nodes.push(x); return x; };
  const samePinion = (x, name, url) => x.kind === "pinion" && ((url && x.url && topoHostPort(x.url) === topoHostPort(url)) || x.name === name);
  for (const p of m.tp.peers) {
    const url = (p.endpoints || [])[0] || "";
    let x = p.kind === "pinion" ? nodes.find((n) => samePinion(n, p.name, url)) : nodes.find((n) => url && topoHostPort(n.url) === topoHostPort(url));
    if (!x) x = add({ key: p.id, name: p.name, kind: p.kind, url, ip: p.from || topoIP(url) });
    x.peers.push(p);
    if (!x.url && url) x.url = url;
    if ((p.roles || []).includes("replication-target")) {
      x.sending = true;
      x.sendState = p.state;
      x.flowing = x.flowing || (p.flows || []).some((f) => f.queued > 0 || (f.resync && f.resync.state === "running"));
    } else if ((p.links || []).some((l) => !l.stopped) || !(p.links || []).length) {
      x.receiving = true;
      x.recvState = p.state;
    }
  }
  for (const s of m.near.servers || []) {
    let x = nodes.find((n) => (n.url && topoHostPort(n.url) === topoHostPort(s.url)) || (n.kind === "pinion" && n.name === s.name) ||
      (n.kind === "pinion" && n.ip && n.ip === topoIP(s.url)));
    if (!x) x = add({ key: "near-" + (s.deployment || s.url), name: s.name, kind: "pinion" });
    Object.assign(x, { near: s, kind: "pinion", url: s.url, version: s.version, console: s.console, nodes: s.nodes });
  }
  for (const o of m.out || []) {
    if (!["waiting", "linking", "declined", "failed", "expired"].includes(o.state)) continue;
    let x = nodes.find((n) => (n.url && topoHostPort(n.url) === topoHostPort(o.url)) || (n.kind === "pinion" && n.name === o.peer));
    if (!x) x = add({ key: "req-" + o.id, name: o.peer, kind: "pinion", url: o.url });
    if (!x.request || new Date(o.created) > new Date(x.request.created)) x.request = o;
  }
  const rank = (x) => x.sending || x.receiving ? 0 : x.request ? 1 : 2;
  return nodes.sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
}

// topoWireState is the state a wire is drawn in.
function topoWireText(x, dir) {
  const p = x.peers.find((q) => (q.roles || []).includes(dir === "send" ? "replication-target" : "replication-source"));
  return p ? topoPeerText(p) : "";
}

// topoMap draws the map. pick(node) selects a box; connect(node) is called
// when a wire is dropped on one.
function topoMap(m, nodes, pick, connect) {
  const ns = "http://www.w3.org/2000/svg";
  const el = (tag, attrs) => { const e = document.createElementNS(ns, tag); for (const [k, v] of Object.entries(attrs || {})) e.setAttribute(k, v); return e; };
  const F = window.matchMedia("(max-width: 700px)").matches ? TOPO_TALL : TOPO_WIDE;
  const W = F.w, H = F.h, cx = W / 2, cy = H / 2;
  const shown = nodes.slice(0, F.max), more = nodes.length - shown.length;
  const svg = el("svg", { viewBox: "0 0 " + W + " " + H, class: "topo-wires", "aria-hidden": "true" });
  const layer = el("g", {});
  svg.append(layer);
  const map = h("div", { class: "topo-map" + (F === TOPO_TALL ? " tall" : ""), role: "group", "aria-label": t("topo.map.alt") }, svg);
  // The point where the line from (ax, ay) to (bx, by) leaves a box of half
  // size (hw, hh) around (ax, ay).
  const edge = (ax, ay, bx, by, hw, hh) => {
    const dx = bx - ax, dy = by - ay;
    const k = Math.min(dx ? hw / Math.abs(dx) : Infinity, dy ? hh / Math.abs(dy) : Infinity);
    return [ax + dx * k, ay + dy * k];
  };
  // Half the size of a box in map units, as it is laid out.
  const half = (b) => {
    const r = map.getBoundingClientRect();
    return r.width && r.height ? { hw: (b.offsetWidth / 2 / r.width) * W, hh: (b.offsetHeight / 2 / r.height) * H } : { hw: W * 0.1, hh: H * 0.07 };
  };
  const wires = [];
  const wire = (w) => {
    const { x, y, dir, cls, label, off } = w;
    const [fx, fy, tx, ty] = dir === "send" ? [cx, cy, x, y] : [x, y, cx, cy];
    const from = half(dir === "send" ? self : w.box), to = half(dir === "send" ? w.box : self);
    let [ax, ay] = edge(fx, fy, tx, ty, from.hw + 4, from.hh + 4), [bx, by] = edge(tx, ty, fx, fy, to.hw + 6, to.hh + 6);
    const len = Math.hypot(bx - ax, by - ay) || 1, ux = (bx - ax) / len, uy = (by - ay) / len;
    ax -= uy * off; ay += ux * off; bx -= uy * off; by += ux * off;
    const g = el("g", { class: "topo-wire " + cls });
    g.append(el("path", { class: "line", d: `M${ax} ${ay}L${bx - ux * 12} ${by - uy * 12}` }),
      el("path", { class: "head", d: `M${bx} ${by}L${bx - ux * 16 - uy * 8} ${by - uy * 16 + ux * 8}L${bx - ux * 16 + uy * 8} ${by - uy * 16 - ux * 8}Z` }));
    if (label) {
      const tx2 = (ax + bx) / 2 - uy * 14, ty2 = (ay + by) / 2 + ux * 14;
      const txt = el("text", { x: tx2, y: ty2, "text-anchor": "middle", "dominant-baseline": "middle" });
      txt.textContent = label;
      g.append(txt);
    }
    layer.append(g);
  };
  // The wires end at the edges of the boxes, so they are drawn once the
  // boxes are laid out, and again when the map changes size.
  const redraw = () => { layer.replaceChildren(); wires.forEach(wire); };
  const place = (i, n) => {
    const a = F.start + (n === 1 ? 0 : (2 * Math.PI * i) / n);
    return [cx + F.rx * Math.cos(a), cy + F.ry * Math.sin(a)];
  };
  const pos = (x, y) => ({ left: (x / W) * 100 + "%", top: (y / H) * 100 + "%" });
  // Placed through the CSSOM: the Console's CSP refuses style attributes.
  const at = (e, p) => { e.style.left = p.left; e.style.top = p.top; return e; };
  const boxes = [];
  shown.forEach((x, i) => {
    const [px, py] = place(i, shown.length + (more > 0 ? 1 : 0));
    const both = x.sending && x.receiving;
    const ws = [];
    if (x.sending) ws.push({ dir: "send", cls: "st-" + (x.sendState || "unknown") + (x.flowing ? " flowing" : ""), label: x.sendState && x.sendState !== "ok" ? topoWireText(x, "send") : "", off: both ? 9 : 0 });
    if (x.receiving) ws.push({ dir: "receive", cls: "st-" + (x.recvState || "unknown"), label: "", off: both ? 9 : 0 });
    if (x.request && !x.sending && ["waiting", "linking"].includes(x.request.state)) ws.push({ dir: "send", cls: "waiting", label: t("topo.map.waitingNo", { n: x.request.number }), off: 0 });
    const can = x.kind === "pinion" && x.url && !x.sending;
    const state = x.sending ? x.sendState : x.receiving ? x.recvState : "unknown";
    const line = x.sending || x.receiving ? topoMapState(x) : x.request ? t("topo.req.state." + x.request.state) : x.kind === "pinion" ? t("topo.map.found") : "";
    const b = h("button", { type: "button", class: "topo-node st-" + state + (x.kind === "pinion" ? " pinion" : " s3") + (x.sending || x.receiving ? " linked" : " found") +
      (topoSelected === x.key ? " selected" : ""), "data-node": x.key, "data-can": can ? "1" : "",
      "aria-pressed": String(topoSelected === x.key), onclick: () => pick(x) },
    h("span", { class: "topo-ico" }, icon(topoKindIcon(x.kind))),
    h("span", { class: "topo-txt" }, h("strong", {}, x.name),
      h("span", { class: "topo-line" }, line),
      h("span", { class: "topo-role" }, x.kind === "pinion" ? [x.version || "", x.nodes > 1 ? " · " + t("cl.count", { n: x.nodes }) : ""] : t("topo.kind.s3"))));
    boxes.push(at(b, pos(px, py)));
    ws.forEach((w) => wires.push({ ...w, x: px, y: py, box: b }));
  });
  if (more > 0) {
    const [px, py] = place(shown.length, shown.length + 1);
    boxes.push(at(h("button", { type: "button", class: "topo-node more",
      onclick: () => { topoFoldOpen = true; const f = $("#topo-fold"); if (f) { f.open = true; f.scrollIntoView({ behavior: "smooth" }); } } },
    h("span", { class: "topo-txt" }, h("strong", {}, t("topo.diagram.more", { n: more })))), pos(px, py)));
  }
  const self = h("button", { type: "button", class: "topo-node self st-ok" + (topoSelected === "self" ? " selected" : ""), "data-node": "self",
    "aria-pressed": String(topoSelected === "self"), title: t("topo.map.dragHint") },
  h("span", { class: "topo-ico pinion" }, icon("server")),
  h("span", { class: "topo-txt" }, h("strong", {}, m.tp.self.name), h("span", { class: "topo-line" }, t("topo.role.self")),
    h("span", { class: "topo-role" }, (m.tp.self.version || "") + (m.tp.self.nodes > 1 ? " · " + t("cl.count", { n: m.tp.self.nodes }) : ""))),
  h("span", { class: "topo-plug", "aria-hidden": "true" }));
  at(self, pos(cx, cy));
  map.append(...boxes, self);
  redraw();
  if (window.ResizeObserver) {
    let size = "";
    const ro = new ResizeObserver(() => {
      if (!map.isConnected) { ro.disconnect(); return; }
      const now = map.clientWidth + "x" + map.clientHeight;
      if (now !== size) { size = now; redraw(); }
    });
    ro.observe(map);
  }

  // Drag a wire from this server. A short move is a click.
  let drag = null;
  const toMap = (ev) => { const r = svg.getBoundingClientRect(); return [((ev.clientX - r.left) / r.width) * W, ((ev.clientY - r.top) / r.height) * H]; };
  const target = (ev) => { const e = document.elementFromPoint(ev.clientX, ev.clientY); return e && e.closest && e.closest(".topo-node[data-can='1']"); };
  self.addEventListener("pointerdown", (ev) => {
    if (ev.button !== 0) return;
    drag = { x: ev.clientX, y: ev.clientY, moved: false, line: null };
    self.setPointerCapture(ev.pointerId);
  });
  self.addEventListener("pointermove", (ev) => {
    if (!drag) return;
    if (!drag.moved && Math.hypot(ev.clientX - drag.x, ev.clientY - drag.y) < 8) return;
    if (!drag.moved) {
      drag.moved = true;
      map.classList.add("dragging");
      drag.line = el("path", { class: "topo-drag" });
      svg.append(drag.line);
    }
    const [mx, my] = toMap(ev);
    drag.line.setAttribute("d", `M${cx} ${cy}L${mx} ${my}`);
    const over = target(ev);
    map.querySelectorAll(".topo-node.over").forEach((n) => n !== over && n.classList.remove("over"));
    if (over) over.classList.add("over");
  });
  const end = (ev, drop) => {
    if (!drag) return;
    const d = drag;
    drag = null;
    map.classList.remove("dragging");
    if (d.line) d.line.remove();
    map.querySelectorAll(".topo-node.over").forEach((n) => n.classList.remove("over"));
    if (!d.moved) { if (drop) pick({ key: "self" }); return; }
    const over = drop && target(ev);
    const x = over && nodes.find((n) => n.key === over.getAttribute("data-node"));
    if (x) connect(x);
    else if (drop) toast(t("topo.map.dropMiss"));
  };
  self.addEventListener("pointerup", (ev) => end(ev, true));
  self.addEventListener("pointercancel", (ev) => end(ev, false));
  self.addEventListener("keydown", (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); pick({ key: "self" }); } });
  return map;
}

// topoMapState is the line under the name of a linked server.
function topoMapState(x) {
  if (x.sending && x.sendState !== "ok") return topoWireText(x, "send");
  if (x.sending) return x.flowing ? t("topo.map.sending") : t("topo.map.upToDate");
  return t("topo.map.receivingFrom");
}

// topoCard describes the selected server and what can be done with it.
function topoCard(m, x, connect) {
  if (!x) {
    const s = m.tp.self;
    return h("section", { class: "panel topo-card" },
      topoHead("pinion", s.name, h("span", { class: "badge on" }, t("topo.role.self")), s.version || "?", "ok", t("topo.state.up")),
      h("p", {}, t("topo.card.self", { send: m.links.length, recv: m.recv.filter((l) => !l.stopped).length })),
      h("p", { class: "hint" }, t("topo.map.dragHint")));
  }
  const out = [topoHead(x.kind, x.name, x.url ? h("span", { class: "mono small topo-addr" }, topoHostPort(x.url)) : "",
    x.version || "—", x.sending ? x.sendState : x.receiving ? x.recvState : "unknown",
    x.sending || x.receiving ? topoMapState(x) : x.kind === "pinion" ? t("topo.map.found") : "")];
  const r = x.request;
  if (r && !x.sending) {
    const st = r.state;
    out.push(h("p", { class: st === "waiting" || st === "linking" ? "notice" : "error" }, t("topo.req.state." + st), st === "waiting" ? [" ", h("strong", { class: "pair-no" }, r.number)] : "",
      r.lastError ? h("div", { class: "small" }, pairWhy(r.lastError)) : ""));
    if (st === "waiting") out.push(h("div", { class: "row" }, h("button", { class: "ghost", onclick: () => act(() => adm("DELETE", "/backup/links/requests/" + enc(r.id)), t("topo.req.canceled")) }, t("cancel"))));
  }
  for (const l of m.links.filter((l) => x.peers.some((p) => (p.links || []).some((k) => k.id === l.id)))) {
    out.push(h("h3", {}, t("pair.sendingTo", { name: l.peer }), l.pinned ? " 🔒" : ""),
      h("table", {}, h("tbody", {}, (l.buckets || []).map((b) => h("tr", {}, h("td", { class: "mono" }, b.source + (b.bucket ? " → " + b.bucket : "")), h("td", {}, pairState(b)))))),
      h("div", { class: "row" },
        h("button", { class: "ghost", onclick: () => addPairBuckets(l, new Set(m.recv.flatMap((k) => (k.buckets || []).map((b) => b.bucket)))) }, t("pair.addBuckets")),
        h("button", { class: "danger", onclick: () => confirm(t("pair.confirmStop", { name: l.peer })) && act(() => adm("DELETE", "/backup/links/" + enc(l.id))) }, t("pair.stop"))));
  }
  for (const l of m.recv.filter((l) => x.peers.some((p) => (p.links || []).some((k) => k.id === l.id)))) {
    out.push(h("h3", {}, t("pair.receivingFrom", { name: l.source })),
      h("p", { class: "muted small" }, l.lastReceived ? t("pair.last", { t: fmtDate(l.lastReceived) }) : t("pair.lastNone")),
      h("ul", { class: "small" }, (l.buckets || []).map((b) => h("li", { class: "mono" }, b.source + " → ", h("a", { href: "#/buckets/" + enc(b.bucket) }, b.bucket)))),
      l.stopped ? h("p", {}, h("span", { class: "badge" }, l.stopped === "here" ? t("pair.stoppedHere") : t("pair.stoppedSender")))
        : h("div", { class: "row" }, h("button", { class: "danger", onclick: () => confirm(t("pair.confirmStopReceiving", { name: l.source })) &&
          act(() => adm("DELETE", "/backup/receive/" + enc(l.id))) }, t("pair.stopReceiving"))));
  }
  if (x.kind === "s3") out.push(h("p", { class: "muted small" }, t("topo.kind.s3.note")), h("p", {}, h("a", { href: "#/protection" }, t("topo.act.replication"))));
  const acts = [];
  if (x.kind === "pinion" && x.url && !x.sending && !(r && ["waiting", "linking"].includes(r.state))) acts.push(btn("plus", t("topo.map.sendHere"), { onclick: () => connect(x) }));
  if (x.console) acts.push(h("a", { class: "btn ghost", href: x.console, target: "_blank", rel: "noopener" }, icon("right"), t("topo.map.openConsole")));
  if (acts.length) out.push(h("div", { class: "row" }, acts));
  return h("section", { class: "panel topo-card", "aria-label": t("topo.detail", { name: x.name }) }, out);
}

// connectDialog asks a server to receive backups of the buckets chosen, then
// shows the number to compare until an administrator there answers.
async function connectDialog(x) {
  let data, recv;
  try { [data, recv] = await Promise.all([api("GET", "/buckets"), adm("GET", "/backup/receive")]); } catch (e) { showErr(e); return; }
  const receiving = new Set((recv.links || []).flatMap((l) => (l.buckets || []).map((b) => b.bucket)));
  const names = data.buckets.map((b) => b.name).filter((n) => !receiving.has(n));
  if (!names.length) { toast(t("topo.conn.noBuckets"), true); return; }
  const list = checklist(names, names, t("pair.buckets"));
  const future = h("input", { type: "checkbox", checked: true });
  const deletes = h("input", { type: "checkbox" });
  const body = h("div", {},
    h("p", {}, h("strong", {}, t("pair.dest", { name: x.name })), " ", h("span", { class: "muted mono" }, topoHostPort(x.url) + (x.version ? " · " + x.version : ""))),
    field(t("pair.buckets"), list),
    h("label", { class: "check" }, future, h("span", {}, t("pair.future"))),
    h("label", { class: "check" }, deletes, h("span", {}, t("pair.deletes"))),
    h("p", { class: "hint" }, t("pair.deletesHint")),
    h("p", { class: "notice" }, t("pair.versioning")));
  let req = null, timer = 0;
  const dlg = modal(t("topo.conn.title", { name: x.name }), body, t("topo.conn.connect"), async () => {
    if (req) return true;
    const chosen = list.values();
    if (!chosen.length) throw new Error(t("pair.noneChosen"));
    try {
      req = await adm("POST", "/backup/links/request", { address: x.url, buckets: chosen, future: future.checked, deletes: deletes.checked });
    } catch (e) { throw pairErr(e); }
    const status = h("p", { class: "notice" }, t("topo.conn.waiting", { name: req.peer }));
    const closeOk = h("p", { class: "hint" }, t("topo.conn.closeOk"));
    body.replaceChildren(
      h("p", {}, t("topo.conn.compare", { name: req.peer })),
      h("p", { class: "pair-no big" }, req.number),
      x.console ? h("p", {}, h("a", { href: x.console, target: "_blank", rel: "noopener" }, t("topo.map.openConsole"))) : "",
      status, closeOk);
    const submit = dlg.querySelector("button[type=submit]");
    submit.hidden = true;
    submit.previousElementSibling.textContent = t("close");
    const poll = async () => {
      if (!dlg.isConnected) return;
      try {
        const o = ((await adm("GET", "/backup/links/requests")).requests || []).find((r) => r.id === req.id);
        if (o && o.state !== "waiting") {
          status.textContent = t("topo.req.state." + o.state) + (o.lastError ? " — " + pairWhy(o.lastError) : "");
          status.className = o.state === "done" ? "notice ok" : o.state === "linking" ? "notice" : "error";
          if (o.state !== "linking") { closeOk.hidden = true; return; }
        }
      } catch (e) { /* try again */ }
      timer = setTimeout(poll, 2000);
    };
    timer = setTimeout(poll, 1500);
    return false;
  }, { wide: true });
  dlg.addEventListener("close", () => { clearTimeout(timer); render(); });
}

// approveDialog shows a request to send backups here with its number.
function approveDialog(r) {
  const dlg = modal(t("topo.appr.title"), [
    h("p", {}, t("topo.appr.who", { name: r.name, from: r.from })),
    h("p", { class: "pair-no big" }, r.number),
    h("p", {}, t("topo.appr.compare")),
    h("p", { class: "hint" }, t("topo.appr.what")),
    h("div", { class: "row" }, h("button", { type: "button", class: "danger", onclick: async () => {
      try { await adm("DELETE", "/backup/requests/" + enc(r.id)); toast(t("topo.appr.declined")); dlg.close(); } catch (e) { showErr(e); }
    } }, t("topo.appr.decline")))], t("topo.appr.approve"), async () => {
    await adm("POST", "/backup/requests/" + enc(r.id) + "/approve");
    toast(t("topo.appr.approved", { name: r.name }));
  });
  dlg.addEventListener("close", () => render());
}

// addressDialog asks for the address of a server the network did not show.
function addressDialog() {
  const address = h("input", { type: "text", required: true, autocomplete: "off", spellcheck: "false", placeholder: "http://192.168.1.20:9000" });
  modal(t("topo.map.byAddress"), [h("p", {}, t("topo.addr.desc")), field(t("pair.address"), address, t("pair.addressHint"))], t("pair.next"), async () => {
    const v = address.value.trim();
    if (!v) return false;
    setTimeout(() => connectDialog({ key: "addr", name: topoHostPort(v), kind: "pinion", url: v }), 0);
  });
}

async function viewTopology(main) {
  const wrap = h("div");
  const rescan = btn("refresh", t("topo.map.rescan"), { class: "ghost", onclick: () => load(true, true).catch(showErr) });
  main.append(pageHead(t("topo.title"), t("topo.map.lead"), rescan,
    btn("plus", t("topo.map.byAddress"), { class: "ghost", onclick: addressDialog })), wrap);
  const m = { tp: null, near: { servers: [], enabled: true }, inReq: [], out: [], links: [], recv: [] };
  let drawn = "", nearAt = 0;
  const draw = () => {
    const nodes = topoNodes(m);
    const sel = nodes.find((x) => x.key === topoSelected);
    if (!sel && !(m.tp.peers || []).some((p) => p.id === topoSelected)) topoSelected = "self";
    const active = document.activeElement && wrap.contains(document.activeElement) ? document.activeElement.getAttribute("data-node") : null;
    const pick = (x) => { topoSelected = x.key; draw(); const el = wrap.querySelector(".topo-card"); if (el) el.scrollIntoView({ behavior: "smooth", block: "nearest" }); };
    const select = (id) => { topoSelected = id; draw(); };
    const s = m.tp.self;
    const peerSel = m.tp.peers.find((p) => p.id === topoSelected) || (sel && sel.peers[0]);
    const fold = h("details", { class: "panel topo-fold", id: "topo-fold", ontoggle: (ev) => { topoFoldOpen = ev.target.open; } },
      h("summary", {}, h("strong", {}, t("topo.fold")), " ", h("span", { class: "muted small" }, t("topo.fold.desc"))),
      s.nodes > 1 ? h("p", { class: "notice" }, t("topo.clusterNote", { n: s.nodes })) : "",
      topoSummary(m.tp),
      peerSel ? topoPeerPanel(m.tp, peerSel) : topoSelfPanel(m.tp),
      h("section", { class: "panel flush", id: "topo-list" }, h("h2", { class: "pad" }, t("topo.list")), h("table", {},
        h("thead", {}, h("tr", {}, h("th", {}, t("topo.col.server")), h("th", {}, t("topo.col.role")), h("th", {}, topoTerm("endpoint")),
          h("th", { class: "hide-sm" }, t("about.version")), h("th", {}, t("col.state")))),
        h("tbody", {}, m.tp.peers.map((p) => h("tr", { class: "topo-pickrow" + (p.id === topoSelected ? " selected" : ""), onclick: () => select(p.id) },
          h("td", {}, h("button", { type: "button", class: "ghost topo-pick", "aria-pressed": String(p.id === topoSelected) }, icon(topoKindIcon(p.kind)), p.name)),
          h("td", {}, topoRoles(p)), h("td", { class: "mono break topo-ep" }, (p.endpoints || [])[0] || p.from || ""),
          h("td", { class: "hide-sm nowrap" }, topoNA()), h("td", {}, topoBadge(p.state, topoPeerText(p)))))))),
      topoChecks(m.tp), topoLegend());
    fold.open = topoFoldOpen;
    const waiting = m.inReq.filter((r) => !r.approved);
    wrap.replaceChildren(
      ...waiting.map((r) => h("div", { class: "notice topo-ask", role: "status" }, icon("download"),
        h("span", {}, t("topo.appr.banner", { name: r.name, from: r.from })), h("button", { onclick: () => approveDialog(r) }, t("topo.appr.check")))),
      h("section", { class: "panel topo-mapwrap" },
        topoMap(m, nodes, pick, connectDialog),
        h("p", { class: "muted small topo-maphint" }, m.near.enabled === false ? t("topo.map.discoveryOff") : nodes.length ? t("topo.map.dragHint") : t("topo.map.empty"))),
      topoCard(m, sel || null, connectDialog),
      fold);
    if (active) { const el = wrap.querySelector('[data-node="' + active + '"]'); if (el) el.focus({ preventScroll: true }); }
  };
  const load = async (loud, scan) => {
    try {
      const reqs = [adm("GET", "/topology"), adm("GET", "/backup/requests"), adm("GET", "/backup/links/requests"), adm("GET", "/backup/links"), adm("GET", "/backup/receive")];
      if (scan || (nearAt && Date.now() - nearAt > 30000)) reqs.push(adm("GET", "/backup/nearby"));
      const [tpv, inq, outq, links, recv, near] = await Promise.all(reqs);
      if (near) { m.near = near; nearAt = Date.now(); }
      const next = { tp: { ...tpv, generated: "" }, inq, outq, links, recv, near: m.near };
      const same = JSON.stringify(next);
      if (same === drawn && !loud) return;
      drawn = same;
      m.tp = topoLocal(tpv); m.tp.peers = m.tp.peers || [];
      m.inReq = inq.requests || []; m.out = outq.requests || []; m.links = links.links || []; m.recv = recv.links || [];
      const c = $("#topology-count"), n = m.inReq.filter((r) => !r.approved).length;
      if (c) { c.textContent = String(n); c.hidden = n === 0; }
      draw();
    } catch (e) { if (loud || !m.tp) throw e; /* keep the last state */ }
  };
  // Draw what this server knows at once; the servers on the network follow
  // (the scan listens for 1.5 s).
  await load(true, false);
  load(false, true).catch(() => {});
  // Follow the queues and the requests while the page is open.
  const refresh = async () => {
    if (!wrap.isConnected) return;
    if (!document.querySelector("dialog[open]") && !wrap.querySelector(".topo-fold details[open], .topo-map.dragging") && !String(getSelection())) await load(false, false);
    setTimeout(refresh, 5000);
  };
  setTimeout(refresh, 5000);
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

// ---------------------------------------------------------------- forms in dialogs

// adm calls the admin API through the console (signed with the user's key).
const adm = (method, path, body, raw) => api(method, "/admin" + path, body, raw);

// modal opens a dialog holding a form. onSubmit runs on submit; the dialog
// stays open (showing the error) when it throws or returns false. Without
// onSubmit the dialog only shows its content.
function modal(title, body, submitLabel, onSubmit, opts) {
  opts = opts || {};
  const dlg = h("dialog", { class: "modal" + (opts.wide ? " wide" : "") });
  const err = h("div", { class: "error", role: "alert" });
  const submit = onSubmit ? h("button", { type: "submit", class: opts.danger ? "danger-fill" : "" }, submitLabel) : "";
  const form = h("form", { onsubmit: async (ev) => {
    ev.preventDefault();
    err.textContent = "";
    if (!onSubmit) { dlg.close(); return; }
    submit.disabled = true;
    try { if ((await onSubmit()) !== false) dlg.close(); } catch (e) { err.textContent = e.message + (e.hint ? " — " + e.hint : ""); }
    submit.disabled = false;
  } },
    h("header", { class: "modal-head" }, h("h2", {}, title),
      h("button", { type: "button", class: "ghost icon", title: t("close"), "aria-label": t("close"), onclick: () => dlg.close() }, icon("close"))),
    h("div", { class: "modal-body" }, body), err,
    h("footer", { class: "modal-foot" }, h("button", { type: "button", class: "ghost", onclick: () => dlg.close() }, onSubmit ? t("cancel") : t("close")), submit));
  dlg.append(form);
  dlg.addEventListener("close", () => dlg.remove());
  document.body.append(dlg);
  dlg.showModal();
  const first = dlg.querySelector(".modal-body input:not([type=checkbox]), .modal-body textarea, .modal-body select");
  if (first) first.focus();
  return dlg;
}

// field is a labelled form control with an optional hint below it.
function field(label, control, hint) {
  return h("label", { class: "field" }, h("span", { class: "label" }, label), control, hint ? h("span", { class: "hint" }, hint) : "");
}

// checklist is a group of checkboxes; .values() returns the checked ones.
function checklist(names, selected, label) {
  const el = h("div", { class: "checklist", role: "group", "aria-label": label },
    names.length ? names.map((n) => h("label", { class: "check" }, h("input", { type: "checkbox", value: n, checked: selected.includes(n) }), h("span", { class: "mono" }, n)))
      : h("span", { class: "muted" }, t("iam.nothing")));
  el.values = () => [...el.querySelectorAll("input:checked")].map((c) => c.value);
  return el;
}

function copyBtn(text) {
  return h("button", { type: "button", class: "ghost", onclick: async () => {
    try { await navigator.clipboard.writeText(text); toast(t("iam.copied")); } catch (e) { toast(t("iam.copyFailed"), true); }
  } }, t("users.copy"));
}

// secretDialog shows a new key pair once.
function secretDialog(accessKey, secretKey) {
  const row = (k, v) => h("tr", {}, h("th", {}, k), h("td", { class: "mono break" }, v), h("td", { class: "num" }, copyBtn(v)));
  modal(t("iam.keyTitle"), [h("p", { class: "notice" }, t("iam.keyOnce")),
    h("table", { class: "kv" }, h("tbody", {}, row(t("login.ak"), accessKey), row(t("login.sk"), secretKey)))]);
}

// randomSecret makes a secret key in the browser (40 letters and digits).
function randomSecret() {
  const abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
  let s = "";
  while (s.length < 40) {
    for (const b of crypto.getRandomValues(new Uint8Array(48))) if (b < 248 && s.length < 40) s += abc[b % 62];
  }
  return s;
}

const statusBadge = (st) => st === "disabled" ? h("span", { class: "badge" }, t("off")) : h("span", { class: "badge on" }, t("on"));
const badges = (list, cls) => (list || []).length ? list.map((x) => h("span", { class: "badge" + (cls ? " " + cls : "") }, x)) : h("span", { class: "muted" }, "—");

async function act(fn, msg) {
  try { await fn(); toast(msg || t("saved")); render(); } catch (e) { showErr(e); }
}

// ---------------------------------------------------------------- users and permissions

const IAM_TABS = [["", "iam.users"], ["groups", "iam.groups"], ["policies", "iam.policies"], ["keys", "iam.keys"]];

async function viewIAM(main, tab) {
  const admin = !!(me && me.admin);
  if (!admin) tab = "keys";
  main.append(pageHead(admin ? t("nav.users") : t("iam.keys"), admin ? t("iam.lead") : t("iam.leadSelf")));
  if (admin) {
    main.append(h("nav", { class: "tabs", "aria-label": t("nav.users") }, IAM_TABS.map(([k, label]) =>
      h("a", { href: "#/users" + (k ? "/" + k : ""), class: k === tab ? "active" : "", "aria-current": k === tab ? "page" : null }, t(label)))));
  }
  if (tab === "keys") return iamKeys(main, admin);
  const [u, g, p] = await Promise.all([adm("GET", "/users"), adm("GET", "/groups"), adm("GET", "/policies")]);
  const d = { users: u.users || [], groups: g.groups || [], policies: p.policies || [] };
  d.userNames = d.users.map((x) => x.accessKey);
  d.policyNames = d.policies.map((x) => x.name);
  if (tab === "groups") return iamGroups(main, d);
  if (tab === "policies") return iamPolicies(main, d);
  return iamUsers(main, d);
}

function tablePanel(heads, rows, emptyText) {
  if (!rows.length) return h("section", { class: "panel" }, h("p", { class: "muted" }, emptyText));
  return h("section", { class: "panel flush" }, h("table", {}, h("thead", {}, h("tr", {}, heads.map((x) => typeof x === "string" ? h("th", {}, x) : x), h("th", {}))), h("tbody", {}, rows)));
}

function iamUsers(main, d) {
  const groupsOf = (ak) => d.groups.filter((g) => (g.members || []).includes(ak)).map((g) => g.name);
  // setGroups changes the members of the groups whose membership differs.
  const setGroups = async (ak, want) => {
    for (const g of d.groups) {
      const has = (g.members || []).includes(ak), wants = want.includes(g.name);
      if (has === wants) continue;
      const members = wants ? [...(g.members || []), ak] : (g.members || []).filter((m) => m !== ak);
      await adm("PATCH", "/groups/" + enc(g.name), { members });
    }
  };
  const editor = (u) => {
    const pols = checklist(d.policyNames, u ? u.policies || [] : ["readwrite"], t("col.policies"));
    const grps = checklist(d.groups.map((g) => g.name), u ? groupsOf(u.accessKey) : [], t("iam.groups"));
    const ak = h("input", { type: "text", required: true, autocomplete: "off", spellcheck: "false" });
    modal(u ? t("iam.editUser", { name: u.accessKey }) : t("users.add"),
      [u ? "" : field(t("users.ak"), ak, t("iam.akHint")), field(t("col.policies"), pols, t("iam.policiesHint")), field(t("iam.groups"), grps)],
      u ? t("iam.save") : t("create.submit"), async () => {
        if (u) {
          await adm("PATCH", "/users/" + enc(u.accessKey), { policies: pols.values() });
          await setGroups(u.accessKey, grps.values());
          toast(t("saved")); render();
          return;
        }
        const created = await adm("POST", "/users", { accessKey: ak.value.trim(), policies: pols.values() });
        await setGroups(created.accessKey, grps.values());
        render();
        secretDialog(created.accessKey, created.secretKey);
      });
  };
  main.append(h("div", { class: "row toolbar" }, h("span", { class: "muted" }, t("iam.usersLead")), h("span", { class: "spacer" }),
    btn("plus", t("users.add"), { onclick: () => editor(null) })));
  main.append(tablePanel([t("col.user"), t("col.status"), t("col.policies"), h("th", { class: "hide-sm" }, t("iam.groups"))], d.users.map((u) => {
    const enabled = u.status !== "disabled";
    return h("tr", {},
      h("td", { class: "mono" }, u.accessKey), h("td", {}, statusBadge(u.status)), h("td", {}, badges(u.policies)),
      h("td", { class: "hide-sm" }, badges(groupsOf(u.accessKey))),
      h("td", { class: "num" }, h("div", { class: "row" },
        h("button", { class: "ghost", onclick: () => editor(u) }, t("iam.edit")),
        h("button", { class: "ghost", onclick: () => {
          if (!confirm(t("iam.confirmSecret", { name: u.accessKey }))) return;
          const sk = randomSecret();
          adm("PATCH", "/users/" + enc(u.accessKey), { secretKey: sk }).then(() => secretDialog(u.accessKey, sk), showErr);
        } }, t("iam.newSecret")),
        h("button", { class: "ghost", onclick: () => act(() => adm("PATCH", "/users/" + enc(u.accessKey), { status: enabled ? "disabled" : "enabled" })) },
          enabled ? t("users.disable") : t("users.enable")),
        h("button", { class: "danger", onclick: () => confirm(t("confirm.user", { name: u.accessKey })) &&
          act(() => adm("DELETE", "/users/" + enc(u.accessKey)), t("objects.deleted")) }, t("delete")))));
  }), t("users.none")));
}

function iamGroups(main, d) {
  const editor = (g) => {
    const name = h("input", { type: "text", required: true, autocomplete: "off", spellcheck: "false" });
    const members = checklist(d.userNames, g ? g.members || [] : [], t("iam.members"));
    const pols = checklist(d.policyNames, g ? g.policies || [] : [], t("col.policies"));
    modal(g ? t("iam.editGroup", { name: g.name }) : t("iam.addGroup"),
      [g ? "" : field(t("col.name"), name), field(t("iam.members"), members), field(t("col.policies"), pols, t("iam.groupPoliciesHint"))],
      g ? t("iam.save") : t("create.submit"), async () => {
        if (g) await adm("PATCH", "/groups/" + enc(g.name), { members: members.values(), policies: pols.values() });
        else await adm("POST", "/groups", { name: name.value.trim(), members: members.values(), policies: pols.values() });
        toast(t("saved")); render();
      });
  };
  main.append(h("div", { class: "row toolbar" }, h("span", { class: "muted" }, t("iam.groupsLead")), h("span", { class: "spacer" }),
    btn("plus", t("iam.addGroup"), { onclick: () => editor(null) })));
  main.append(tablePanel([t("col.name"), t("col.status"), t("iam.members"), t("col.policies")], d.groups.map((g) => {
    const enabled = g.status !== "disabled";
    return h("tr", {},
      h("td", { class: "mono" }, g.name), h("td", {}, statusBadge(g.status)), h("td", {}, badges(g.members)), h("td", {}, badges(g.policies)),
      h("td", { class: "num" }, h("div", { class: "row" },
        h("button", { class: "ghost", onclick: () => editor(g) }, t("iam.edit")),
        h("button", { class: "ghost", onclick: () => act(() => adm("PATCH", "/groups/" + enc(g.name), { status: enabled ? "disabled" : "enabled" })) },
          enabled ? t("users.disable") : t("users.enable")),
        h("button", { class: "danger", onclick: () => confirm(t("iam.confirmGroup", { name: g.name })) &&
          act(() => adm("DELETE", "/groups/" + enc(g.name)), t("objects.deleted")) }, t("delete")))));
  }), t("iam.noGroups")));
}

const POLICY_TEMPLATE = {
  Version: "2012-10-17",
  Statement: [{ Effect: "Allow", Action: ["s3:ListBucket", "s3:GetObject", "s3:PutObject"], Resource: ["arn:aws:s3:::BUCKET", "arn:aws:s3:::BUCKET/*"] }],
};

function iamPolicies(main, d) {
  const usedBy = (name) => [...d.users.filter((u) => (u.policies || []).includes(name)).map((u) => u.accessKey),
    ...d.groups.filter((g) => (g.policies || []).includes(name)).map((g) => g.name + " " + t("iam.groupMark"))];
  // editor edits policy p, or makes a new one starting from base.
  const editor = (p, base) => {
    const name = h("input", { type: "text", required: true, autocomplete: "off", spellcheck: "false", pattern: "[A-Za-z0-9_.+=,@\\-]+" });
    const readOnly = !!(p && p.builtin);
    const doc = h("textarea", { class: "mono code", rows: "18", spellcheck: "false", readonly: readOnly });
    doc.value = JSON.stringify(p ? p.document : base || POLICY_TEMPLATE, null, 2);
    modal(p ? t("iam.policyTitle", { name: p.name }) : t("iam.addPolicy"),
      [p ? "" : field(t("col.name"), name), field(t("iam.document"), doc, readOnly ? t("iam.builtinHint") : t("iam.documentHint"))],
      readOnly ? t("iam.copyAs") : t("iam.save"), readOnly ? async () => { setTimeout(() => editor(null, p.document)); } : async () => {
        let text = doc.value;
        try { text = JSON.stringify(JSON.parse(text)); } catch (e) { throw new Error(t("iam.badJSON", { e: e.message })); }
        await adm("PUT", "/policies/" + enc(p ? p.name : name.value.trim()), undefined, text);
        toast(t("saved")); render();
      }, { wide: true });
  };
  main.append(h("div", { class: "row toolbar" }, h("span", { class: "muted" }, t("iam.policiesLead")), h("span", { class: "spacer" }),
    btn("plus", t("iam.addPolicy"), { onclick: () => editor(null) })));
  main.append(tablePanel([t("col.name"), h("th", { class: "hide-sm" }, t("iam.usedBy"))], d.policies.map((p) => h("tr", {},
    h("td", {}, h("span", { class: "mono" }, p.name), " ", p.builtin ? h("span", { class: "badge" }, t("iam.builtin")) : ""),
    h("td", { class: "hide-sm" }, badges(usedBy(p.name))),
    h("td", { class: "num" }, h("div", { class: "row" },
      h("button", { class: "ghost", onclick: () => editor(p) }, p.builtin ? t("iam.view") : t("iam.edit")),
      p.builtin ? "" : h("button", { class: "danger", onclick: () => confirm(t("iam.confirmPolicy", { name: p.name })) &&
        act(() => adm("DELETE", "/policies/" + enc(p.name)), t("objects.deleted")) }, t("delete")))))), ""));
}

async function iamKeys(main, admin) {
  const [list, users] = await Promise.all([
    adm("GET", "/service-accounts" + (admin ? "" : "?parent=" + enc(me.user))),
    admin ? adm("GET", "/users") : Promise.resolve({ users: [] })]);
  const keys = list.serviceAccounts || [];
  const editor = () => {
    const owner = h("select", {}, h("option", { value: "" }, t("root")), (users.users || []).map((u) => h("option", { value: u.accessKey }, u.accessKey)));
    const name = h("input", { type: "text", maxlength: "64", autocomplete: "off" });
    const desc = h("input", { type: "text", maxlength: "256", autocomplete: "off" });
    const exp = h("input", { type: "date", min: new Date(Date.now() + 864e5).toISOString().slice(0, 10) });
    const pol = h("textarea", { class: "mono code", rows: "8", spellcheck: "false" });
    modal(t("iam.addKey"), [admin ? field(t("iam.owner"), owner, t("iam.ownerHint")) : "",
      field(t("col.name"), name), field(t("iam.description"), desc),
      field(t("iam.expires"), exp, t("iam.expiresHint")), field(t("iam.keyPolicy"), pol, t("iam.keyPolicyHint"))],
    t("create.submit"), async () => {
      const body = { name: name.value.trim(), description: desc.value.trim() };
      if (admin && owner.value) body.parent = owner.value;
      if (exp.value) body.expiration = new Date(exp.value + "T23:59:59").toISOString();
      if (pol.value.trim()) {
        try { body.policy = JSON.parse(pol.value); } catch (e) { throw new Error(t("iam.badJSON", { e: e.message })); }
      }
      const sa = await adm("POST", "/service-accounts", body);
      render();
      secretDialog(sa.accessKey, sa.secretKey);
    }, { wide: true });
  };
  main.append(h("div", { class: "row toolbar" }, h("span", { class: "muted" }, t(admin ? "iam.keysLead" : "iam.keysLeadSelf")), h("span", { class: "spacer" }),
    btn("plus", t("iam.addKey"), { onclick: editor })));
  main.append(tablePanel([t("login.ak"), admin ? t("iam.owner") : "", t("col.name"), t("col.status"), h("th", { class: "hide-sm" }, t("iam.expires"))].filter(Boolean),
    keys.map((k) => {
      const enabled = k.status !== "disabled";
      return h("tr", {},
        h("td", { class: "mono" }, k.accessKey), admin ? h("td", { class: "mono" }, k.parent) : "",
        h("td", {}, k.name || "", k.description ? h("div", { class: "muted" }, k.description) : ""),
        h("td", {}, statusBadge(k.status), k.policy ? h("span", { class: "badge warn", title: JSON.stringify(k.policy) }, t("iam.limited")) : ""),
        h("td", { class: "hide-sm" }, k.expiration ? fmtDate(k.expiration) : h("span", { class: "muted" }, t("iam.never"))),
        h("td", { class: "num" }, h("div", { class: "row" },
          h("button", { class: "ghost", onclick: () => act(() => adm("PATCH", "/service-accounts/" + enc(k.accessKey), { status: enabled ? "disabled" : "enabled" })) },
            enabled ? t("users.disable") : t("users.enable")),
          h("button", { class: "danger", onclick: () => confirm(t("iam.confirmKey", { name: k.accessKey })) &&
            act(() => adm("DELETE", "/service-accounts/" + enc(k.accessKey)), t("objects.deleted")) }, t("delete")))));
    }), t("iam.noKeys")));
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
      h("td", { class: "num nowrap" }, fmtSize(o.size)),
      h("td", { class: "hide-sm" }, fmtDate(o.modified)),
      h("td", { class: "hide-sm" }, Object.entries(o.tags || {}).map(([k, v]) => h("span", { class: "badge" }, k + "=" + v))),
      h("td", { class: "num nowrap" }, h("a", { href: "api/buckets/" + enc(o.bucket) + "/download?key=" + enc(o.key), download: "" }, t("download")))));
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
  const route = hash.startsWith("#/b/") || hash.startsWith("#/bs/") ? "buckets" : (hash.slice(2).split("/")[0] || "buckets");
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
    adm("GET", "/backup/requests").then((d) => {
      const n = (d.requests || []).filter((r) => !r.approved).length;
      const c = $("#topology-count");
      if (c) { c.textContent = String(n); c.hidden = n === 0; }
    }).catch(() => {});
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
  // Every render draws into a container of its own: a slower render that
  // finishes after the user moved on draws into a detached one, not on top.
  const main = h("div", { class: "view" });
  $("#main").replaceChildren(main);
  const hash = location.hash || "#/buckets";
  if (!me && hash !== "#/login") {
    try { me = await api("GET", "/session"); } catch (e) { if (e.status !== 401) showErr(e); go("#/login"); return; }
  }
  chrome(hash);
  $("#main").scrollTop = 0;
  try {
    if (hash === "#/login") { if (me) { go("#/buckets"); return; } viewLogin(main); }
    else if (hash.startsWith("#/bs/")) await viewBucketSettings(main, decodeURIComponent(hash.slice(5)));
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
    else if (hash === "#/topology") await viewTopology(main);
    else if (hash === "#/cluster") await viewCluster(main);
    else if (hash === "#/users" || hash.startsWith("#/users/")) await viewIAM(main, hash.slice(8));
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
