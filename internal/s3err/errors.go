// SPDX-License-Identifier: MIT OR Apache-2.0

// Package s3err defines S3-compatible error codes together with
// machine-readable hints. Error codes are part of Pinion's public contract:
// never rename an existing code.
package s3err

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is an S3 API error. It is safe to return from any layer; the HTTP
// layer renders it as an S3 XML error document.
type Error struct {
	Code       string
	Message    string
	StatusCode int
	// Hint is a short, actionable English sentence for humans and AI agents.
	Hint string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// WithMessage returns a copy of e with a different message.
func (e *Error) WithMessage(format string, args ...any) *Error {
	c := *e
	c.Message = fmt.Sprintf(format, args...)
	return &c
}

// WithHint returns a copy of e with a different hint.
func (e *Error) WithHint(h string) *Error {
	c := *e
	c.Hint = h
	return &c
}

func def(code string, status int, msg, hint string) *Error {
	return &Error{Code: code, StatusCode: status, Message: msg, Hint: hint}
}

// Canonical error values. Use WithMessage/WithHint to customise.
var (
	AccessDenied = def("AccessDenied", http.StatusForbidden, "Access Denied.",
		"Sign the request with an access key that has the required permission, or allow anonymous access with a bucket policy.")
	InvalidAccessKeyID = def("InvalidAccessKeyId", http.StatusForbidden,
		"The AWS Access Key Id you provided does not exist in our records.",
		"Check PINION_ROOT_USER (or MINIO_ROOT_USER) on the server and the access key configured in your client.")
	SignatureDoesNotMatch = def("SignatureDoesNotMatch", http.StatusForbidden,
		"The request signature we calculated does not match the signature you provided. Check your key and signing method.",
		"Check the secret key, make sure the client uses path-style addressing (or set PINION_DOMAIN for virtual-host style), and that no proxy rewrites the Host header or path.")
	RequestTimeTooSkewed = def("RequestTimeTooSkewed", http.StatusForbidden,
		"The difference between the request time and the server's time is too large.",
		"The client clock differs from the server clock by more than 15 minutes; enable NTP time sync on both machines.")
	ExpiredPresignedRequest = def("AccessDenied", http.StatusForbidden, "Request has expired.",
		"The presigned URL has expired; generate a new one with a longer expiry (max 7 days).")
	AuthorizationHeaderMalformed = def("AuthorizationHeaderMalformed", http.StatusBadRequest,
		"The authorization header is malformed.", "Use AWS Signature Version 4 (AWS4-HMAC-SHA256).")
	AuthorizationQueryParametersError = def("AuthorizationQueryParametersError", http.StatusBadRequest,
		"Error parsing the X-Amz-Credential parameter.", "Regenerate the presigned URL with an S3 SDK.")
	SignatureVersionNotSupported = def("InvalidRequest", http.StatusBadRequest,
		"The authorization mechanism you have provided is not supported. Please use AWS4-HMAC-SHA256.",
		"Signature Version 2 and SigV4a are not supported; configure your client to use SigV4.")
	MissingSecurityHeader = def("InvalidRequest", http.StatusBadRequest,
		"Missing required header for this request: x-amz-content-sha256.",
		"Use an S3 SDK or set the x-amz-content-sha256 header (UNSIGNED-PAYLOAD is accepted).")
	MissingContentLength = def("MissingContentLength", http.StatusLengthRequired,
		"You must provide the Content-Length HTTP header.", "Send Content-Length, or use aws-chunked encoding with x-amz-decoded-content-length.")
	InvalidArgument       = def("InvalidArgument", http.StatusBadRequest, "Invalid Argument.", "")
	InvalidPolicyDocument = def("InvalidPolicyDocument", http.StatusBadRequest, "The content of the form does not meet the conditions specified in the policy document.",
		"Check the policy's expiration (ISO 8601, e.g. 2026-12-31T23:59:59Z) and conditions.")
	MalformedPOSTRequest   = def("MalformedPOSTRequest", http.StatusBadRequest, "The body of your POST request is not well-formed multipart/form-data.", "")
	InvalidRetentionPeriod = def("InvalidRetentionPeriod", http.StatusBadRequest, "Default retention period must be a positive integer value.",
		"Set Days or Years to a value of 1 or more.")
	InvalidPartNumber = def("InvalidPart", http.StatusBadRequest, "The requested partnumber is not satisfiable.",
		"PartNumber must be between 1 and the object's number of parts.")
	InvalidRequest      = def("InvalidRequest", http.StatusBadRequest, "Invalid Request.", "")
	InvalidStorageClass = def("InvalidStorageClass", http.StatusBadRequest, "The storage class you specified is not valid.",
		"Use STANDARD or the class of a pool (`pinion admin pool ls`); `pinion admin pool class` gives a pool a class.")
	BucketQuotaExceeded = def("BucketQuotaExceeded", http.StatusBadRequest, "The write would exceed the bucket quota.",
		"Delete objects or raise the quota with `pinion quota set ALIAS/BUCKET --size SIZE`; `pinion quota info` shows the usage.")
	TransformFailed = def("TransformFailed", http.StatusInternalServerError, "The transform plugin failed.",
		"Check the plugin with `pinion plugin status ALIAS` and the server log.")
	InvalidBucketName = def("InvalidBucketName", http.StatusBadRequest,
		"The specified bucket is not valid.",
		"Bucket names must be 3-63 characters of lowercase letters, digits, '.' and '-', starting and ending with a letter or digit.")
	KeyTooLong = def("KeyTooLongError", http.StatusBadRequest, "Your key is too long.",
		"Object keys must be valid UTF-8 and at most 1024 bytes.")
	NoSuchBucket = def("NoSuchBucket", http.StatusNotFound, "The specified bucket does not exist.",
		"Create it first, e.g. `pinion mb local/<bucket>` or set PINION_BUCKETS at startup.")
	NoSuchKey     = def("NoSuchKey", http.StatusNotFound, "The specified key does not exist.", "")
	NoSuchVersion = def("NoSuchVersion", http.StatusNotFound, "The specified version does not exist.",
		"List the versions with ListObjectVersions (`pinion ls --versions`).")
	NoSuchUpload = def("NoSuchUpload", http.StatusNotFound,
		"The specified multipart upload does not exist. The upload ID may be invalid, or the upload may have been aborted or completed.", "")
	BucketAlreadyOwnedByYou = def("BucketAlreadyOwnedByYou", http.StatusConflict,
		"Your previous request to create the named bucket succeeded and you already own it.",
		"Use `pinion mb --ignore-existing` to make bucket creation idempotent.")
	BucketNotEmpty = def("BucketNotEmpty", http.StatusConflict, "The bucket you tried to delete is not empty.",
		"Delete all objects first, e.g. `pinion rb --force local/<bucket>`.")
	InvalidPart = def("InvalidPart", http.StatusBadRequest,
		"One or more of the specified parts could not be found. The part may not have been uploaded, or the specified entity tag may not match the part's entity tag.", "")
	InvalidPartOrder = def("InvalidPartOrder", http.StatusBadRequest,
		"The list of parts was not in ascending order. Parts must be ordered by part number.", "")
	EntityTooSmall = def("EntityTooSmall", http.StatusBadRequest,
		"Your proposed upload is smaller than the minimum allowed object size.",
		"Every part except the last must be at least 5 MiB.")
	EntityTooLarge = def("EntityTooLarge", http.StatusBadRequest,
		"Your proposed upload exceeds the maximum allowed object size.",
		"Single PUT is limited to 5 GiB; use multipart upload for larger objects.")
	InvalidRange = def("InvalidRange", http.StatusRequestedRangeNotSatisfiable,
		"The requested range is not satisfiable.", "")
	PreconditionFailed = def("PreconditionFailed", http.StatusPreconditionFailed,
		"At least one of the pre-conditions you specified did not hold.", "")
	ConditionalRequestConflict = def("ConditionalRequestConflict", http.StatusConflict,
		"A conflicting operation occurred. If using PutObject you can retry the request.", "")
	BadDigest = def("BadDigest", http.StatusBadRequest,
		"The Content-MD5 you specified did not match what we received.",
		"The body was modified in transit or the client computed a wrong digest; retry the upload.")
	InvalidDigest         = def("InvalidDigest", http.StatusBadRequest, "The Content-MD5 you specified is not valid.", "")
	ContentSHA256Mismatch = def("XAmzContentSHA256Mismatch", http.StatusBadRequest,
		"The provided 'x-amz-content-sha256' header does not match what was computed.", "")
	IncompleteBody = def("IncompleteBody", http.StatusBadRequest,
		"You did not provide the number of bytes specified by the Content-Length HTTP header.", "")
	InvalidTag = def("InvalidTag", http.StatusBadRequest, "The tag provided was not a valid tag.",
		"Objects can have at most 10 tags; keys are 1-128 and values 0-256 characters, and keys must be unique.")
	MalformedXML = def("MalformedXML", http.StatusBadRequest,
		"The XML you provided was not well-formed or did not validate against our published schema.", "")
	MetadataTooLarge = def("MetadataTooLarge", http.StatusBadRequest,
		"Your metadata headers exceed the maximum allowed metadata size.", "User metadata is limited to 2 KB.")
	MethodNotAllowed = def("MethodNotAllowed", http.StatusMethodNotAllowed,
		"The specified method is not allowed against this resource.", "")
	NotImplemented = def("NotImplemented", http.StatusNotImplemented,
		"A header or query you provided implies functionality that is not implemented.",
		"This feature is not available in this Pinion release yet; see docs/design-study.md for the roadmap.")
	InternalError = def("InternalError", http.StatusInternalServerError,
		"We encountered an internal error. Please try again.", "Check the server log for details.")
	InvalidToken = def("InvalidToken", http.StatusBadRequest, "The provided token is malformed or otherwise invalid.",
		"Request new temporary credentials (AssumeRole / AssumeRoleWithWebIdentity).")
	ExpiredToken = def("ExpiredToken", http.StatusBadRequest, "The provided token has expired.",
		"Request new temporary credentials; they are valid for DurationSeconds only.")
	ServiceUnavailable = def("ServiceUnavailable", http.StatusServiceUnavailable,
		"Not enough drives are online to serve the request (quorum lost). Please try again.",
		"Check drive and node health with `pinion admin info` and bring failed drives back online.")

	NoSuchBucketPolicy                        = def("NoSuchBucketPolicy", http.StatusNotFound, "The bucket policy does not exist.", "")
	NoSuchCORSConfiguration                   = def("NoSuchCORSConfiguration", http.StatusNotFound, "The CORS configuration does not exist.", "")
	NoSuchLifecycleConfiguration              = def("NoSuchLifecycleConfiguration", http.StatusNotFound, "The lifecycle configuration does not exist.", "")
	NoSuchTagSet                              = def("NoSuchTagSet", http.StatusNotFound, "The TagSet does not exist.", "")
	NoSuchWebsiteConfiguration                = def("NoSuchWebsiteConfiguration", http.StatusNotFound, "The specified bucket does not have a website configuration.", "")
	ServerSideEncryptionConfigurationNotFound = def("ServerSideEncryptionConfigurationNotFoundError", http.StatusNotFound, "The server side encryption configuration was not found.", "")
	NoSuchObjectLockConfiguration             = def("NoSuchObjectLockConfiguration", http.StatusNotFound, "The specified object does not have a ObjectLock configuration.", "")
	InvalidBucketState                        = def("InvalidBucketState", http.StatusConflict, "The request is not valid with the current state of the bucket.", "")
	ObjectLocked                              = def("AccessDenied", http.StatusForbidden, "Access Denied because object protected by object lock.",
		"The version is under Object Lock retention or legal hold. GOVERNANCE retention can be bypassed with x-amz-bypass-governance-retention: true and s3:BypassGovernanceRetention; COMPLIANCE cannot.")
	ObjectLockConfigurationNotFound  = def("ObjectLockConfigurationNotFoundError", http.StatusNotFound, "Object Lock configuration does not exist for this bucket.", "")
	ReplicationConfigurationNotFound = def("ReplicationConfigurationNotFoundError", http.StatusNotFound, "The replication configuration was not found.", "")
)

// As extracts an *Error from err, or returns InternalError.
func As(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return InternalError
}
