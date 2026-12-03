// SPDX-License-Identifier: MIT OR Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/paps-jp/pinion/internal/client"
)

// Schema helpers.

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func intg(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }

// Object returns a JSON Schema object (for tools defined elsewhere).
func Object(props map[string]any, required ...string) map[string]any { return obj(props, required...) }

// DecodeArgs decodes tool arguments strictly.
func DecodeArgs(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// JSONText renders structured content as indented JSON.
func JSONText(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

// ReadTools returns the read-only tools for c.
func ReadTools(c *client.Client) []Tool {
	return []Tool{
		{Name: "list_buckets", Title: "List buckets", Description: "List all buckets.", ReadOnly: true, InputSchema: obj(map[string]any{}),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				bs, err := c.ListBuckets(ctx)
				if err != nil {
					return "", nil, err
				}
				out := map[string]any{"buckets": bs}
				return JSONText(out), out, nil
			}},
		{Name: "list_objects", Title: "List objects", ReadOnly: true,
			Description: "List objects and common prefixes in a bucket. Use delimiter \"/\" (default) to browse like folders, or \"\" for a flat listing.",
			InputSchema: obj(map[string]any{"bucket": str("Bucket name"), "prefix": str("Key prefix"), "delimiter": str("Delimiter (default /)"),
				"max": intg("Maximum entries (default 100, at most 1000)")}, "bucket"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Prefix string
					Delimiter      *string
					Max            int
				}
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				delim := "/"
				if in.Delimiter != nil {
					delim = *in.Delimiter
				}
				if in.Max <= 0 || in.Max > 1000 {
					in.Max = 100
				}
				var objs []client.Object
				var prefixes []string
				truncated := false
				stop := errors.New("stop")
				err := c.List(ctx, in.Bucket, in.Prefix, delim, func(p client.ListPage) error {
					prefixes = append(prefixes, p.Prefixes...)
					for _, o := range p.Objects {
						if len(objs)+len(prefixes) >= in.Max {
							truncated = true
							return stop
						}
						objs = append(objs, o)
					}
					return nil
				})
				if err != nil && !errors.Is(err, stop) {
					return "", nil, err
				}
				out := map[string]any{"objects": objs, "prefixes": prefixes, "truncated": truncated}
				return JSONText(out), out, nil
			}},
		{Name: "search_objects", Title: "Search objects by metadata and contents", ReadOnly: true,
			Description: "Find objects by key, size, age, content type, user metadata and tags, across one or all buckets. " +
				"`text:WORD` (or `text:\"two words\"`) finds objects whose contents hold the words, in buckets where text search is enabled; combine it with the other terms (`text:invoice AND modified<30d`). " +
				"Query examples: `tag.project=x AND size>1GB AND modified<7d`, `key^logs/ type~text/*`, `meta.owner~\"a*\" OR tag.tier=hot`, `NOT tag.reviewed=yes`. " +
				"Operators: = != > >= < <= ~ (glob) ^ (prefix) : (contains). modified<7d means newer than 7 days; sizes use KB/MB/GB (1000) or KiB/MiB/GiB (1024).",
			InputSchema: obj(map[string]any{"query": str("Search query"), "bucket": str("Bucket (omit to search every bucket you may list)"),
				"limit": intg("Maximum matches (default 50, at most 1000)"), "after": str("Cursor from a previous truncated result"),
				"sort":      str("relevance (default when every match must hold one text: term; results carry snippets of the contents) or key"),
				"perObject": intg("Bundles (JSON Lines objects holding many documents): matching documents listed per object (default 10)"),
				"perGroup":  intg("Bundles: at most this many documents of one group, such as a site (default: no limit)")}, "query"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Query, Bucket, After, Sort string
					Limit, PerObject, PerGroup int
				}
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				if in.Limit <= 0 || in.Limit > 1000 {
					in.Limit = 50
				}
				so := client.SearchOptions{Sort: in.Sort, PerObject: min(max(in.PerObject, 0), 1000), PerGroup: min(max(in.PerGroup, 0), 100000)}
				res, err := c.SearchWith(ctx, in.Bucket, in.Query, in.Limit, in.After, so)
				if err != nil {
					return "", nil, err
				}
				return JSONText(res), res, nil
			}},
		{Name: "count_documents", Title: "Count documents by day and group", ReadOnly: true,
			Description: "Count the documents of a bucket with text search: the lines of bundles (JSON Lines objects holding many documents) and one per other object. " +
				"Optionally only those holding a text: term (`text:invoice`), within a time range, split by day (in a time zone) and/or group (a site, say). " +
				"Needs s3:ListBucket on the bucket and s3:GetObject on all of its objects.",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "query": str("Empty (every document) or one text: term"),
				"from": str("Start, inclusive (RFC 3339)"), "to": str("End, exclusive (RFC 3339)"),
				"by":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"day", "group"}}, "description": "Split by day and/or group"},
				"tz":     str("Time zone of days (IANA, such as Asia/Tokyo; default UTC)"),
				"verify": map[string]any{"type": "boolean", "description": "Check each document against its text (slower, exact)"},
				"dedupe": map[string]any{"type": "boolean", "description": "Count a document key once in each row"},
				"limit":  intg("Maximum rows (default 1000)")}, "bucket"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Query, TZ string
					From, To          time.Time
					By                []string
					Verify, Dedupe    bool
					Limit             int
				}
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				res, err := c.Count(ctx, client.CountRequest{Bucket: in.Bucket, Q: in.Query, From: in.From, To: in.To, By: in.By, TZ: in.TZ,
					Verify: in.Verify, Limit: in.Limit, Dedupe: in.Dedupe})
				if err != nil {
					return "", nil, err
				}
				return JSONText(res), res, nil
			}},
		{Name: "stat_object", Title: "Object metadata", Description: "Show size, ETag, content type, metadata and tag count of an object.", ReadOnly: true,
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key")}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct{ Bucket, Key string }
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				oi, err := c.Stat(ctx, in.Bucket, in.Key)
				if err != nil {
					return "", nil, err
				}
				return JSONText(oi), oi, nil
			}},
		{Name: "get_object_text", Title: "Read a text object", ReadOnly: true,
			Description: "Read a UTF-8 text object (at most maxBytes, default 64 KiB, limit 1 MiB). Binary objects are refused.",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "maxBytes": intg("Maximum bytes to return")}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Key string
					MaxBytes    int
				}
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				if in.MaxBytes <= 0 || in.MaxBytes > 1<<20 {
					in.MaxBytes = 64 << 10
				}
				rc, oi, err := c.Get(ctx, in.Bucket, in.Key)
				if err != nil {
					return "", nil, err
				}
				defer rc.Close()
				b, err := io.ReadAll(io.LimitReader(rc, int64(in.MaxBytes)))
				if err != nil {
					return "", nil, err
				}
				if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
					return "", nil, fmt.Errorf("%s/%s is not UTF-8 text (%s, %d bytes); use presign_get to download it", in.Bucket, in.Key, oi.ContentType, oi.Size)
				}
				suffix := ""
				if int64(len(b)) < oi.Size {
					suffix = fmt.Sprintf("\n\n[truncated: %d of %d bytes]", len(b), oi.Size)
				}
				return string(b) + suffix, nil, nil
			}},
		{Name: "list_versions", Title: "List object versions", Description: "List versions and delete markers under a prefix (versioned buckets).", ReadOnly: true,
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "prefix": str("Key prefix")}, "bucket"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct{ Bucket, Prefix string }
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				var vs []client.Version
				err := c.ListVersions(ctx, in.Bucket, in.Prefix, func(v client.Version) error {
					if len(vs) < 1000 {
						vs = append(vs, v)
					}
					return nil
				})
				if err != nil {
					return "", nil, err
				}
				out := map[string]any{"versions": vs}
				return JSONText(out), out, nil
			}},
		{Name: "presign_get", Title: "Presigned download URL", ReadOnly: true,
			Description: "Create a time-limited download URL for an object (default 1 hour, at most 7 days). Anyone with the URL can download the object until it expires.",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "expiresSeconds": intg("Lifetime in seconds")}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Key    string
					ExpiresSeconds int
				}
				if err := DecodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				if _, err := c.Stat(ctx, in.Bucket, in.Key); err != nil {
					return "", nil, err
				}
				d := time.Duration(in.ExpiresSeconds) * time.Second
				if d <= 0 {
					d = time.Hour
				}
				u := c.PresignGet(in.Bucket, in.Key, d)
				return u, map[string]any{"url": u, "expiresAt": time.Now().Add(d).UTC()}, nil
			}},
		{Name: "server_status", Title: "Server status", Description: "Server version, protection level and buckets (needs admin:ServerInfo).", ReadOnly: true,
			InputSchema: obj(map[string]any{}),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var info map[string]any
				if err := c.Admin(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
					return "", nil, err
				}
				return JSONText(info), info, nil
			}},
	}
}

