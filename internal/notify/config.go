// SPDX-License-Identifier: MIT OR Apache-2.0

// Package notify implements S3 bucket event notifications delivered to
// webhook targets through a persistent on-disk queue with retries, a
// dead-letter queue and replay.
package notify

import (
	"encoding/xml"
	"fmt"
	"sort"
	"strings"
)

// Configuration is a NotificationConfiguration document. Queue, Topic and
// CloudFunction configurations are treated alike: each names a target ARN.
type Configuration struct {
	XMLName xml.Name     `xml:"NotificationConfiguration"`
	Xmlns   string       `xml:"xmlns,attr,omitempty"`
	Queues  []TargetRule `xml:"QueueConfiguration,omitempty"`
	Topics  []TargetRule `xml:"TopicConfiguration,omitempty"`
	Lambdas []TargetRule `xml:"CloudFunctionConfiguration,omitempty"`
}

// TargetRule routes matching events to one target.
type TargetRule struct {
	ID     string   `xml:"Id,omitempty"`
	Queue  string   `xml:"Queue,omitempty"`
	Topic  string   `xml:"Topic,omitempty"`
	Lambda string   `xml:"CloudFunction,omitempty"`
	Events []string `xml:"Event"`
	Filter *struct {
		Rules []FilterRule `xml:"S3Key>FilterRule"`
	} `xml:"Filter,omitempty"`
}

// FilterRule is a prefix or suffix filter.
type FilterRule struct {
	Name  string `xml:"Name"`
	Value string `xml:"Value"`
}

// ARN returns the target ARN of the rule.
func (r TargetRule) ARN() string {
	switch {
	case r.Queue != "":
		return r.Queue
	case r.Topic != "":
		return r.Topic
	}
	return r.Lambda
}

// Rules returns every rule regardless of its kind.
func (c *Configuration) Rules() []TargetRule {
	var out []TargetRule
	out = append(out, c.Queues...)
	out = append(out, c.Topics...)
	return append(out, c.Lambdas...)
}

// Supported event names (with the "*" wildcards).
var supportedEvents = map[string]bool{
	"s3:ObjectCreated:*": true, "s3:ObjectCreated:Put": true, "s3:ObjectCreated:Post": true,
	"s3:ObjectCreated:Copy": true, "s3:ObjectCreated:CompleteMultipartUpload": true,
	"s3:ObjectRemoved:*": true, "s3:ObjectRemoved:Delete": true, "s3:ObjectRemoved:DeleteMarkerCreated": true,
	"s3:ObjectTagging:*": true, "s3:ObjectTagging:Put": true, "s3:ObjectTagging:Delete": true,
	"s3:LifecycleExpiration:*": true, "s3:LifecycleExpiration:Delete": true, "s3:LifecycleExpiration:DeleteMarkerCreated": true,
	"s3:LifecycleTransition": true,
}

// TargetID extracts the target ID from arn:pinion:sqs::<ID>:<type> (type
// webhook, kafka, nats, plugin, elasticsearch, redis, mqtt, amqp or
// postgresql; the MinIO form arn:minio:sqs::... is accepted).
func TargetID(arn string) (string, bool) {
	parts := strings.Split(arn, ":")
	if len(parts) != 6 || parts[0] != "arn" || (parts[1] != "pinion" && parts[1] != "minio") || parts[4] == "" {
		return "", false
	}
	switch parts[5] {
	case "webhook", "kafka", "nats", "plugin", TypeElasticsearch, TypeRedis, TypeMQTT, TypeAMQP, TypePostgres:
		return parts[4], true
	}
	return "", false
}

// TargetARN returns the ARN of a webhook target ID.
func TargetARN(id string) string { return ARNFor(id, "webhook") }

// ARNFor returns the ARN of a target of the given type.
func ARNFor(id, typ string) string { return "arn:pinion:sqs::" + id + ":" + typ }

// Parse parses and validates a configuration against the known targets.
func Parse(raw []byte, known map[string]bool) (*Configuration, error) {
	var c Configuration
	if err := xml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("malformed XML: %w", err)
	}
	ids := map[string]bool{}
	for i, r := range c.Rules() {
		id, ok := TargetID(r.ARN())
		if !ok || !known[id] {
			return nil, &ARNError{ARN: r.ARN()}
		}
		if len(r.Events) == 0 {
			return nil, fmt.Errorf("configuration %d has no events", i)
		}
		for _, e := range r.Events {
			if !supportedEvents[e] {
				return nil, fmt.Errorf("the event %q is not supported", e)
			}
		}
		if r.ID != "" {
			if ids[r.ID] {
				return nil, fmt.Errorf("configuration ID %q is not unique", r.ID)
			}
			ids[r.ID] = true
		}
		if r.Filter != nil {
			for _, fr := range r.Filter.Rules {
				if n := strings.ToLower(fr.Name); n != "prefix" && n != "suffix" {
					return nil, fmt.Errorf("filter rule name must be prefix or suffix")
				}
			}
		}
	}
	return &c, nil
}

// ARNError reports an unknown or malformed target ARN.
type ARNError struct{ ARN string }

func (e *ARNError) Error() string {
	return fmt.Sprintf("the destination ARN %q does not exist or is not well-formed", e.ARN)
}

// Match returns the IDs (rule ID, target ID) of rules that want the event.
func (c *Configuration) Match(event, key string) [][2]string {
	var out [][2]string
	for _, r := range c.Rules() {
		if !matchEvent(r.Events, event) || !matchFilter(r, key) {
			continue
		}
		id, _ := TargetID(r.ARN())
		out = append(out, [2]string{r.ID, id})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][1] < out[j][1] })
	return out
}

func matchEvent(patterns []string, event string) bool {
	for _, p := range patterns {
		if p == event || (strings.HasSuffix(p, ":*") && strings.HasPrefix(event, strings.TrimSuffix(p, "*"))) {
			return true
		}
	}
	return false
}

func matchFilter(r TargetRule, key string) bool {
	if r.Filter == nil {
		return true
	}
	for _, fr := range r.Filter.Rules {
		switch strings.ToLower(fr.Name) {
		case "prefix":
			if !strings.HasPrefix(key, fr.Value) {
				return false
			}
		case "suffix":
			if !strings.HasSuffix(key, fr.Value) {
				return false
			}
		}
	}
	return true
}
