// SPDX-License-Identifier: MIT OR Apache-2.0

// Package iam implements identities (users, groups, service accounts),
// named policies and the AWS-style policy evaluation engine used for both
// identity policies and bucket policies.
//
// Written from the public AWS IAM policy reference (no MinIO source).
package iam

import (
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Decision is the result of evaluating policies.
type Decision int

// Decisions.
const (
	NoMatch Decision = iota // implicit deny
	Allow
	Deny
)

// Policy is a parsed policy document.
type Policy struct {
	Version   string      `json:"Version,omitempty"`
	ID        string      `json:"Id,omitempty"`
	Statement []Statement `json:"Statement"`
}

// Statement is one policy statement.
type Statement struct {
	Sid          string              `json:"Sid,omitempty"`
	Effect       string              `json:"Effect"`
	Principal    *Principal          `json:"Principal,omitempty"`
	NotPrincipal *Principal          `json:"NotPrincipal,omitempty"`
	Action       StringList          `json:"Action,omitempty"`
	NotAction    StringList          `json:"NotAction,omitempty"`
	Resource     StringList          `json:"Resource,omitempty"`
	NotResource  StringList          `json:"NotResource,omitempty"`
	Condition    map[string]CondBody `json:"Condition,omitempty"`
}

// StringList accepts a JSON string or an array of strings.
type StringList []string

// UnmarshalJSON implements json.Unmarshaler.
func (s *StringList) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*s = StringList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("expected a string or an array of strings")
	}
	*s = many
	return nil
}

// Principal is "*" or {"AWS": "*" | [...]}.
type Principal struct {
	AWS StringList
}

// UnmarshalJSON implements json.Unmarshaler.
func (p *Principal) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		p.AWS = StringList{one}
		return nil
	}
	var m map[string]StringList
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("Principal must be \"*\" or an object")
	}
	p.AWS = m["AWS"]
	return nil
}

// MarshalJSON implements json.Marshaler.
func (p Principal) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]StringList{"AWS": p.AWS})
}

// CondBody maps a condition key to its values.
type CondBody map[string]StringList

// Parse parses and validates a policy document.
func Parse(raw []byte) (*Policy, error) {
	var p Policy
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if err := dec.Decode(&p); err != nil {
		// A single statement object is also accepted for convenience.
		return nil, fmt.Errorf("invalid policy JSON: %w", err)
	}
	if len(p.Statement) == 0 {
		var one struct {
			Statement Statement `json:"Statement"`
		}
		if json.Unmarshal(raw, &one) == nil && one.Statement.Effect != "" {
			p.Statement = []Statement{one.Statement}
		}
	}
	if len(p.Statement) == 0 {
		return nil, fmt.Errorf("policy has no statements")
	}
	for i, st := range p.Statement {
		if st.Effect != "Allow" && st.Effect != "Deny" {
			return nil, fmt.Errorf("statement %d: Effect must be Allow or Deny", i)
		}
		if len(st.Action) == 0 && len(st.NotAction) == 0 {
			return nil, fmt.Errorf("statement %d: Action or NotAction is required", i)
		}
		for op := range st.Condition {
			if _, _, ok := parseOperator(op); !ok {
				return nil, fmt.Errorf("statement %d: unsupported condition operator %q", i, op)
			}
		}
	}
	return &p, nil
}

// MustParse parses a built-in policy.
func MustParse(raw string) *Policy {
	p, err := Parse([]byte(raw))
	if err != nil {
		panic(err)
	}
	return p
}

// Request is what a policy is evaluated against.
type Request struct {
	Action    string // e.g. s3:GetObject
	Resource  string // ARN, e.g. arn:aws:s3:::bucket/key
	Principal string // access key, or "*" for anonymous (bucket policies)
	// Conditions holds condition keys such as aws:SourceIp, s3:prefix.
	Conditions map[string][]string
	// Vars are policy variables (aws:username, aws:userid).
	Vars map[string]string
}