// WriteOp is a write tool. Agents never run it directly: the call records
// a plan that a person approves, and the server then runs Exec with the
// agent's own credentials.
type WriteOp struct {
	Name, Title, Description string
	InputSchema              map[string]any
	Destructive              bool
	// Plan validates the arguments and describes the effect (read-only).
	Plan func(ctx context.Context, c *client.Client, args json.RawMessage) (string, error)
	// Exec performs the operation.
	Exec func(ctx context.Context, c *client.Client, args json.RawMessage) (string, error)
}

type putTextArgs struct{ Bucket, Key, Text, ContentType string }

func describeExisting(ctx context.Context, c *client.Client, bucket, key string) string {
	oi, err := c.Stat(ctx, bucket, key)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(" (replaces the current %d-byte version from %s)", oi.Size, oi.LastModified.UTC().Format(time.RFC3339))
}

// WriteOps are the write tools.
var WriteOps = []WriteOp{
	{Name: "put_object_text", Title: "Write a text object", Description: "Create or overwrite a UTF-8 text object (at most 1 MiB).",
		InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "text": str("Content"), "contentType": str("Content type (default text/plain; charset=utf-8)")}, "bucket", "key", "text"),
		Plan: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in putTextArgs
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if len(in.Text) > 1<<20 {
				return "", errors.New("text is larger than 1 MiB")
			}
			if _, err := c.Versioning(ctx, in.Bucket); err != nil {
				return "", err
			}
			return fmt.Sprintf("Write %d bytes of text to %s/%s%s.", len(in.Text), in.Bucket, in.Key, describeExisting(ctx, c, in.Bucket, in.Key)), nil
		},
		Exec: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in putTextArgs
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if in.ContentType == "" {
				in.ContentType = "text/plain; charset=utf-8"
			}
			res, err := c.PutObject(ctx, in.Bucket, in.Key, strings.NewReader(in.Text), int64(len(in.Text)), client.PutOptions{ContentType: in.ContentType})
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Wrote %s/%s (%d bytes, ETag %s).", in.Bucket, in.Key, len(in.Text), res.ETag), nil
		}},
	{Name: "delete_object", Title: "Delete an object", Destructive: true,
		Description: "Delete an object. In buckets with the trash enabled the data stays recoverable (pinion restore).",
		InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key")}, "bucket", "key"),
		Plan: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct{ Bucket, Key string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			oi, err := c.Stat(ctx, in.Bucket, in.Key)
			if err != nil {
				return "", err
			}
			v, _ := c.Versioning(ctx, in.Bucket)
			note := " It cannot be undone (the bucket is not versioned)."
			if v == "Enabled" {
				note = " Older versions stay (versioned bucket): pinion restore can bring it back."
			}
			return fmt.Sprintf("Delete %s/%s (%d bytes, modified %s).%s", in.Bucket, in.Key, oi.Size, oi.LastModified.UTC().Format(time.RFC3339), note), nil
		},
		Exec: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct{ Bucket, Key string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if err := c.Delete(ctx, in.Bucket, in.Key); err != nil {
				return "", err
			}
			return fmt.Sprintf("Deleted %s/%s.", in.Bucket, in.Key), nil
		}},
	{Name: "copy_object", Title: "Copy an object", Description: "Copy an object (server side) to another key or bucket.",
		InputSchema: obj(map[string]any{"sourceBucket": str("Source bucket"), "sourceKey": str("Source key"), "bucket": str("Destination bucket"), "key": str("Destination key")},
			"sourceBucket", "sourceKey", "bucket", "key"),
		Plan: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct{ SourceBucket, SourceKey, Bucket, Key string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			oi, err := c.Stat(ctx, in.SourceBucket, in.SourceKey)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Copy %s/%s (%d bytes) to %s/%s%s.", in.SourceBucket, in.SourceKey, oi.Size, in.Bucket, in.Key, describeExisting(ctx, c, in.Bucket, in.Key)), nil
		},
		Exec: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct{ SourceBucket, SourceKey, Bucket, Key string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if err := c.Copy(ctx, in.SourceBucket, in.SourceKey, in.Bucket, in.Key); err != nil {
				return "", err
			}
			return fmt.Sprintf("Copied %s/%s to %s/%s.", in.SourceBucket, in.SourceKey, in.Bucket, in.Key), nil
		}},
	{Name: "set_object_tags", Title: "Set object tags", Description: "Replace the tags of an object (at most 10 tags).",
		InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"),
			"tags": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Tag set"}}, "bucket", "key", "tags"),
		Plan: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct {
				Bucket, Key string
				Tags        map[string]string
			}
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if len(in.Tags) > 10 {
				return "", errors.New("at most 10 tags")
			}
			old, err := c.GetTags(ctx, in.Bucket, in.Key)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Replace the tags of %s/%s: %v -> %v.", in.Bucket, in.Key, old, in.Tags), nil
		},
		Exec: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct {
				Bucket, Key string
				Tags        map[string]string
			}
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if err := c.PutTags(ctx, in.Bucket, in.Key, in.Tags); err != nil {
				return "", err
			}
			return fmt.Sprintf("Tagged %s/%s.", in.Bucket, in.Key), nil
		}},
	{Name: "create_bucket", Title: "Create a bucket", Description: "Create a bucket.",
		InputSchema: obj(map[string]any{"bucket": str("Bucket name (3-63 lowercase letters, digits, '.', '-')")}, "bucket"),
		Plan: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct{ Bucket string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if _, err := c.Versioning(ctx, in.Bucket); err == nil {
				return "", fmt.Errorf("bucket %s already exists", in.Bucket)
			}
			return fmt.Sprintf("Create the bucket %s.", in.Bucket), nil
		},
		Exec: func(ctx context.Context, c *client.Client, raw json.RawMessage) (string, error) {
			var in struct{ Bucket string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", err
			}
			if err := c.MakeBucket(ctx, in.Bucket); err != nil {
				return "", err
			}
			return "Created bucket " + in.Bucket + ".", nil
		}},
}

