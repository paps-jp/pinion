# Error codes

S3 errors returned by Pinion. Codes are a stable contract. Each error carries an actionable `<Hint>` in the XML body and the `X-Pinion-Hint` header (handlers add request-specific hints where useful).

| Code | HTTP | Message | Hint |
|---|---|---|---|
| `AccessDenied` | Forbidden | Access Denied. | Sign the request with an access key that has the required permission, or allow anonymous access with a bucket policy. |
| `InvalidAccessKeyId` | Forbidden | The AWS Access Key Id you provided does not exist in our records. | Check PINION_ROOT_USER (or MINIO_ROOT_USER) on the server and the access key configured in your client. |
| `SignatureDoesNotMatch` | Forbidden | The request signature we calculated does not match the signature you provided. Check your key and signing method. | Check the secret key, make sure the client uses path-style addressing (or set PINION_DOMAIN for virtual-host style), and that no proxy rewrites the Host header or path. |
| `RequestTimeTooSkewed` | Forbidden | The difference between the request time and the server's time is too large. | The client clock differs from the server clock by more than 15 minutes; enable NTP time sync on both machines. |
| `AccessDenied` | Forbidden | Request has expired. | The presigned URL has expired; generate a new one with a longer expiry (max 7 days). |
| `AuthorizationHeaderMalformed` | BadRequest | The authorization header is malformed. | Use AWS Signature Version 4 (AWS4-HMAC-SHA256). |
| `AuthorizationQueryParametersError` | BadRequest | Error parsing the X-Amz-Credential parameter. | Regenerate the presigned URL with an S3 SDK. |
| `InvalidRequest` | BadRequest | The authorization mechanism you have provided is not supported. Please use AWS4-HMAC-SHA256. | Signature Version 2 and SigV4a are not supported; configure your client to use SigV4. |
| `InvalidRequest` | BadRequest | Missing required header for this request: x-amz-content-sha256. | Use an S3 SDK or set the x-amz-content-sha256 header (UNSIGNED-PAYLOAD is accepted). |
| `MissingContentLength` | LengthRequired | You must provide the Content-Length HTTP header. | Send Content-Length, or use aws-chunked encoding with x-amz-decoded-content-length. |
| `InvalidArgument` | BadRequest | Invalid Argument. |  |
| `InvalidPolicyDocument` | BadRequest | The content of the form does not meet the conditions specified in the policy document. | Check the policy's expiration (ISO 8601, e.g. 2026-12-31T23:59:59Z) and conditions. |
| `MalformedPOSTRequest` | BadRequest | The body of your POST request is not well-formed multipart/form-data. |  |
| `InvalidRetentionPeriod` | BadRequest | Default retention period must be a positive integer value. | Set Days or Years to a value of 1 or more. |
| `InvalidPart` | BadRequest | The requested partnumber is not satisfiable. | PartNumber must be between 1 and the object's number of parts. |
| `InvalidRequest` | BadRequest | Invalid Request. |  |
| `BucketQuotaExceeded` | BadRequest | The write would exceed the bucket quota. | Delete objects or raise the quota with `pinion quota set ALIAS/BUCKET --size SIZE`; `pinion quota info` shows the usage. |
| `TransformFailed` | InternalServerError | The transform plugin failed. | Check the plugin with `pinion plugin status ALIAS` and the server log. |
| `InvalidBucketName` | BadRequest | The specified bucket is not valid. | Bucket names must be 3-63 characters of lowercase letters, digits, '.' and '-', starting and ending with a letter or digit. |
| `KeyTooLongError` | BadRequest | Your key is too long. | Object keys must be valid UTF-8 and at most 1024 bytes. |
| `NoSuchBucket` | NotFound | The specified bucket does not exist. | Create it first, e.g. `pinion mb local/<bucket>` or set PINION_BUCKETS at startup. |
| `NoSuchKey` | NotFound | The specified key does not exist. |  |
| `NoSuchVersion` | NotFound | The specified version does not exist. | List the versions with ListObjectVersions (`pinion ls --versions`). |
| `NoSuchUpload` | NotFound | The specified multipart upload does not exist. The upload ID may be invalid, or the upload may have been aborted or completed. |  |
| `BucketAlreadyOwnedByYou` | Conflict | Your previous request to create the named bucket succeeded and you already own it. | Use `pinion mb --ignore-existing` to make bucket creation idempotent. |
| `BucketNotEmpty` | Conflict | The bucket you tried to delete is not empty. | Delete all objects first, e.g. `pinion rb --force local/<bucket>`. |
| `InvalidPart` | BadRequest | One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag. |  |
| `InvalidPartOrder` | BadRequest | The list of parts was not in ascending order. Parts must be ordered by part number. |  |
| `EntityTooSmall` | BadRequest | Your proposed upload is smaller than the minimum allowed object size. | Every part except the last must be at least 5 MiB. |
| `EntityTooLarge` | BadRequest | Your proposed upload exceeds the maximum allowed object size. | Single PUT is limited to 5 GiB; use multipart upload for larger objects. |
| `InvalidRange` | RequestedRangeNotSatisfiable | The requested range is not satisfiable. |  |
| `PreconditionFailed` | PreconditionFailed | At least one of the pre-conditions you specified did not hold. |  |
| `ConditionalRequestConflict` | Conflict | A conflicting operation occurred. If using PutObject you can retry the request. |  |
| `BadDigest` | BadRequest | The Content-MD5 you specified did not match what we received. | The body was modified in transit or the client computed a wrong digest; retry the upload. |
| `InvalidDigest` | BadRequest | The Content-MD5 you specified is not valid. |  |
| `XAmzContentSHA256Mismatch` | BadRequest | The provided 'x-amz-content-sha256' header does not match what was computed. |  |
| `IncompleteBody` | BadRequest | You did not provide the number of bytes specified by the Content-Length HTTP header. |  |
| `InvalidTag` | BadRequest | The tag provided was not a valid tag. | Objects can have at most 10 tags; keys are 1-128 and values 0-256 characters, and keys must be unique. |
| `MalformedXML` | BadRequest | The XML you provided was not well-formed or did not validate against our published schema. |  |
| `MetadataTooLarge` | BadRequest | Your metadata headers exceed the maximum allowed metadata size. | User metadata is limited to 2 KB. |
| `MethodNotAllowed` | MethodNotAllowed | The specified method is not allowed against this resource. |  |
| `NotImplemented` | NotImplemented | A header or query you provided implies functionality that is not implemented. | This feature is not available in this Pinion release yet; see docs/design-study.md for the roadmap. |
| `InternalError` | InternalServerError | We encountered an internal error. Please try again. | Check the server log for details. |
| `InvalidToken` | BadRequest | The provided token is malformed or otherwise invalid. | Request new temporary credentials (AssumeRole / AssumeRoleWithWebIdentity). |
| `ExpiredToken` | BadRequest | The provided token has expired. | Request new temporary credentials; they are valid for DurationSeconds only. |
| `ServiceUnavailable` | ServiceUnavailable | Not enough drives are online to serve the request (quorum lost). Please try again. | Check drive and node health with `pinion admin info` and bring failed drives back online. |
| `NoSuchBucketPolicy` | NotFound | The bucket policy does not exist. |  |
| `NoSuchCORSConfiguration` | NotFound | The CORS configuration does not exist. |  |
| `NoSuchLifecycleConfiguration` | NotFound | The lifecycle configuration does not exist. |  |
| `NoSuchTagSet` | NotFound | The TagSet does not exist. |  |
| `NoSuchWebsiteConfiguration` | NotFound | The specified bucket does not have a website configuration. |  |
| `ServerSideEncryptionConfigurationNotFoundError` | NotFound | The server side encryption configuration was not found. |  |
| `NoSuchObjectLockConfiguration` | NotFound | The specified object does not have a ObjectLock configuration. |  |
| `InvalidBucketState` | Conflict | The request is not valid with the current state of the bucket. |  |
| `AccessDenied` | Forbidden | Access Denied because object protected by object lock. | The version is under Object Lock retention or legal hold. GOVERNANCE retention can be bypassed with x-amz-bypass-governance-retention: true and s3:BypassGovernanceRetention; COMPLIANCE cannot. |
| `ObjectLockConfigurationNotFoundError` | NotFound | Object Lock configuration does not exist for this bucket. |  |
| `ReplicationConfigurationNotFoundError` | NotFound | The replication configuration was not found. |  |
| `MalformedPolicy` | BadRequest | Policy has invalid resource. | Bucket policies need a Principal in every statement and may only reference this bucket. |
| `AccessForbidden` | Forbidden | CORSResponse: This CORS request is not allowed. This is usually because the evalution of Origin, request method / Access-Control-Request-Method or Access-Control-Request-Headers are not whitelisted by the resource's CORS spec. | Configure CORS on the bucket (PutBucketCors), or start the server with PINION_CORS_ALLOW_ALL=1 for development. |

Admin API errors are JSON: `{"error":{"code","message","hint"}}` (codes: AccessDenied, NotFound, AlreadyExists, PolicyInUse, BuiltinPolicy, InvalidRequest, InvalidBackup, InvalidPassphrase, NoSuchBucket, MethodNotAllowed, NotImplemented, InternalError).
