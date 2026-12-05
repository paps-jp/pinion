// SPDX-License-Identifier: MIT OR Apache-2.0

// Package lifecycle parses S3 lifecycle configurations and applies them with
// a background scanner (expiration of current and non-current versions,
// expired delete markers, incomplete multipart uploads, and transitions of
// keys to the pools of another storage class).
//
// Implemented from the public Amazon S3 lifecycle documentation.
package lifecycle

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
	"time"
)

// Configuration is a LifecycleConfiguration document.
type Configuration struct {
	XMLName xml.Name `xml:"LifecycleConfiguration"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
	Rules   []Rule   `xml:"Rule"`
}

// Rule is one lifecycle rule.
type Rule struct {
	ID     string  `xml:"ID,omitempty"`
	Status string  `xml:"Status"`
	Prefix *string `xml:"Prefix,omitempty"` // legacy top-level prefix
	Filter *Filter `xml:"Filter,omitempty"`

	Expiration                     *Expiration                     `xml:"Expiration,omitempty"`
	NoncurrentVersionExpiration    *NoncurrentVersionExpiration    `xml:"NoncurrentVersionExpiration,omitempty"`
	AbortIncompleteMultipartUpload *AbortIncompleteMultipartUpload `xml:"AbortIncompleteMultipartUpload,omitempty"`
	Transitions                    []Transition                    `xml:"Transition,omitempty"`
	NoncurrentVersionTransitions   []struct{}                      `xml:"NoncurrentVersionTransition,omitempty"`
}

// Transition moves a key, with all its versions, to the pools of another
// storage class once its current version is old enough. S3 moves single
// versions; Pinion keeps the versions of a key together.
type Transition struct {
	Days         *int   `xml:"Days,omitempty"`
	Date         string `xml:"Date,omitempty"`
	StorageClass string `xml:"StorageClass"`
}

// due returns when the transition applies to a current version written at
// t (zero: never).
func (t Transition) due(written time.Time) time.Time {
	if t.Days != nil {
		return Due(written, *t.Days)
	}
	d, _ := time.Parse(time.RFC3339, t.Date)
	return d
}

// Filter selects objects.
type Filter struct {
	Prefix                *string `xml:"Prefix,omitempty"`
	Tag                   *Tag    `xml:"Tag,omitempty"`
	ObjectSizeGreaterThan *int64  `xml:"ObjectSizeGreaterThan,omitempty"`
	ObjectSizeLessThan    *int64  `xml:"ObjectSizeLessThan,omitempty"`
	And                   *And    `xml:"And,omitempty"`
}

// And combines filter conditions.
type And struct {
	Prefix                *string `xml:"Prefix,omitempty"`
	Tags                  []Tag   `xml:"Tag,omitempty"`
	ObjectSizeGreaterThan *int64  `xml:"ObjectSizeGreaterThan,omitempty"`
	ObjectSizeLessThan    *int64  `xml:"ObjectSizeLessThan,omitempty"`
}

// Tag is a key/value pair.
type Tag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

// Expiration expires current versions.
type Expiration struct {
	Days                      *int   `xml:"Days,omitempty"`
	Date                      string `xml:"Date,omitempty"`
	ExpiredObjectDeleteMarker *bool  `xml:"ExpiredObjectDeleteMarker,omitempty"`
}

// NoncurrentVersionExpiration expires non-current versions.
type NoncurrentVersionExpiration struct {
	NoncurrentDays          int  `xml:"NoncurrentDays"`
	NewerNoncurrentVersions *int `xml:"NewerNoncurrentVersions,omitempty"`
}

// AbortIncompleteMultipartUpload cleans up stale uploads.
type AbortIncompleteMultipartUpload struct {
	DaysAfterInitiation int `xml:"DaysAfterInitiation"`
}

// Parse parses and validates a configuration.
func Parse(raw []byte) (*Configuration, error) {
	var c Configuration
	if err := xml.NewDecoder(bytes.NewReader(raw)).Decode(&c); err != nil {
		return nil, fmt.Errorf("malformed XML: %w", err)
	}
	if len(c.Rules) == 0 || len(c.Rules) > 1000 {
		return nil, fmt.Errorf("a lifecycle configuration must have between 1 and 1000 rules")
	}
	ids := map[string]bool{}
	for i := range c.Rules {
		r := &c.Rules[i]
		if len(r.ID) > 255 {
			return nil, fmt.Errorf("rule ID %q is longer than 255 characters", r.ID[:20])
		}
		if r.ID != "" {
			if ids[r.ID] {
				return nil, fmt.Errorf("rule ID %q must be unique", r.ID)
			}
			ids[r.ID] = true
		}
		if r.Status != "Enabled" && r.Status != "Disabled" {
			return nil, fmt.Errorf("rule %d: Status must be Enabled or Disabled", i)
		}
		if len(r.NoncurrentVersionTransitions) > 0 {
			return nil, errTransition
		}
		for _, t := range r.Transitions {
			n := 0
			if t.Days != nil {
				n++
				if *t.Days < 0 {
					return nil, fmt.Errorf("rule %d: Transition Days must not be negative", i)
				}
			}
			if t.Date != "" {
				n++
				d, err := time.Parse(time.RFC3339, t.Date)
				if err != nil || !d.Equal(d.UTC().Truncate(24*time.Hour)) {
					return nil, fmt.Errorf("rule %d: Transition Date must be midnight UTC in ISO 8601 format", i)
				}
			}
			if n != 1 {
				return nil, fmt.Errorf("rule %d: Transition needs exactly one of Days or Date", i)
			}
			if t.StorageClass == "" || t.StorageClass == "STANDARD" {
				return nil, fmt.Errorf("rule %d: Transition needs a StorageClass other than STANDARD (the class of a pool, see `pinion admin pool class`)", i)
			}
		}
		if r.Expiration == nil && r.NoncurrentVersionExpiration == nil && r.AbortIncompleteMultipartUpload == nil && len(r.Transitions) == 0 {
			return nil, fmt.Errorf("rule %d: at least one action must be specified", i)
		}
		if e := r.Expiration; e != nil {
			n := 0
			if e.Days != nil {
				n++
				if *e.Days <= 0 {
					return nil, fmt.Errorf("rule %d: Expiration Days must be a positive integer", i)
				}
			}
			if e.Date != "" {
				n++
				d, err := time.Parse(time.RFC3339, e.Date)
				if err != nil || !d.Equal(d.UTC().Truncate(24*time.Hour)) {
					return nil, fmt.Errorf("rule %d: Expiration Date must be midnight UTC in ISO 8601 format", i)
				}
			}
			if e.ExpiredObjectDeleteMarker != nil {
				n++
			}
			if n != 1 {
				return nil, fmt.Errorf("rule %d: Expiration needs exactly one of Days, Date or ExpiredObjectDeleteMarker", i)
			}
		}
		if nv := r.NoncurrentVersionExpiration; nv != nil && nv.NoncurrentDays <= 0 {
			return nil, fmt.Errorf("rule %d: NoncurrentDays must be a positive integer", i)
		}
		if a := r.AbortIncompleteMultipartUpload; a != nil && a.DaysAfterInitiation <= 0 {
			return nil, fmt.Errorf("rule %d: DaysAfterInitiation must be a positive integer", i)
		}
	}
	return &c, nil
}

type transitionError struct{}

func (transitionError) Error() string {
	return "NoncurrentVersionTransition is not supported (Pinion moves a key with all its versions; use Transition)"
}

var errTransition error = transitionError{}

// IsNotImplemented reports whether err is about an unsupported feature.
func IsNotImplemented(err error) bool { _, ok := err.(transitionError); return ok }

// StorageClasses returns the storage classes the transitions of c name.
func (c *Configuration) StorageClasses() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range c.Rules {
		for _, t := range r.Transitions {
			if !seen[t.StorageClass] {
				seen[t.StorageClass] = true
				out = append(out, t.StorageClass)
			}
		}
	}
	return out
}

// Marshal returns the canonical XML.
func (c *Configuration) Marshal() []byte {
	c.Xmlns = "http://s3.amazonaws.com/doc/2006-03-01/"
	b, _ := xml.Marshal(c)
	return b
}

// Object describes what a rule is matched against.
type Object struct {
	Key  string
	Size int64
	Tags map[string]string
}

func (r *Rule) prefix() string {
	switch {
	case r.Filter != nil && r.Filter.Prefix != nil:
		return *r.Filter.Prefix
	case r.Filter != nil && r.Filter.And != nil && r.Filter.And.Prefix != nil:
		return *r.Filter.And.Prefix
	case r.Prefix != nil:
		return *r.Prefix
	}
	return ""
}

// Matches reports whether the rule applies to o.
func (r *Rule) Matches(o Object) bool {
	if r.Status != "Enabled" || !strings.HasPrefix(o.Key, r.prefix()) {
		return false
	}
	if r.Filter == nil {
		return true
	}
	var tags []Tag
	gt, lt := r.Filter.ObjectSizeGreaterThan, r.Filter.ObjectSizeLessThan
	if r.Filter.Tag != nil {
		tags = append(tags, *r.Filter.Tag)
	}
	if a := r.Filter.And; a != nil {
		tags = append(tags, a.Tags...)
		if a.ObjectSizeGreaterThan != nil {
			gt = a.ObjectSizeGreaterThan
		}
		if a.ObjectSizeLessThan != nil {
			lt = a.ObjectSizeLessThan
		}
	}
	for _, t := range tags {
		if o.Tags[t.Key] != t.Value {
			return false
		}
	}
	if gt != nil && o.Size <= *gt {
		return false
	}
	if lt != nil && o.Size >= *lt {
		return false
	}
	return true
}

// Due adds days to t and rounds up to the next midnight UTC, as S3 does.
func Due(t time.Time, days int) time.Time {
	d := t.UTC().Add(time.Duration(days) * 24 * time.Hour)
	m := d.Truncate(24 * time.Hour)
	if m.Before(d) {
		m = m.Add(24 * time.Hour)
	}
	return m
}

// TrashRuleID identifies the trash preset rule.
const TrashRuleID = "pinion-trash"

// TrashMarkerRuleID identifies the companion rule that removes delete
// markers once every version below them has been purged.
const TrashMarkerRuleID = "pinion-trash-markers"

// TrashRules returns the two rules of the trash preset.
func TrashRules(days int) []Rule {
	yes := true
	empty := ""
	return []Rule{
		{ID: TrashRuleID, Status: "Enabled", Filter: &Filter{Prefix: &empty},
			NoncurrentVersionExpiration: &NoncurrentVersionExpiration{NoncurrentDays: days}},
		{ID: TrashMarkerRuleID, Status: "Enabled", Filter: &Filter{Prefix: &empty},
			Expiration: &Expiration{ExpiredObjectDeleteMarker: &yes}},
	}
}

// TrashDays returns the retention of the trash preset, or 0 if absent.
func (c *Configuration) TrashDays() int {
	for _, r := range c.Rules {
		if r.ID == TrashRuleID && r.Status == "Enabled" && r.NoncurrentVersionExpiration != nil {
			return r.NoncurrentVersionExpiration.NoncurrentDays
		}
	}
	return 0
}
