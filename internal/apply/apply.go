// SPDX-License-Identifier: MIT OR Apache-2.0

// Package apply implements `pinion apply` / `pinion diff`: declarative,
// idempotent configuration of buckets, policies, users and groups from a
// pinion.yaml (or JSON) file. Only what the file mentions is managed;
// nothing is deleted that the file does not name.
package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/search"
	"github.com/paps-jp/pinion/internal/yamlite"
)

// File is the pinion.yaml schema (docs/schema/pinion.schema.json).
type File struct {
	Version  int      `json:"version"`
	Buckets  []Bucket `json:"buckets,omitempty"`
	Policies []Policy `json:"policies,omitempty"`
	Users    []User   `json:"users,omitempty"`
	Groups   []Group  `json:"groups,omitempty"`
}

// Bucket describes a bucket. Nil fields are left unmanaged.
type Bucket struct {
	Name       string `json:"name"`
	Versioning string `json:"versioning,omitempty"` // enabled | suspended
	Trash      string `json:"trash,omitempty"`      // e.g. 7d
	// Lock enables Object Lock with a default retention, e.g.
	// "governance:30d" or "compliance:1y" (WORM; cannot be turned off).
	Lock      string           `json:"lock,omitempty"`
	Lifecycle *[]LifecycleRule `json:"lifecycle,omitempty"`
	CORS      *[]CORSRule      `json:"cors,omitempty"`
	// Policy is "private" (no policy), "public-read", or a policy document.
	Policy json.RawMessage `json:"policy,omitempty"`
	// PublicRead lists prefixes that anyone may read (adds to Policy presets).
	PublicRead []string `json:"publicRead,omitempty"`
	// Notifications route bucket events to server-side targets.
	Notifications *[]Notification `json:"notifications,omitempty"`
	// Quota is the hard size limit of the bucket, e.g. "500GiB"; "none"
	// removes it. Omitted leaves the current quota as it is.
	Quota string `json:"quota,omitempty"`
}

// Notification sends matching events to a target (ID or ARN).
type Notification struct {
	ID     string   `json:"id"`
	Target string   `json:"target"`
	Events []string `json:"events"` // put, delete, tag, lifecycle or full s3: names
	Prefix string   `json:"prefix,omitempty"`
	Suffix string   `json:"suffix,omitempty"`
}

