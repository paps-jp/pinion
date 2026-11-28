# S3 互換性（ceph/s3-tests）

Pinion の S3 互換性は、Ceph プロジェクトの [s3-tests](https://github.com/ceph/s3-tests)（`s3tests/functional/test_s3.py`）で測っています。手元で再現するには `scripts/s3-tests.sh` を実行します（Docker を使い、結果は `s3-tests-results/` に出ます）。

## 結果（v1.0.0-rc.1、2026-11-29）

| 項目 | 件数 |
|---|---|
| 対象のテスト | 593（ほかに 2 件はスキップ、243 件は対象外のマーカー） |
| **通過** | **423（71.3%）** |
| 失敗 | 170 |
| 対応しない方針の機能（ACL・Signature V2・アクセスログ）を除いた通過率 | **80.9%**（423 / 523） |

P2 の作業の中で 270 件 → 423 件に増えました。直したものは、ListObjectVersions の `VersionId`、DeleteObjects のエラーの `VersionId`、メタデータのヘッダー名（小文字）、CompleteMultipartUpload の再送、存在しないバケットへの 404、POST Object、バケットのタグ、バケットポリシーの条件キー、Object Lock のモード変更の規則と保持期限の精度、いくつかのエラーコードです。

- AWS 自身が通らないテスト（`fails_on_aws`）と、Pinion が対応していない機能（ライフサイクルの期限切れの即時実行と Transition、クラウドへの移行、RGW 固有の SSE-S3）は対象から外しています。
- SSE-C を平文の HTTP で試すため、テスト用のサーバーは `PINION_SSEC_INSECURE=1` で起動しています（本番では HTTPS が必須です）。

## 通らないテストの内訳

| 分類 | 件数 | 内容 |
|---|---|---|
| ACL | 63 | `PutBucketAcl`・`PutObjectAcl`、canned ACL、所有者の表示名（下の「対応しない方針のもの」） |
| SSE・KMS | 37 | 多くはバケットポリシーと ACL を組み合わせたもの、SSE-KMS の鍵 ID を省いたときの扱い、読み出し時の SSE ヘッダーの検査の違い |
| バケットポリシーの条件 | 23 | ACL に関する条件キー（`s3:x-amz-acl`、`s3:x-amz-grant-*`）、`NotPrincipal`、一部の演算子 |
| その他 | 14 | 非 ASCII のメタデータの符号化、`encoding-type` の細部、`BucketAlreadyOwnedByYou` と `BucketAlreadyExists` の使い分け（AWS のリージョンで異なる）など |
| チェックサム | 9 | 合成チェックサムの一部の形式 |
| POST Object | 6 | 匿名のアップロード（バケットの ACL で書き込みを許す前提のもの） |
| バージョニング・マルチパート・ライフサイクル | 11 | ACL・アクセスログを前提にしたものと、エラーコードの違い |
| Signature V2・アクセスログ | 7 | 対応しない方針 |

### 対応しない方針のもの

| 項目 | 理由と代わりの方法 |
|---|---|
| ACL（`private` 以外の付与、所有者の表示名） | AWS も新しいバケットでは ACL を無効にしています（Object Ownership の既定値）。アクセスの制御はバケットポリシーと IAM ポリシーで行います |
| Signature Version 2 | 2019 年以降の AWS では使えません。POST Object のポリシーの署名だけは、フォームを作る既存のライブラリのために V2 も受け付けます |
| バケットのアクセスログ（`PutBucketLogging`） | 監査ログは OpenTelemetry（OTLP）で出します |
| RGW 固有の挙動（テナント、RGW 独自のヘッダーやエラー） | Ceph RGW の拡張で、S3 にはありません |

### 今後対応を検討するもの

- バケットポリシーの一部の条件キー（ACL 関連）と、ポリシー文書の検証の細部
- 一部のエラーコードの違い（AWS と RGW で返すコードが異なり、テストが RGW に合わせているもの）

## そのほかの互換性の確認

- AWS SDK for Go v2、minio-go、boto3 による統合テスト（`internal/s3`、CI で 1・4・8 ドライブ構成）
- STS（minio-go と AWS SDK の一時的な認証情報）、SSE（SSE-S3・SSE-KMS・SSE-C）、Object Lock、レプリケーション（Pinion どうしと実際の MinIO）
- 本物の Kafka 3.9、NATS 2.10、OpenTelemetry Collector との通知とテレメトリーの相互接続
