// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/minioformat"
)

func TestImportServiceAccounts(t *testing.T) {
	store, err := iam.Open(iam.Options{RootAccessKey: "minioadmin", RootSecretKey: "minioadmin-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddUser("app", "app-secret-key", []string{"readwrite"}); err != nil {
		t.Fatal(err)
	}
	pol := json.RawMessage(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::b1/*"]}]}`)
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	in := []minioformat.IAMServiceAccount{
		{AccessKey: "backup", SecretKey: "backup-secret-key-0123456789", Parent: "minioadmin", Name: "nightly", Policy: pol, Enabled: true},
		{AccessKey: "appkey", SecretKey: "appkey-secret-key-0123456789", Parent: "app", Enabled: false},
		{AccessKey: "temp", SecretKey: "temp-secret-key-0123456789", Parent: "minioadmin", Expiration: &future, Enabled: true},
		{AccessKey: "gone", SecretKey: "gone-secret-key-0123456789", Parent: "minioadmin", Expiration: &past, Enabled: true},
		{AccessKey: "orphan", SecretKey: "orphan-secret-key-0123456789", Parent: "nobody", Enabled: true},
	}
	importServiceAccounts(store, in, []string{"unreadable"}, nil)

	sa, err := store.GetServiceAccount("backup")
	if err != nil || sa.Parent != "minioadmin" || sa.Name != "nightly" || sa.Status != iam.StatusEnabled || string(sa.Policy) != string(pol) {
		t.Fatalf("backup: %+v %v", sa, err)
	}
	if c, ok := store.Lookup("backup"); !ok || c.SecretKey != "backup-secret-key-0123456789" {
		t.Fatal("backup secret not kept")
	}
	// The embedded policy restricts a service account of root.
	id, _ := store.Identity("backup")
	if store.Authorize(id, iam.Request{Action: "s3:GetObject", Resource: "arn:aws:s3:::b1/x"}) != iam.Allow {
		t.Error("allowed action denied")
	}
	if store.Authorize(id, iam.Request{Action: "s3:PutObject", Resource: "arn:aws:s3:::b1/x"}) == iam.Allow {
		t.Error("embedded policy not applied")
	}
	if sa, err := store.GetServiceAccount("appkey"); err != nil || sa.Parent != "app" || sa.Status != iam.StatusDisabled {
		t.Fatalf("appkey: %+v %v", sa, err)
	}
	if _, ok := store.Lookup("appkey"); ok {
		t.Error("disabled account usable")
	}
	if sa, err := store.GetServiceAccount("temp"); err != nil || sa.Expiration == nil {
		t.Fatalf("temp: %+v %v", sa, err)
	}
	for _, ak := range []string{"gone", "orphan"} {
		if _, err := store.GetServiceAccount(ak); err == nil {
			t.Errorf("%s imported", ak)
		}
	}

	// A second start leaves existing (possibly changed) accounts alone.
	store.SetServiceAccountStatus("backup", iam.StatusDisabled)
	importServiceAccounts(store, in, nil, nil)
	if sa, _ := store.GetServiceAccount("backup"); sa.Status != iam.StatusDisabled {
		t.Error("re-import overwrote an existing account")
	}
}