// FindWriteOp returns a write tool by name.
func FindWriteOp(name string) (*WriteOp, bool) {
	for i := range WriteOps {
		if WriteOps[i].Name == name {
			return &WriteOps[i], true
		}
	}
	return nil, false
}

// GatedTools returns the write tools in their approval form: a call
// records the plan on the server and returns the approval ID.
func GatedTools(c *client.Client, agentSession string) []Tool {
	var out []Tool
	for _, op := range WriteOps {
		out = append(out, Tool{Name: op.Name, Title: op.Title, Destructive: op.Destructive, InputSchema: op.InputSchema,
			Description: op.Description + " Needs a person's approval: the call returns an approval ID and runs only after someone approves it (pinion mcp approve, the console's Approvals page or the admin API). Check the outcome with approval_status.",
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				a, err := c.RequestApproval(ctx, op.Name, raw, agentSession)
				if err != nil {
					return "", nil, err
				}
				text := fmt.Sprintf("Approval required (%s, expires %s): %s\nAsk a person to approve it, for example with `pinion mcp approve ALIAS %s`, then call approval_status with this ID. Do not retry the call.",
					a.ID, a.Expires.Format(time.RFC3339), a.Summary, a.ID)
				return text, a, nil
			}})
	}
	out = append(out, Tool{Name: "approval_status", Title: "Approval status", ReadOnly: true,
		Description: "Show the state of an approval request (pending, approved, rejected, expired, done or failed) and the result once it ran.",
		InputSchema: obj(map[string]any{"id": str("Approval ID (apr-...)")}, "id"),
		Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
			var in struct{ ID string }
			if err := DecodeArgs(raw, &in); err != nil {
				return "", nil, err
			}
			a, err := c.GetApproval(ctx, in.ID)
			if err != nil {
				return "", nil, err
			}
			return JSONText(a), a, nil
		}})
	return out
}

// DirectTools returns the write tools without approval (development
// servers only: pinion mcp --no-approval).
func DirectTools(c *client.Client) []Tool {
	var out []Tool
	for _, op := range WriteOps {
		out = append(out, Tool{Name: op.Name, Title: op.Title, Destructive: op.Destructive, InputSchema: op.InputSchema,
			Description: op.Description + " (Runs immediately: approvals are off on this development server.)",
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				if _, err := op.Plan(ctx, c, raw); err != nil {
					return "", nil, err
				}
				res, err := op.Exec(ctx, c, raw)
				return res, nil, err
			}})
	}
	return out
}