// LifecycleRule is a simplified lifecycle rule.
type LifecycleRule struct {
	ID               string            `json:"id"`
	Prefix           string            `json:"prefix,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
	ExpireDays       int               `json:"expireDays,omitempty"`
	NoncurrentDays   int               `json:"noncurrentDays,omitempty"`
	KeepVersions     int               `json:"keepVersions,omitempty"`
	AbortUploadsDays int               `json:"abortUploadsDays,omitempty"`
	Disabled         bool              `json:"disabled,omitempty"`
}

// CORSRule is a CORS rule.
type CORSRule struct {
	Origins []string `json:"origins"`
	Methods []string `json:"methods"`
	Headers []string `json:"headers,omitempty"`
	Expose  []string `json:"expose,omitempty"`
	MaxAge  int      `json:"maxAge,omitempty"`
}

// Policy is a named IAM policy.
type Policy struct {
	Name     string          `json:"name"`
	Document json.RawMessage `json:"document"`
}

// User is an IAM user. The secret is only used when the user is created.
type User struct {
	AccessKey    string   `json:"accessKey"`
	SecretKeyEnv string   `json:"secretKeyEnv,omitempty"`
	Policies     []string `json:"policies,omitempty"`
	Status       string   `json:"status,omitempty"` // enabled | disabled
}

// Group is an IAM group.
type Group struct {
	Name     string   `json:"name"`
	Members  []string `json:"members,omitempty"`
	Policies []string `json:"policies,omitempty"`
	Status   string   `json:"status,omitempty"`
}

// Load reads a pinion.yaml or JSON file. Unknown fields are errors, so
// typos are caught before anything is changed.
func Load(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse parses YAML or JSON configuration.
func Parse(raw []byte) (*File, error) {
	js := bytes.TrimSpace(raw)
	if len(js) == 0 || js[0] != '{' {
		v, err := yamlite.Unmarshal(raw)
		if err != nil {
			return nil, err
		}
		if js, err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("unsupported configuration version %d (expected `version: 1`)", f.Version)
	}
	return &f, f.validate()
}

func (f *File) validate() error {
	seen := map[string]bool{}
	for _, b := range f.Buckets {
		if b.Name == "" || seen["b:"+b.Name] {
			return fmt.Errorf("every bucket needs a unique name (%q)", b.Name)
		}
		seen["b:"+b.Name] = true
		if v := strings.ToLower(b.Versioning); v != "" && v != "enabled" && v != "suspended" {
			return fmt.Errorf("bucket %s: versioning must be enabled or suspended", b.Name)
		}
		if b.Lock != "" {
			if _, err := client.ParseLockSpec(b.Lock); err != nil {
				return fmt.Errorf("bucket %s: lock: %v", b.Name, err)
			}
		}
		if b.Trash != "" {
			if _, err := ParseDays(b.Trash); err != nil {
				return fmt.Errorf("bucket %s: trash: %v", b.Name, err)
			}
		}
		if _, err := parseQuota(b.Quota); err != nil {
			return fmt.Errorf("bucket %s: quota: %v", b.Name, err)
		}
	}
	for _, u := range f.Users {
		if u.AccessKey == "" || seen["u:"+u.AccessKey] {
			return fmt.Errorf("every user needs a unique accessKey (%q)", u.AccessKey)
		}
		seen["u:"+u.AccessKey] = true
	}
	return nil
}

// parseQuota parses a bucket quota: a size such as "500GiB", or "none"
// (0: no quota). An empty value is 0 too.
func parseQuota(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "none") {
		return 0, nil
	}
	n, err := search.ParseSize(v)
	if err != nil {
		return 0, err
	}
	if n < 1 {
		return 0, fmt.Errorf("%q: give a size above 0, or none", v)
	}
	return int64(n), nil
}

func quotaText(n int64) string {
	if n == 0 {
		return "none"
	}
	return search.FormatSize(n)
}

// ParseDays parses "7", "7d" or "168h".
func ParseDays(v string) (int, error) {
	v = strings.TrimSpace(v)
	if strings.HasSuffix(v, "h") {
		n, err := strconv.Atoi(strings.TrimSuffix(v, "h"))
		if err != nil || n <= 0 || n%24 != 0 {
			return 0, fmt.Errorf("%q is not a whole number of days", v)
		}
		return n / 24, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(v, "d"))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%q is not a positive number of days (e.g. 7d)", v)
	}
	return n, nil
}

// Action is one planned change.
type Action struct {
	Kind   string `json:"kind"`   // create | update | delete
	Type   string `json:"type"`   // bucket, versioning, lifecycle, cors, bucket-policy, policy, user, group
	Target string `json:"target"` // bucket or IAM name
	Detail string `json:"detail"`
	// Secret is set when a user was created with a generated secret.
	Secret string `json:"secret,omitempty"`
	run    func(ctx context.Context) (string, error)
}

// Plan computes the actions needed to make the server match f.
func Plan(ctx context.Context, c *client.Client, f *File, getenv func(string) string) ([]*Action, error) {
	var acts []*Action
	add := func(a *Action) { acts = append(acts, a) }

	// Policies first: users and groups reference them.
	for _, p := range f.Policies {
		p := p
		var cur struct{ Document json.RawMessage }
		err := c.Admin(ctx, http.MethodGet, "/policies/"+url.PathEscape(p.Name), nil, nil, &cur)
		switch {
		case client.IsCode(err, "NotFound"):
			add(&Action{Kind: "create", Type: "policy", Target: p.Name, Detail: "create policy", run: func(ctx context.Context) (string, error) {
				return "", c.Admin(ctx, http.MethodPut, "/policies/"+url.PathEscape(p.Name), nil, []byte(p.Document), nil)
			}})
		case err != nil:
			return nil, fmt.Errorf("policy %s: %w", p.Name, err)
		case !jsonEqual(cur.Document, p.Document):
			add(&Action{Kind: "update", Type: "policy", Target: p.Name, Detail: "replace policy document", run: func(ctx context.Context) (string, error) {
				return "", c.Admin(ctx, http.MethodPut, "/policies/"+url.PathEscape(p.Name), nil, []byte(p.Document), nil)
			}})
		}
	}
	for _, u := range f.Users {
		u := u
		var cur struct {
			Status   string
			Policies []string
		}
		err := c.Admin(ctx, http.MethodGet, "/users/"+url.PathEscape(u.AccessKey), nil, nil, &cur)
		switch {
		case client.IsCode(err, "NotFound"):
			add(&Action{Kind: "create", Type: "user", Target: u.AccessKey, Detail: "create user with policies " + strings.Join(u.Policies, ","),
				run: func(ctx context.Context) (string, error) {
					req := map[string]any{"accessKey": u.AccessKey, "policies": nonNil(u.Policies)}
					if u.SecretKeyEnv != "" {
						if s := getenv(u.SecretKeyEnv); s != "" {
							req["secretKey"] = s
						} else {
							return "", fmt.Errorf("user %s: environment variable %s is empty", u.AccessKey, u.SecretKeyEnv)
						}
					}
					var out struct{ SecretKey string }
					if err := c.Admin(ctx, http.MethodPost, "/users", nil, req, &out); err != nil {
						return "", err
					}
					if u.SecretKeyEnv == "" {
						return out.SecretKey, nil
					}
					return "", nil
				}})
			if u.Status == "disabled" {
				add(statusAction(c, u.AccessKey, "disabled"))
			}
		case err != nil:
			return nil, fmt.Errorf("user %s: %w", u.AccessKey, err)
		default:
			if !sameSet(cur.Policies, u.Policies) {
				add(&Action{Kind: "update", Type: "user", Target: u.AccessKey,
					Detail: fmt.Sprintf("policies %s -> %s", strings.Join(cur.Policies, ","), strings.Join(u.Policies, ",")),
					run: func(ctx context.Context) (string, error) {
						return "", c.Admin(ctx, http.MethodPatch, "/users/"+url.PathEscape(u.AccessKey), nil, map[string]any{"policies": nonNil(u.Policies)}, nil)
					}})
			}
			if u.Status != "" && u.Status != cur.Status {
				add(statusAction(c, u.AccessKey, u.Status))
			}
		}
	}
	for _, g := range f.Groups {
		g := g
		var cur struct {
			Status            string
			Members, Policies []string
		}
		body := map[string]any{"members": nonNil(g.Members), "policies": nonNil(g.Policies)}
		if g.Status != "" {
			body["status"] = g.Status
		}
		err := c.Admin(ctx, http.MethodGet, "/groups/"+url.PathEscape(g.Name), nil, nil, &cur)
		switch {
		case client.IsCode(err, "NotFound"):
			add(&Action{Kind: "create", Type: "group", Target: g.Name, Detail: "create group", run: func(ctx context.Context) (string, error) {
				b := map[string]any{"name": g.Name}
				for k, v := range body {
					b[k] = v
				}
				return "", c.Admin(ctx, http.MethodPost, "/groups", nil, b, nil)
			}})
		case err != nil:
			return nil, fmt.Errorf("group %s: %w", g.Name, err)
		case !sameSet(cur.Members, g.Members) || !sameSet(cur.Policies, g.Policies) || (g.Status != "" && g.Status != cur.Status):
			add(&Action{Kind: "update", Type: "group", Target: g.Name, Detail: "update members/policies/status", run: func(ctx context.Context) (string, error) {
				return "", c.Admin(ctx, http.MethodPatch, "/groups/"+url.PathEscape(g.Name), nil, body, nil)
			}})
		}
	}

	existing := map[string]bool{}
	bs, err := c.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range bs {
		existing[b.Name] = true
	}
	for _, b := range f.Buckets {
		bacts, err := planBucket(ctx, c, b, existing[b.Name])
		if err != nil {
			return nil, fmt.Errorf("bucket %s: %w", b.Name, err)
		}
		acts = append(acts, bacts...)
	}
	return acts, nil
}

func statusAction(c *client.Client, ak, status string) *Action {
	return &Action{Kind: "update", Type: "user", Target: ak, Detail: "status -> " + status, run: func(ctx context.Context) (string, error) {
		return "", c.Admin(ctx, http.MethodPatch, "/users/"+url.PathEscape(ak), nil, map[string]any{"status": status}, nil)
	}}
}

func planBucket(ctx context.Context, c *client.Client, b Bucket, exists bool) ([]*Action, error) {
	var acts []*Action
	name := b.Name
	if !exists {
		detail := "create bucket"
		if b.Lock != "" {
			detail = "create bucket with Object Lock"
		}
		acts = append(acts, &Action{Kind: "create", Type: "bucket", Target: name, Detail: detail, run: func(ctx context.Context) (string, error) {
			var err error
			if b.Lock != "" {
				err = c.MakeBucketWithLock(ctx, name)
			} else {
				err = c.MakeBucket(ctx, name)
			}
			if client.IsCode(err, "BucketAlreadyOwnedByYou") {
				err = nil
			}
			return "", err
		}})
	}
	// Object Lock default retention.
	if b.Lock != "" {
		want, _ := client.ParseLockSpec(b.Lock)
		var cur client.LockConfig
		if exists {
			var err error
			if cur, err = c.GetLockConfig(ctx, name); err != nil {
				return nil, err
			}
		}
		if cur != want {
			acts = append(acts, &Action{Kind: "update", Type: "lock", Target: name, Detail: lockText(cur) + " -> " + lockText(want),
				run: func(ctx context.Context) (string, error) { return "", c.PutLockConfig(ctx, name, want) }})
		}
	}
	// Versioning (the trash and Object Lock need it).
	want := map[string]string{"enabled": "Enabled", "suspended": "Suspended"}[strings.ToLower(b.Versioning)]
	if (b.Trash != "" || b.Lock != "") && want == "" {
		want = "Enabled"
	}
	if want != "" {
		cur := ""
		if exists {
			var err error
			if cur, err = c.Versioning(ctx, name); err != nil {
				return nil, err
			}
		}
		if cur != want {
			acts = append(acts, &Action{Kind: "update", Type: "versioning", Target: name, Detail: orNone(cur) + " -> " + want,
				run: func(ctx context.Context) (string, error) { return "", c.SetVersioning(ctx, name, want) }})
		}
	}
	// Lifecycle: trash preset plus listed rules.
	if b.Lifecycle != nil || b.Trash != "" {
		var rules []lifecycle.Rule
		if b.Trash != "" {
			days, _ := ParseDays(b.Trash)
			rules = append(rules, lifecycle.TrashRules(days)...)
		}
		if b.Lifecycle != nil {
			for _, r := range *b.Lifecycle {
				rules = append(rules, toRule(r))
			}
		}
		var desired []byte
		if len(rules) > 0 {
			desired = (&lifecycle.Configuration{Rules: rules}).Marshal()
			if _, err := lifecycle.Parse(desired); err != nil {
				return nil, fmt.Errorf("lifecycle: %w", err)
			}
		}
		var current []byte
		if exists {
			raw, err := c.GetLifecycle(ctx, name)
			if err != nil {
				return nil, err
			}
			if raw != nil {
				if lc, err := lifecycle.Parse(raw); err == nil {
					current = lc.Marshal()
				}
			}
		}
		if !bytes.Equal(current, desired) {
			if desired == nil {
				acts = append(acts, &Action{Kind: "delete", Type: "lifecycle", Target: name, Detail: "remove lifecycle rules",
					run: func(ctx context.Context) (string, error) { return "", c.DeleteLifecycle(ctx, name) }})
			} else {
				acts = append(acts, &Action{Kind: "update", Type: "lifecycle", Target: name, Detail: fmt.Sprintf("set %d lifecycle rules", len(rules)),
					run: func(ctx context.Context) (string, error) { return "", c.PutLifecycle(ctx, name, desired) }})
			}
		}
	}
	// CORS.
	if b.CORS != nil {
		desired := corsXML(*b.CORS)
		var current []byte
		if exists {
			raw, err := c.GetCORS(ctx, name)
			if err != nil {
				return nil, err
			}
			current = normalizeCORS(raw)
		}
		if !bytes.Equal(current, desired) {
			if desired == nil {
				acts = append(acts, &Action{Kind: "delete", Type: "cors", Target: name, Detail: "remove CORS rules",
					run: func(ctx context.Context) (string, error) { return "", c.DeleteCORS(ctx, name) }})
			} else {
				acts = append(acts, &Action{Kind: "update", Type: "cors", Target: name, Detail: fmt.Sprintf("set %d CORS rules", len(*b.CORS)),
					run: func(ctx context.Context) (string, error) { return "", c.PutCORS(ctx, name, desired) }})
			}
		}
	}
	// Quota.
	if b.Quota != "" {
		want, _ := parseQuota(b.Quota)
		var cur int64
		if exists {
			var q struct {
				Size int64 `json:"size"`
			}
			if err := c.Admin(ctx, http.MethodGet, "/buckets/"+url.PathEscape(name)+"/quota", nil, nil, &q); err != nil {
				return nil, err
			}
			cur = q.Size
		}
		if cur != want {
			detail := quotaText(cur) + " -> " + quotaText(want)
			if want == 0 {
				acts = append(acts, &Action{Kind: "delete", Type: "quota", Target: name, Detail: detail, run: func(ctx context.Context) (string, error) {
					return "", c.Admin(ctx, http.MethodDelete, "/buckets/"+url.PathEscape(name)+"/quota", nil, nil, nil)
				}})
			} else {
				acts = append(acts, &Action{Kind: "update", Type: "quota", Target: name, Detail: detail, run: func(ctx context.Context) (string, error) {
					return "", c.Admin(ctx, http.MethodPut, "/buckets/"+url.PathEscape(name)+"/quota", nil, map[string]int64{"size": want}, nil)
				}})
			}
		}
	}
	// Notifications.
	if b.Notifications != nil {
		desired := notificationXML(*b.Notifications)
		var current []byte
		if exists {
			body, found, err := c.BucketSubresource(ctx, name, "notification")
			if err != nil {
				return nil, err
			}
			if found {
				current = normalizeNotification(body)
			}
		}
		if !bytes.Equal(current, desired) {
			raw := desired
			if raw == nil {
				raw = []byte("<NotificationConfiguration></NotificationConfiguration>")
			}
			acts = append(acts, &Action{Kind: "update", Type: "notifications", Target: name,
				Detail: fmt.Sprintf("set %d notification rules", len(*b.Notifications)),
				run:    func(ctx context.Context) (string, error) { return "", c.PutNotification(ctx, name, raw) }})
		}
	}
	// Bucket policy.
	if len(b.Policy) > 0 || len(b.PublicRead) > 0 {
		desired, err := bucketPolicy(name, b.Policy, b.PublicRead)
		if err != nil {
			return nil, err
		}
		var current []byte
		if exists {
			if current, err = c.GetBucketPolicy(ctx, name); err != nil {
				return nil, err
			}
		}
		switch {
		case desired == nil && current != nil:
			acts = append(acts, &Action{Kind: "delete", Type: "bucket-policy", Target: name, Detail: "make private (remove bucket policy)",
				run: func(ctx context.Context) (string, error) { return "", c.DeleteBucketPolicy(ctx, name) }})
		case desired != nil && !jsonEqual(current, desired):
			acts = append(acts, &Action{Kind: "update", Type: "bucket-policy", Target: name, Detail: "set bucket policy",
				run: func(ctx context.Context) (string, error) { return "", c.PutBucketPolicy(ctx, name, desired) }})
		}
	}
	return acts, nil
}

func toRule(r LifecycleRule) lifecycle.Rule {
	status := "Enabled"
	if r.Disabled {
		status = "Disabled"
	}
	prefix := r.Prefix
	out := lifecycle.Rule{ID: r.ID, Status: status}
	if len(r.Tags) == 0 {
		out.Filter = &lifecycle.Filter{Prefix: &prefix}
	} else {
		var tags []lifecycle.Tag
		keys := make([]string, 0, len(r.Tags))
		for k := range r.Tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			tags = append(tags, lifecycle.Tag{Key: k, Value: r.Tags[k]})
		}
		if len(tags) == 1 && prefix == "" {
			out.Filter = &lifecycle.Filter{Tag: &tags[0]}
		} else {
			out.Filter = &lifecycle.Filter{And: &lifecycle.And{Prefix: &prefix, Tags: tags}}
		}
	}
	if r.ExpireDays > 0 {
		d := r.ExpireDays
		out.Expiration = &lifecycle.Expiration{Days: &d}
	}
	if r.NoncurrentDays > 0 {
		nv := &lifecycle.NoncurrentVersionExpiration{NoncurrentDays: r.NoncurrentDays}
		if r.KeepVersions > 0 {
			k := r.KeepVersions
			nv.NewerNoncurrentVersions = &k
		}
		out.NoncurrentVersionExpiration = nv
	}
	if r.AbortUploadsDays > 0 {
		out.AbortIncompleteMultipartUpload = &lifecycle.AbortIncompleteMultipartUpload{DaysAfterInitiation: r.AbortUploadsDays}
	}
	return out
}

type corsConfig struct {
	XMLName xml.Name   `xml:"CORSConfiguration"`
	Rules   []corsRule `xml:"CORSRule"`
}

type corsRule struct {
	ID             string   `xml:"ID,omitempty"`
	AllowedOrigins []string `xml:"AllowedOrigin"`
	AllowedMethods []string `xml:"AllowedMethod"`
	AllowedHeaders []string `xml:"AllowedHeader,omitempty"`
	ExposeHeaders  []string `xml:"ExposeHeader,omitempty"`
	MaxAgeSeconds  *int     `xml:"MaxAgeSeconds,omitempty"`
}

func corsXML(rules []CORSRule) []byte {
	if len(rules) == 0 {
		return nil
	}
	var c corsConfig
	for _, r := range rules {
		cr := corsRule{AllowedOrigins: r.Origins, AllowedMethods: r.Methods, AllowedHeaders: r.Headers, ExposeHeaders: r.Expose}
		if r.MaxAge > 0 {
			m := r.MaxAge
			cr.MaxAgeSeconds = &m
		}
		c.Rules = append(c.Rules, cr)
	}
	b, _ := xml.Marshal(c)
	return b
}

func normalizeCORS(raw []byte) []byte {
	if raw == nil {
		return nil
	}
	var c corsConfig
	if xml.Unmarshal(raw, &c) != nil || len(c.Rules) == 0 {
		return nil
	}
	c.XMLName = xml.Name{Local: "CORSConfiguration"}
	b, _ := xml.Marshal(c)
	return b
}

// bucketPolicy builds the desired policy document; nil means "private".
func bucketPolicy(bucket string, spec json.RawMessage, publicRead []string) ([]byte, error) {
	var preset string
	var doc map[string]any
	if len(spec) > 0 {
		if err := json.Unmarshal(spec, &preset); err != nil {
			if err := json.Unmarshal(spec, &doc); err != nil {
				return nil, errors.New(`policy must be "private", "public-read" or a policy document`)
			}
		}
	}
	switch preset {
	case "", "private":
	case "public-read":
		publicRead = append([]string{""}, publicRead...)
	default:
		return nil, fmt.Errorf("unknown policy preset %q (use private, public-read or a document)", preset)
	}
	if doc != nil {
		if len(publicRead) > 0 {
			return nil, errors.New("publicRead cannot be combined with an explicit policy document")
		}
		return json.Marshal(doc)
	}
	if len(publicRead) == 0 {
		return nil, nil
	}
	var res []string
	for _, p := range publicRead {
		res = append(res, "arn:aws:s3:::"+bucket+"/"+p+"*")
	}
	return json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
		"Sid": "PinionPublicRead", "Effect": "Allow", "Principal": "*", "Action": []string{"s3:GetObject"}, "Resource": res}}})
}

// Apply executes the actions in order and reports each one.
func Apply(ctx context.Context, acts []*Action, report func(*Action, error)) error {
	for _, a := range acts {
		secret, err := a.run(ctx)
		a.Secret = secret
		report(a, err)
		if err != nil {
			return fmt.Errorf("%s %s %s: %w", a.Kind, a.Type, a.Target, err)
		}
	}
	return nil
}

func jsonEqual(a, b []byte) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func sameSet(a, b []string) bool {
	x := append([]string{}, a...)
	y := append([]string{}, b...)
	sort.Strings(x)
	sort.Strings(y)
	return strings.Join(x, "\x00") == strings.Join(y, "\x00")
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "unversioned"
	}
	return s
}

var shortcutEvents = map[string]string{
	"put": "s3:ObjectCreated:*", "delete": "s3:ObjectRemoved:*", "tag": "s3:ObjectTagging:*", "lifecycle": "s3:LifecycleExpiration:*",
	"transition": "s3:LifecycleTransition",
}

func notificationXML(ns []Notification) []byte {
	if len(ns) == 0 {
		return nil
	}
	c := notify.Configuration{XMLName: xml.Name{Local: "NotificationConfiguration"}}
	for _, n := range ns {
		arn := n.Target
		if !strings.HasPrefix(arn, "arn:") {
			arn = notify.TargetARN(arn)
		}
		var evs []string
		for _, e := range n.Events {
			if full, ok := shortcutEvents[strings.ToLower(e)]; ok {
				e = full
			}
			evs = append(evs, e)
		}
		r := notify.TargetRule{ID: n.ID, Queue: arn, Events: evs}
		if n.Prefix != "" || n.Suffix != "" {
			r.Filter = &struct {
				Rules []notify.FilterRule `xml:"S3Key>FilterRule"`
			}{}
			if n.Prefix != "" {
				r.Filter.Rules = append(r.Filter.Rules, notify.FilterRule{Name: "prefix", Value: n.Prefix})
			}
			if n.Suffix != "" {
				r.Filter.Rules = append(r.Filter.Rules, notify.FilterRule{Name: "suffix", Value: n.Suffix})
			}
		}
		c.Queues = append(c.Queues, r)
	}
	b, _ := xml.Marshal(c)
	return b
}

func normalizeNotification(raw []byte) []byte {
	var c notify.Configuration
	if xml.Unmarshal(raw, &c) != nil || len(c.Rules()) == 0 {
		return nil
	}
	out := notify.Configuration{XMLName: xml.Name{Local: "NotificationConfiguration"}}
	for _, r := range c.Rules() {
		out.Queues = append(out.Queues, notify.TargetRule{ID: r.ID, Queue: r.ARN(), Events: r.Events, Filter: r.Filter})
	}
	b, _ := xml.Marshal(out)
	return b
}

func lockText(lc client.LockConfig) string {
	switch {
	case !lc.Enabled:
		return "none"
	case lc.Mode == "":
		return "enabled"
	case lc.Years > 0:
		return fmt.Sprintf("%s:%dy", strings.ToLower(lc.Mode), lc.Years)
	}
	return fmt.Sprintf("%s:%dd", strings.ToLower(lc.Mode), lc.Days)
}
