// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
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
}