// Evaluate evaluates policies; an explicit Deny anywhere wins.
func Evaluate(req Request, policies ...*Policy) Decision {
	d := NoMatch
	for _, p := range policies {
		if p == nil {
			continue
		}
		for i := range p.Statement {
			st := &p.Statement[i]
			if !st.matches(req) {
				continue
			}
			if st.Effect == "Deny" {
				return Deny
			}
			d = Allow
		}
	}
	return d
}

func (st *Statement) matches(req Request) bool {
	if st.Principal != nil && !matchPrincipal(st.Principal.AWS, req.Principal) {
		return false
	}
	if st.NotPrincipal != nil && matchPrincipal(st.NotPrincipal.AWS, req.Principal) {
		return false
	}
	if len(st.Action) > 0 && !matchAny(st.Action, req.Action, true, nil) {
		return false
	}
	if len(st.NotAction) > 0 && matchAny(st.NotAction, req.Action, true, nil) {
		return false
	}
	if len(st.Resource) > 0 && !matchAny(st.Resource, req.Resource, false, req.Vars) {
		return false
	}
	if len(st.NotResource) > 0 && matchAny(st.NotResource, req.Resource, false, req.Vars) {
		return false
	}
	for op, body := range st.Condition {
		if !evalCondition(op, body, req.Conditions, req.Vars) {
			return false
		}
	}
	return true
}

func matchAny(patterns []string, value string, fold bool, vars map[string]string) bool {
	for _, p := range patterns {
		if p == "*" {
			return true
		}
		p = expandVars(p, vars)
		if fold {
			if Wildcard(strings.ToLower(p), strings.ToLower(value)) {
				return true
			}
		} else if Wildcard(p, value) {
			return true
		}
	}
	return false
}

// matchPrincipal: "*" matches everyone (signed or anonymous); a named
// principal matches the user name or an ARN ending in ":user/<name>".
func matchPrincipal(patterns []string, principal string) bool {
	for _, p := range patterns {
		if p == "*" {
			return true
		}
		if principal == "*" || principal == "" {
			continue
		}
		if p == principal || strings.HasSuffix(p, ":user/"+principal) || Wildcard(p, principal) {
			return true
		}
	}
	return false
}

func expandVars(p string, vars map[string]string) string {
	if !strings.Contains(p, "${") {
		return p
	}
	for k, v := range vars {
		p = strings.ReplaceAll(p, "${"+k+"}", v)
	}
	return p
}

// expandAll substitutes policy variables in values (a copy when any has one).
func expandAll(values []string, vars map[string]string) []string {
	var out []string
	for i, v := range values {
		if e := expandVars(v, vars); e != v {
			if out == nil {
				out = append([]string{}, values...)
			}
			out[i] = e
		}
	}
	if out == nil {
		return values
	}
	return out
}

// Wildcard matches s against pattern with '*' (any run) and '?' (one byte).
func Wildcard(pattern, s string) bool {
	px, sx := 0, 0
	nextPx, nextSx := -1, -1
	for px < len(pattern) || sx < len(s) {
		if px < len(pattern) {
			switch c := pattern[px]; c {
			case '*':
				nextPx, nextSx = px, sx+1
				px++
				continue
			case '?':
				if sx < len(s) {
					px++
					sx++
					continue
				}
			default:
				if sx < len(s) && s[sx] == c {
					px++
					sx++
					continue
				}
			}
		}
		if nextSx > 0 && nextSx <= len(s) {
			px, sx = nextPx, nextSx
			continue
		}
		return false
	}
	return true
}

// parseOperator splits "ForAnyValue:StringLikeIfExists" into its parts.
func parseOperator(op string) (name string, ifExists bool, ok bool) {
	name = op
	if i := strings.Index(name, ":"); i >= 0 { // ForAnyValue: / ForAllValues:
		q := name[:i]
		if q != "ForAnyValue" && q != "ForAllValues" {
			return "", false, false
		}
		name = name[i+1:]
	}
	if strings.HasSuffix(name, "IfExists") {
		name, ifExists = strings.TrimSuffix(name, "IfExists"), true
	}
	switch name {
	case "StringEquals", "StringNotEquals", "StringEqualsIgnoreCase", "StringNotEqualsIgnoreCase",
		"StringLike", "StringNotLike", "IpAddress", "NotIpAddress", "Bool", "Null",
		"NumericEquals", "NumericNotEquals", "NumericLessThan", "NumericLessThanEquals",
		"NumericGreaterThan", "NumericGreaterThanEquals",
		"DateEquals", "DateNotEquals", "DateLessThan", "DateLessThanEquals", "DateGreaterThan", "DateGreaterThanEquals":
		return name, ifExists, true
	}
	return "", false, false
}

