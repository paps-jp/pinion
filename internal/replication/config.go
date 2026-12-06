// SPDX-License-Identifier: MIT OR Apache-2.0

// Package replication copies new object versions of a bucket to a bucket on
// another S3 server (another Pinion, MinIO, AWS S3, Cloudflare R2, ...):
// one-way, asynchronous, with a persistent queue, retries, replication
// status per version and resync.
package replication

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Replication status values (x-amz-replication-status).
const (
	StatusPending   = "PENDING"
	StatusCompleted = "COMPLETED"
	StatusFailed    = "FAILED"
	StatusReplica   = "REPLICA"
)

// HeaderReplica marks writes made by a replicator, so the destination
// records them as replicas and never replicates them again.
const HeaderReplica = "X-Pinion-Replication"

// Target is a remote bucket.
type Target struct {
	ID        string `json:"id"`
	Endpoint  string `json:"endpoint"` // http(s)://host:port
	Bucket    string `json:"bucket"`
	Region    string `json:"region,omitempty"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey,omitempty"`
	Insecure  bool   `json:"insecure,omitempty"`
	CA        string `json:"ca,omitempty"` // PEM
	// FP pins the server's certificate (SHA-256 hex): set by a pairing with
	// a server whose certificate no CA vouches for.
	FP string `json:"fp,omitempty"`
	// Link is the backup link (pairing) the target belongs to, and Peer the
	// name of the server it goes to.
	Link    string    `json:"link,omitempty"`
	Peer    string    `json:"peer,omitempty"`
	Created time.Time `json:"created"`
}

// ARN identifies the target in ReplicationConfiguration destinations.
func (t Target) ARN() string { return "arn:pinion:replication::" + t.ID + ":" + t.Bucket }

// Redacted returns the target without its secret.
func (t Target) Redacted() Target {
	t.SecretKey = ""
	return t
}

var targetID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidID reports whether id can name a target.
func ValidID(id string) bool { return targetID.MatchString(id) }

// ParseARN returns the target ID and bucket of a destination ARN
// (arn:pinion:replication::ID:BUCKET; arn:minio:replication:: is accepted).
func ParseARN(arn string) (id, bucket string, ok bool) {
	for _, p := range []string{"arn:pinion:replication::", "arn:minio:replication::"} {
		if rest, found := strings.CutPrefix(arn, p); found {
			id, bucket, ok = strings.Cut(rest, ":")
			return id, bucket, ok && id != "" && bucket != ""
		}
	}
	return "", "", false
}

// ---------------------------------------------------------------- configuration

// Tag is a key/value filter.
type Tag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

// Filter selects keys.
type Filter struct {
	Prefix string `xml:"Prefix,omitempty"`
	Tag    *Tag   `xml:"Tag,omitempty"`
	And    *struct {
		Prefix string `xml:"Prefix,omitempty"`
		Tags   []Tag  `xml:"Tag"`
	} `xml:"And,omitempty"`
}

// Status wraps an Enabled/Disabled element.
type Status struct {
	Status string `xml:"Status"`
}

// Rule is one replication rule.
type Rule struct {
	ID                      string  `xml:"ID,omitempty"`
	Status                  string  `xml:"Status"`
	Priority                int     `xml:"Priority,omitempty"`
	Prefix                  string  `xml:"Prefix,omitempty"` // legacy V1 rules
	Filter                  *Filter `xml:"Filter,omitempty"`
	DeleteMarkerReplication *Status `xml:"DeleteMarkerReplication,omitempty"`
	Destination             struct {
		Bucket       string `xml:"Bucket"`
		StorageClass string `xml:"StorageClass,omitempty"`
	} `xml:"Destination"`
}

// Config is a ReplicationConfiguration document.
type Config struct {
	XMLName xml.Name `xml:"ReplicationConfiguration"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
	Role    string   `xml:"Role,omitempty"`
	Rules   []Rule   `xml:"Rule"`
}

// Parse decodes and validates a configuration. known reports whether a
// target ID exists.
func Parse(raw []byte, known func(id string) bool) (*Config, error) {
	var c Config
	if err := xml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("malformed replication configuration: %w", err)
	}
	if len(c.Rules) == 0 || len(c.Rules) > 1000 {
		return nil, fmt.Errorf("a replication configuration needs 1 to 1000 rules")
	}
	for i, r := range c.Rules {
		if r.Status != "Enabled" && r.Status != "Disabled" {
			return nil, fmt.Errorf("rule %d: Status must be Enabled or Disabled", i+1)
		}
		id, _, ok := ParseARN(r.Destination.Bucket)
		if !ok {
			return nil, fmt.Errorf("rule %d: the destination must be a replication target ARN (arn:pinion:replication::TARGET:BUCKET); add one with `pinion replicate add`", i+1)
		}
		if known != nil && !known(id) {
			return nil, fmt.Errorf("rule %d: unknown replication target %q", i+1, id)
		}
	}
	return &c, nil
}

// WithRule returns a stored configuration (nil: none) with rule added, in
// place of a rule with the same ID.
func WithRule(raw []byte, rule Rule) ([]byte, error) {
	c := &Config{}
	if len(raw) > 0 {
		var err error
		if c, err = Parse(raw, nil); err != nil {
			return nil, err
		}
	}
	out := []Rule{rule}
	for _, r := range c.Rules {
		if r.ID != rule.ID {
			out = append(out, r)
		}
	}
	c.Rules = out
	return c.Marshal(), nil
}

// WithoutRule returns a stored configuration without the rule id (nil when
// no rule is left).
func WithoutRule(raw []byte, id string) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	c, err := Parse(raw, nil)
	if err != nil {
		return nil, err
	}
	out := c.Rules[:0]
	for _, r := range c.Rules {
		if r.ID != id {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	c.Rules = out
	return c.Marshal(), nil
}

// Marshal encodes the configuration.
func (c *Config) Marshal() []byte {
	c.Xmlns = ""
	raw, _ := xml.Marshal(c)
	return raw
}

func (r Rule) matches(key string, tags map[string]string) bool {
	if r.Status != "Enabled" {
		return false
	}
	prefix := r.Prefix
	var want []Tag
	if f := r.Filter; f != nil {
		prefix = f.Prefix
		if f.Tag != nil {
			want = append(want, *f.Tag)
		}
		if f.And != nil {
			prefix = f.And.Prefix
			want = append(want, f.And.Tags...)
		}
	}
	if !strings.HasPrefix(key, prefix) {
		return false
	}
	for _, t := range want {
		if tags[t.Key] != t.Value {
			return false
		}
	}
	return true
}

// Match returns the highest-priority enabled rule for a key, or nil.
func (c *Config) Match(key string, tags map[string]string) *Rule {
	rules := append([]Rule(nil), c.Rules...)
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Priority > rules[j].Priority })
	for i := range rules {
		if rules[i].matches(key, tags) {
			return &rules[i]
		}
	}
	return nil
}

// ReplicatesDeleteMarkers reports whether delete markers are replicated.
func (r *Rule) ReplicatesDeleteMarkers() bool {
	return r.DeleteMarkerReplication != nil && r.DeleteMarkerReplication.Status == "Enabled"
}
