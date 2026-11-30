// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseIAM(t *testing.T) {
	u, err := parseIdentity([]byte(`{"version":1,"credentials":{"accessKey":"app","secretKey":"app-secret-key","expiration":"1970-01-01T00:00:00Z","status":"on"},"updatedAt":"2026-01-15T06:00:00Z"}`))
	if err != nil || u.AccessKey != "app" || u.SecretKey != "app-secret-key" || !u.Enabled {
		t.Fatalf("%+v %v", u, err)
	}
	if u, _ := parseIdentity([]byte(`{"credentials":{"accessKey":"x","secretKey":"y","status":"off"}}`)); u.Enabled {
		t.Error("status off is enabled")
	}
	if _, err := parseIdentity([]byte("\x00\x01binary")); err == nil {
		t.Error("encrypted identity accepted")
	}
	if p := parsePolicyDB([]byte(`{"version":1,"policy":"readwrite, diagnostics","updatedAt":"2026-01-15T06:00:00Z"}`)); !reflect.DeepEqual(p, []string{"readwrite", "diagnostics"}) {
		t.Errorf("policies %v", p)
	}
	// The captured deployments have no IAM users.
	d, err := Open(drivesOf(t, corpusDir(t)+"/obs1/data"))
	if err != nil {
		t.Fatal(err)
	}
	if users, skipped, err := d.IAMUsers(); err != nil || len(users)+len(skipped) != 0 {
		t.Fatalf("%v %v %v", users, skipped, err)
	}
	if accounts, skipped, err := d.IAMServiceAccounts(); err != nil || len(accounts)+len(skipped) != 0 {
		t.Fatalf("%v %v %v", accounts, skipped, err)
	}
}

func jwt(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"HS512","typ":"JWT"}`)) + "." + enc(b) + ".c2lnbmF0dXJl"
}

func identityJSON(t *testing.T, cred map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"version": 1, "credentials": cred, "updatedAt": "2026-11-28T17:02:27Z"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The layout observed on MinIO RELEASE.2025-09-07 (see docs/minio-format.md).
func TestParseServiceAccount(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	oldPol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::a/*"]}]}`
	newPol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::a/*","arn:aws:s3:::b/*"]}]}`
	base := func() map[string]any {
		return map[string]any{"accessKey": "pipeline-backup", "secretKey": "s3cr3t-s3cr3t", "expiration": "1970-01-01T00:00:00Z",
			"status": "on", "parentUser": "minioadmin", "name": "nightly"}
	}

	// The token payload wins over the stale "claims" copy.
	c := base()
	c["claims"] = map[string]any{"parent": "minioadmin", "sa-policy": "embedded-policy", "sessionPolicy": b64([]byte(oldPol))}
	c["sessionToken"] = jwt(t, map[string]any{"accessKey": "pipeline-backup", "parent": "minioadmin", "sa-policy": "embedded-policy", "sessionPolicy": b64([]byte(newPol))})
	sa, err := parseServiceAccount(identityJSON(t, c))
	if err != nil {
		t.Fatal(err)
	}
	if sa.AccessKey != "pipeline-backup" || sa.SecretKey != "s3cr3t-s3cr3t" || sa.Parent != "minioadmin" || sa.Name != "nightly" ||
		!sa.Enabled || sa.Expiration != nil || string(sa.Policy) != newPol {
		t.Fatalf("%+v", sa)
	}

	// Without a readable token, the "claims" copy is used.
	c["sessionToken"] = "garbage"
	if sa, err := parseServiceAccount(identityJSON(t, c)); err != nil || string(sa.Policy) != oldPol {
		t.Fatalf("%+v %v", sa, err)
	}

	// Inherited policy, expiry, disabled, parent from the claims.
	c = base()
	delete(c, "parentUser")
	c["status"] = "off"
	c["expiration"] = "2030-01-02T03:04:05Z"
	c["sessionToken"] = jwt(t, map[string]any{"parent": "app", "sa-policy": "inherited-policy"})
	sa, err = parseServiceAccount(identityJSON(t, c))
	if err != nil || sa.Policy != nil || sa.Parent != "app" || sa.Enabled || sa.Expiration == nil || sa.Expiration.Year() != 2030 {
		t.Fatalf("%+v %v", sa, err)
	}

	// Never imported with unknown rights.
	for name, claims := range map[string]map[string]any{
		"no sa-policy":       {"parent": "minioadmin"},
		"unknown sa-policy":  {"parent": "minioadmin", "sa-policy": "something-new"},
		"bad embedded":       {"parent": "minioadmin", "sa-policy": "embedded-policy", "sessionPolicy": "!!"},
		"embedded, not JSON": {"parent": "minioadmin", "sa-policy": "embedded-policy", "sessionPolicy": b64([]byte("nope"))},
	} {
		c := base()
		c["sessionToken"] = jwt(t, claims)
		if _, err := parseServiceAccount(identityJSON(t, c)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c = base()
	delete(c, "secretKey")
	if _, err := parseServiceAccount(identityJSON(t, c)); err == nil {
		t.Error("identity without secret accepted")
	}
	if _, err := parseServiceAccount([]byte("\x00\x01binary")); err == nil {
		t.Error("encrypted identity accepted")
	}
}
