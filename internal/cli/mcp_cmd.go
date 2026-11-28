// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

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
	"github.com/paps-jp/pinion/internal/mcp"
	"github.com/paps-jp/pinion/internal/version"
)

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func intg(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }

// runMCP serves the Model Context Protocol over stdio for one alias.
func runMCP(a *App, args []string) error {
	fl := newFlags()
	allowWrite := fl.Bool("allow-write")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("expected `pinion mcp ALIAS [--allow-write]` (configure it as a stdio MCP server in your AI client)")
	}
	t, err := a.parseTarget(pos[0], true)
	if err != nil {
		return err
	}
	if t.Bucket != "" {
		return usagef("expected ALIAS, got %q", pos[0])
	}
	s := &mcp.Server{Name: "pinion", Version: version.Version, Tools: a.mcpTools(t, *allowWrite),
		Instructions: "Tools for the Pinion S3 object storage at " + t.c.Endpoint.String() + ". " +
			map[bool]string{true: "Writes are enabled; deletes need confirm=true.", false: "Read-only: no tool can change data."}[*allowWrite]}
	return s.Serve(a.Ctx, a.Stdin, a.Stdout)
}

func decodeArgs(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func jsonText(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func (a *App) mcpTools(t target, allowWrite bool) []mcp.Tool {
	c := t.c
	tools := []mcp.Tool{
		{Name: "list_buckets", Title: "List buckets", Description: "List all buckets.", ReadOnly: true, InputSchema: obj(map[string]any{}),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				bs, err := c.ListBuckets(ctx)
				if err != nil {
					return "", nil, err
				}
				out := map[string]any{"buckets": bs}
				return jsonText(out), out, nil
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
				if err := decodeArgs(raw, &in); err != nil {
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
				return jsonText(out), out, nil
			}},
		{Name: "stat_object", Title: "Object metadata", Description: "Show size, ETag, content type, metadata and tag count of an object.", ReadOnly: true,
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key")}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct{ Bucket, Key string }
				if err := decodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				oi, err := c.Stat(ctx, in.Bucket, in.Key)
				if err != nil {
					return "", nil, err
				}
				return jsonText(oi), oi, nil
			}},
		{Name: "get_object_text", Title: "Read a text object", ReadOnly: true,
			Description: "Read a UTF-8 text object (at most maxBytes, default 64 KiB, limit 1 MiB). Binary objects are refused.",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "maxBytes": intg("Maximum bytes to return")}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Key string
					MaxBytes    int
				}
				if err := decodeArgs(raw, &in); err != nil {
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
				if err := decodeArgs(raw, &in); err != nil {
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
				return jsonText(out), out, nil
			}},
		{Name: "presign_get", Title: "Presigned download URL", ReadOnly: true,
			Description: "Create a time-limited download URL for an object (default 1 hour, at most 7 days). Anyone with the URL can download the object until it expires.",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "expiresSeconds": intg("Lifetime in seconds")}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Key    string
					ExpiresSeconds int
				}
				if err := decodeArgs(raw, &in); err != nil {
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
				return jsonText(info), info, nil
			}},
		{Name: "doctor", Title: "Diagnose", Description: "Run connectivity, clock, TLS, auth and protection checks with hints.", ReadOnly: true,
			InputSchema: obj(map[string]any{}),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var checks []check
				a.remoteChecks(t.Alias, func(c check) { checks = append(checks, c) })
				var b strings.Builder
				for _, ch := range checks {
					fmt.Fprintf(&b, "[%s] %s: %s", ch.Status, ch.Name, ch.Message)
					if ch.Hint != "" && ch.Status != "ok" {
						fmt.Fprintf(&b, " (hint: %s)", ch.Hint)
					}
					b.WriteByte('\n')
				}
				return b.String(), map[string]any{"checks": checks}, nil
			}},
	}
	if !allowWrite {
		return tools
	}
	return append(tools,
		mcp.Tool{Name: "put_object_text", Title: "Write a text object", Description: "Create or overwrite a UTF-8 text object (at most 1 MiB).",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "text": str("Content"), "contentType": str("Content type (default text/plain; charset=utf-8)")}, "bucket", "key", "text"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct{ Bucket, Key, Text, ContentType string }
				if err := decodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				if len(in.Text) > 1<<20 {
					return "", nil, errors.New("text is larger than 1 MiB")
				}
				if in.ContentType == "" {
					in.ContentType = "text/plain; charset=utf-8"
				}
				res, err := c.PutObject(ctx, in.Bucket, in.Key, strings.NewReader(in.Text), int64(len(in.Text)), client.PutOptions{ContentType: in.ContentType})
				if err != nil {
					return "", nil, err
				}
				return fmt.Sprintf("Wrote %s/%s (%d bytes, ETag %s).", in.Bucket, in.Key, len(in.Text), res.ETag), map[string]any{"etag": res.ETag}, nil
			}},
		mcp.Tool{Name: "delete_object", Title: "Delete an object", Destructive: true,
			Description: "Delete an object. Without confirm=true this is a dry run that only reports what would be deleted. In buckets with the trash enabled the data stays recoverable (pinion restore).",
			InputSchema: obj(map[string]any{"bucket": str("Bucket"), "key": str("Object key"), "confirm": map[string]any{"type": "boolean", "description": "Set true to really delete"}}, "bucket", "key"),
			Call: func(ctx context.Context, raw json.RawMessage) (string, any, error) {
				var in struct {
					Bucket, Key string
					Confirm     bool
				}
				if err := decodeArgs(raw, &in); err != nil {
					return "", nil, err
				}
				oi, err := c.Stat(ctx, in.Bucket, in.Key)
				if err != nil {
					return "", nil, err
				}
				if !in.Confirm {
					return fmt.Sprintf("Dry run: would delete %s/%s (%d bytes). Call again with confirm=true to delete.", in.Bucket, in.Key, oi.Size),
						map[string]any{"dryRun": true}, nil
				}
				if err := c.Delete(ctx, in.Bucket, in.Key); err != nil {
					return "", nil, err
				}
				return fmt.Sprintf("Deleted %s/%s.", in.Bucket, in.Key), map[string]any{"dryRun": false}, nil
			}},
	)
}
