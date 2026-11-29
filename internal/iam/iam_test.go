// SPDX-License-Identifier: MIT OR Apache-2.0

package iam

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWildcard(t *testing.T) {
	cases := []struct {
		p, s string
		ok   bool
	}{
		{"*", "", true}, {"a*", "abc", true}, {"*c", "abc", true}, {"a*c", "abbbc", true},
		{"a?c", "abc", true}, {"a?c", "ac", false}, {"arn:aws:s3:::b/*", "arn:aws:s3:::b/x/y", true},
		{"arn:aws:s3:::b/*", "arn:aws:s3:::bb/x", false}, {"*a*b*", "xxaxxbxx", true}, {"ab", "abc", false},
	}
	for _, c := range cases {
		if Wildcard(c.p, c.s) != c.ok {
			t.Errorf("Wildcard(%q,%q) != %v", c.p, c.s, c.ok)
		}
	}
}

func TestEvaluate(t *testing.T) {
	p := MustParse(`{"Version":"2012-10-17","Statement":[
		{"Effect":"Allow","Action":"s3:*","Resource":"arn:aws:s3:::data/*"},
		{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":"arn:aws:s3:::data","Condition":{"StringLike":{"s3:prefix":["public/*"]}}},
		{"Effect":"Deny","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::data/keep/*"},
		{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::lan/*","Condition":{"IpAddress":{"aws:SourceIp":"10.0.0.0/8"}}},
		{"Effect":"Deny","Action":"s3:*","Resource":"arn:aws:s3:::secure/*","Condition":{"Bool":{"aws:SecureTransport":"false"}}},
		{"Effect":"Allow","Action":"s3:*","Resource":"arn:aws:s3:::secure/*"},
		{"Effect":"Allow","Action":"s3:PutObject","Resource":"arn:aws:s3:::home/${aws:username}/*"},
		{"Effect":"Allow","Action":"s3:ListBucket","Resource":"arn:aws:s3:::home","Condition":{"StringLike":{"s3:prefix":["${aws:username}/*"]}}},
		{"Effect":"Deny","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/*","Condition":{"StringEquals":{"s3:ExistingObjectTag/owner":"x-${aws:username}"}}}
	]}`)
	req := func(a, r string, cond map[string][]string) Request {
		return Request{Action: a, Resource: r, Conditions: cond, Vars: map[string]string{"aws:username": "alice"}}
	}
	cases := []struct {
		name string
		r    Request
		want Decision
	}{
		{"allow object", req("s3:GetObject", "arn:aws:s3:::data/a.txt", nil), Allow},
		{"action case-insensitive", req("S3:getobject", "arn:aws:s3:::data/a.txt", nil), Allow},
		{"other bucket", req("s3:GetObject", "arn:aws:s3:::other/a", nil), NoMatch},
		{"explicit deny wins", req("s3:DeleteObject", "arn:aws:s3:::data/keep/x", nil), Deny},
		{"prefix condition ok", req("s3:ListBucket", "arn:aws:s3:::data", map[string][]string{"s3:prefix": {"public/2026"}}), Allow},
		{"prefix condition no", req("s3:ListBucket", "arn:aws:s3:::data", map[string][]string{"s3:prefix": {"private/"}}), NoMatch},
		{"prefix absent", req("s3:ListBucket", "arn:aws:s3:::data", nil), NoMatch},
		{"ip inside", req("s3:GetObject", "arn:aws:s3:::lan/x", map[string][]string{"aws:SourceIp": {"10.1.2.3"}}), Allow},
		{"ip outside", req("s3:GetObject", "arn:aws:s3:::lan/x", map[string][]string{"aws:SourceIp": {"192.168.0.1"}}), NoMatch},
		{"insecure denied", req("s3:GetObject", "arn:aws:s3:::secure/x", map[string][]string{"aws:SecureTransport": {"false"}}), Deny},
		{"secure allowed", req("s3:GetObject", "arn:aws:s3:::secure/x", map[string][]string{"aws:SecureTransport": {"true"}}), Allow},
		{"policy variable", req("s3:PutObject", "arn:aws:s3:::home/alice/f", nil), Allow},
		{"policy variable other user", req("s3:PutObject", "arn:aws:s3:::home/bob/f", nil), NoMatch},
		{"variable in condition", req("s3:ListBucket", "arn:aws:s3:::home", map[string][]string{"s3:prefix": {"alice/docs/"}}), Allow},
		{"variable in condition other user", req("s3:ListBucket", "arn:aws:s3:::home", map[string][]string{"s3:prefix": {"bob/"}}), NoMatch},
		{"variable in condition literal", req("s3:ListBucket", "arn:aws:s3:::home", map[string][]string{"s3:prefix": {"${aws:username}/x"}}), NoMatch},
		{"variable in StringEquals", req("s3:GetObject", "arn:aws:s3:::data/a", map[string][]string{"s3:ExistingObjectTag/owner": {"x-alice"}}), Deny},
	}
	for _, c := range cases {
		if got := Evaluate(c.r, p); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	if _, err := Parse([]byte(`{"Statement":[{"Effect":"Maybe","Action":"s3:*"}]}`)); err == nil {
		t.Error("invalid effect accepted")
	}
	if _, err := Parse([]byte(`{"Statement":[{"Effect":"Allow","Action":"s3:*","Condition":{"Bogus":{"a":"b"}}}]}`)); err == nil {
		t.Error("unknown condition operator accepted")
	}
	pub := MustParse(`{"Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::b/*"}]}`)
	if !pub.IsPublic() || Evaluate(Request{Action: "s3:GetObject", Resource: "arn:aws:s3:::b/x", Principal: "*"}, pub) != Allow {
		t.Error("public bucket policy")
	}
}

func TestStoreLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "iam.json")
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	s, err := Open(Options{Path: path, RootAccessKey: "root", RootSecretKey: "root-secret-1", Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutPolicy("data-rw", []byte(`{"Statement":[{"Effect":"Allow","Action":"s3:*","Resource":["arn:aws:s3:::data","arn:aws:s3:::data/*"]}]}`)); err != nil {
		t.Fatal(err)
	}
	u, err := s.AddUser("alice", "", []string{"readonly"})
	if err != nil || len(u.SecretKey) < 20 {
		t.Fatalf("add user: %v", err)
	}
	if _, err := s.AddUser("alice", "x12345678", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate user: %v", err)
	}
	if _, err := s.AddUser("bob", "bob-secret", []string{"nope"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown policy: %v", err)
	}
	if _, err := s.PutGroup("devs", GroupUpdate{Members: &[]string{"alice"}, Policies: &[]string{"data-rw"}}, true); err != nil {
		t.Fatal(err)
	}
	id, ok := s.Identity("alice")
	if !ok || len(id.Groups) != 1 {
		t.Fatalf("identity: %+v", id)
	}
	if d := s.Authorize(id, Request{Action: "s3:PutObject", Resource: "arn:aws:s3:::data/x"}); d != Allow {
		t.Fatalf("group policy: %v", d)
	}
	if d := s.Authorize(id, Request{Action: "s3:PutObject", Resource: "arn:aws:s3:::other/x"}); d != NoMatch {
		t.Fatalf("outside policy: %v", d)
	}
	if err := s.RemovePolicy("data-rw"); !errors.Is(err, ErrPolicyInUse) {
		t.Fatalf("remove attached policy: %v", err)
	}
	// Service account restricted by an inline policy and an expiration.
	exp := now.Add(time.Hour)
	sa, err := s.AddServiceAccount(ServiceAccount{Parent: "alice", Expiration: &exp,
		Policy: []byte(`{"Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::data/*"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	sid, ok := s.Identity(sa.AccessKey)
	if !ok {
		t.Fatal("service account identity")
	}
	if d := s.Authorize(sid, Request{Action: "s3:GetObject", Resource: "arn:aws:s3:::data/x"}); d != Allow {
		t.Fatalf("svc allowed: %v", d)
	}
	if d := s.Authorize(sid, Request{Action: "s3:PutObject", Resource: "arn:aws:s3:::data/x"}); d != NoMatch {
		t.Fatalf("svc restricted: %v", d)
	}
	if _, ok := s.Lookup(sa.AccessKey); !ok {
		t.Fatal("svc lookup")
	}
	now = now.Add(2 * time.Hour)
	if _, ok := s.Lookup(sa.AccessKey); ok {
		t.Fatal("expired service account still valid")
	}
	// Disabled users cannot authenticate.
	dis := StatusDisabled
	s.UpdateUser("alice", UserUpdate{Status: &dis})
	if _, ok := s.Lookup("alice"); ok {
		t.Fatal("disabled user authenticated")
	}

	// Persistence: encrypted at rest, readable with the same root secret.
	raw, _ := os.ReadFile(path)
	if len(raw) == 0 || containsBytes(raw, "data-rw") {
		t.Fatal("IAM file is not encrypted")
	}
	s2, err := Open(Options{Path: path, RootAccessKey: "root", RootSecretKey: "root-secret-1"})
	if err != nil || len(s2.ListUsers()) != 1 {
		t.Fatalf("reopen: %v", err)
	}
	// A new root secret needs the old one once.
	if _, err := Open(Options{Path: path, RootAccessKey: "root", RootSecretKey: "root-secret-2"}); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong secret: %v", err)
	}
	if _, err := Open(Options{Path: path, RootAccessKey: "root", RootSecretKey: "root-secret-2", OldRootSecret: "root-secret-1"}); err != nil {
		t.Fatalf("re-encrypt: %v", err)
	}
	if _, err := Open(Options{Path: path, RootAccessKey: "root", RootSecretKey: "root-secret-2"}); err != nil {
		t.Fatalf("after re-encrypt: %v", err)
	}
}

func containsBytes(b []byte, s string) bool {
	for i := 0; i+len(s) <= len(b); i++ {
		if string(b[i:i+len(s)]) == s {
			return true
		}
	}
	return false
}
