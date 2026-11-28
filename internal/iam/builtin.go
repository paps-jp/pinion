// SPDX-License-Identifier: MIT OR Apache-2.0

package iam

// Built-in named policies. The first four use MinIO's names so existing
// automation keeps working; agent-* are Pinion templates for AI agents
// (docs/design-study.md §8.1).
var builtinPolicies = map[string]string{
	"readwrite": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::*"]}]}`,
	"readonly": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetBucketLocation","s3:GetObject",
		"s3:GetObjectVersion","s3:GetObjectTagging","s3:ListBucket","s3:ListBucketVersions","s3:ListAllMyBuckets"],"Resource":["arn:aws:s3:::*"]}]}`,
	"writeonly":    `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:PutObject"],"Resource":["arn:aws:s3:::*"]}]}`,
	"consoleAdmin": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["admin:*","s3:*"],"Resource":["arn:aws:s3:::*","arn:pinion:admin:::*"]}]}`,
	"diagnostics":  `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["admin:ServerInfo"],"Resource":["arn:pinion:admin:::*"]}]}`,
	// Read anything, change nothing.
	"agent-readonly": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:Get*","s3:List*"],"Resource":["arn:aws:s3:::*"]},
		{"Effect":"Deny","Action":["s3:Delete*","s3:Put*","s3:Abort*","s3:Restore*"],"Resource":["arn:aws:s3:::*"]}]}`,
	// Read anything; write only below agents/<own name>/ in any bucket; never delete.
	"agent-sandbox": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:Get*","s3:List*"],"Resource":["arn:aws:s3:::*"]},
		{"Effect":"Allow","Action":["s3:PutObject","s3:PutObjectTagging","s3:AbortMultipartUpload"],"Resource":["arn:aws:s3:::*/agents/${aws:username}/*"]},
		{"Effect":"Deny","Action":["s3:Delete*"],"Resource":["arn:aws:s3:::*"]}]}`,
}

// BuiltinNames lists the built-in policy names.
func BuiltinNames() []string {
	return []string{"readwrite", "readonly", "writeonly", "consoleAdmin", "diagnostics", "agent-readonly", "agent-sandbox"}
}