// evalCondition evaluates one condition operator. Policy variables
// (${aws:username}) are substituted in the values of string operators, as
// in AWS.
func evalCondition(op string, body CondBody, ctx map[string][]string, vars map[string]string) bool {
	name, ifExists, _ := parseOperator(op)
	for key, want := range body {
		got, present := lookupFold(ctx, key)
		if name == "Null" {
			isNull := !present || len(got) == 0
			if len(want) == 0 || (want[0] == "true") != isNull {
				return false
			}
			continue
		}
		if !present {
			if ifExists {
				continue
			}
			// Negated operators match when the key is absent.
			if strings.Contains(name, "Not") {
				continue
			}
			return false
		}
		if strings.HasPrefix(name, "String") {
			want = expandAll(want, vars)
		}
		if !condValues(name, want, got) {
			return false
		}
	}
	return true
}

func lookupFold(ctx map[string][]string, key string) ([]string, bool) {
	if v, ok := ctx[key]; ok {
		return v, true
	}
	for k, v := range ctx {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return nil, false
}

// condValues: the condition holds if any request value matches any wanted
// value (for negated operators: no request value matches any wanted value).
func condValues(name string, want, got []string) bool {
	negate := strings.Contains(name, "Not")
	base := strings.Replace(strings.Replace(name, "NotEquals", "Equals", 1), "NotLike", "Like", 1)
	if name == "NotIpAddress" {
		base = "IpAddress"
	}
	any := false
	for _, g := range got {
		for _, w := range want {
			if condOne(base, w, g) {
				any = true
			}
		}
	}
	if negate {
		return !any
	}
	return any
}

func condOne(op, want, got string) bool {
	switch op {
	case "StringEquals":
		return want == got
	case "StringEqualsIgnoreCase":
		return strings.EqualFold(want, got)
	case "StringLike":
		return Wildcard(want, got)
	case "Bool":
		return strings.EqualFold(want, got)
	case "IpAddress":
		ip := net.ParseIP(got)
		if ip == nil {
			return false
		}
		if !strings.Contains(want, "/") {
			return net.ParseIP(want).Equal(ip)
		}
		_, n, err := net.ParseCIDR(want)
		return err == nil && n.Contains(ip)
	}
	if strings.HasPrefix(op, "Numeric") {
		w, e1 := strconv.ParseFloat(want, 64)
		g, e2 := strconv.ParseFloat(got, 64)
		if e1 != nil || e2 != nil {
			return false
		}
		return compare(strings.TrimPrefix(op, "Numeric"), g-w)
	}
	if strings.HasPrefix(op, "Date") {
		w, e1 := time.Parse(time.RFC3339, want)
		g, e2 := time.Parse(time.RFC3339, got)
		if e1 != nil || e2 != nil {
			return false
		}
		return compare(strings.TrimPrefix(op, "Date"), float64(g.Sub(w)))
	}
	return false
}

func compare(rel string, diff float64) bool {
	switch rel {
	case "Equals":
		return diff == 0
	case "LessThan":
		return diff < 0
	case "LessThanEquals":
		return diff <= 0
	case "GreaterThan":
		return diff > 0
	case "GreaterThanEquals":
		return diff >= 0
	}
	return false
}

// IsPublic reports whether a bucket policy grants anything to everyone
// without conditions (GetBucketPolicyStatus).
func (p *Policy) IsPublic() bool {
	for _, st := range p.Statement {
		if st.Effect != "Allow" || st.Principal == nil || len(st.Condition) > 0 {
			continue
		}
		for _, a := range st.Principal.AWS {
			if a == "*" {
				return true
			}
		}
	}
	return false
}
