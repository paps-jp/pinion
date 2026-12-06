// SPDX-License-Identifier: MIT OR Apache-2.0

package iam

import (
	"math/rand/v2"
	"testing"
)

func TestAllowsAll(t *testing.T) {
	const objects, bucket = "arn:aws:s3:::data/*", "arn:aws:s3:::data"
	for _, c := range []struct {
		name, policy string
		read, list   bool
	}{
		{"whole bucket", `{"Effect":"Allow","Action":["s3:GetObject","s3:ListBucket"],"Resource":["arn:aws:s3:::data","arn:aws:s3:::data/*"]}`, true, true},
		{"everything", `{"Effect":"Allow","Action":"s3:*","Resource":"*"}`, true, true},
		{"every bucket", `{"Effect":"Allow","Action":"s3:Get*","Resource":"arn:aws:s3:::*"}`, true, false},
		{"another bucket", `{"Effect":"Allow","Action":"s3:*","Resource":"arn:aws:s3:::database/*"}`, false, false},
		{"a folder only", `{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/public/*"}`, false, false},
		{"own folder only", `{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/${aws:username}/*"}`, false, false},
		{"one character", `{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/?"}`, false, false},
		{"under a condition", `{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/*","Condition":{"IpAddress":{"aws:SourceIp":"10.0.0.0/8"}}}`, false, false},
		{"a folder denied", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/secret/*"}`, false, true},
		{"denied by pattern", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:Get*","Resource":"arn:aws:s3:::*/secret/*"}`, false, true},
		{"denied under a condition", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:GetObject","Resource":"*","Condition":{"StringEquals":{"s3:ExistingObjectTag/class":"secret"}}}`, false, true},
		{"listing denied under a condition", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:ListBucket","Resource":"arn:aws:s3:::data","Condition":{"StringLike":{"s3:prefix":"secret/*"}}}`, true, false},
		{"another bucket denied", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:*","Resource":["arn:aws:s3:::database/*","arn:aws:s3:::database"]}`, true, true},
		{"another action denied", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:DeleteObject","Resource":"*"}`, true, true},
		{"denied but one folder", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:GetObject","NotResource":"arn:aws:s3:::data/public/*"}`, false, true},
		{"denied but this bucket", `{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","NotAction":"s3:ListBucket","NotResource":"arn:aws:s3:::data/*"}`, true, true},
		{"all but a folder", `{"Effect":"Allow","Action":"s3:GetObject","NotResource":"arn:aws:s3:::data/secret/*"}`, false, false},
		{"all but another bucket", `{"Effect":"Allow","Action":"s3:GetObject","NotResource":"arn:aws:s3:::other/*"}`, true, false},
	} {
		p := MustParse(`{"Version":"2012-10-17","Statement":[` + c.policy + `]}`)
		id := Identity{Username: "alice", policies: []*Policy{p}}
		s := &Store{}
		if got := s.AllowsAll(id, "s3:GetObject", objects); got != c.read {
			t.Errorf("%s: read every object = %v, want %v", c.name, got, c.read)
		}
		if got := s.AllowsAll(id, "s3:ListBucket", bucket); got != c.list {
			t.Errorf("%s: list = %v, want %v", c.name, got, c.list)
		}
	}
	all := MustParse(`{"Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`)
	folder := MustParse(`{"Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/public/*"}]}`)
	s := &Store{}
	if !s.AllowsAll(Identity{Root: true}, "s3:GetObject", objects) {
		t.Error("root is refused")
	}
	if !s.AllowsAll(Identity{unrestricted: true, sessions: []*Policy{all}}, "s3:GetObject", objects) {
		t.Error("a service account of root with an open policy is refused")
	}
	// A session policy limits a service account to a folder.
	if s.AllowsAll(Identity{policies: []*Policy{all}, sessions: []*Policy{folder}}, "s3:GetObject", objects) {
		t.Error("a service account limited to a folder may read every object")
	}
	if s.AllowsAll(Identity{Username: "bob"}, "s3:GetObject", objects) {
		t.Error("a user without policies may read every object")
	}
}

// overlaps and covers agree with Wildcard on every short name: a pattern
// that covers matches them all, and one that does not overlap matches none.
func TestOverlapsCovers(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	chars := "ab/*?"
	var names []string
	var grow func(s string)
	grow = func(s string) {
		if len(s) > 0 {
			names = append(names, s)
		}
		if len(s) < 6 {
			for _, c := range "ab/" {
				grow(s + string(c))
			}
		}
	}
	grow("")
	for k := 0; k < 20000; k++ {
		pattern := make([]byte, r.IntN(7))
		for i := range pattern {
			pattern[i] = chars[r.IntN(len(chars))]
		}
		prefix := []byte("ab/")[:r.IntN(4)]
		p, res := string(pattern), string(prefix)+"*"
		some, every := false, true
		for _, n := range names {
			if Wildcard(p, string(prefix)+n) {
				some = true
			} else {
				every = false
			}
		}
		if overlaps(p, res) != some {
			t.Fatalf("overlaps(%q, %q) = %v, a short name matches: %v", p, res, overlaps(p, res), some)
		}
		if covers(p, res) && !every {
			t.Fatalf("covers(%q, %q) but a short name does not match", p, res)
		}
	}
	for _, c := range []struct {
		p    string
		want bool
	}{{"*", true}, {"arn:aws:s3:::data/*", true}, {"arn:aws:s3:::*", true}, {"arn:aws:s3:::data/?*", true}, {"arn:aws:s3:::data*", true},
		{"arn:aws:s3:::data/a*", false}, {"arn:aws:s3:::data/", false}, {"arn:aws:s3:::data/??*", false}} {
		if covers(c.p, "arn:aws:s3:::data/*") != c.want {
			t.Errorf("covers(%q) != %v", c.p, c.want)
		}
	}
}
