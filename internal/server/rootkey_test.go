// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/server"
)

// A root password change with PINION_ROOT_PASSWORD_OLD re-encrypts the
// replication targets and the approval requests, not only the IAM data.
func TestRootPasswordChangeReencryptsTargetsAndApprovals(t *testing.T) {
	const oldPW, newPW = "the-old-root-password", "the-new-root-password"
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := server.Config{Drives: []string{dir}, RootUser: "rootuser", RootPassword: oldPW, Region: "us-east-1", Log: log}
	inst, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	inst.Close()
	conf := filepath.Join(dir, ".pinion.sys", "config")
	// A replication target and an approval request as the server stores them.
	targets, _ := json.Marshal([]replication.Target{{ID: "dr", Endpoint: "http://127.0.0.1:1", Bucket: "b", AccessKey: "ak", SecretKey: "sk-secret"}})
	write := func(name string, pt []byte) {
		t.Helper()
		sealed, err := iam.Seal(pt, oldPW)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(filepath.Join(conf, name)), 0o700)
		if err := os.WriteFile(filepath.Join(conf, name), sealed, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("replication.json", targets)
	req, _ := json.Marshal(map[string]any{"id": "apr-test", "tool": "delete_object", "status": "pending"})
	write(filepath.Join("approvals", "apr-test"), req)

	cfg.RootPassword, cfg.RootPasswordOld = newPW, oldPW
	inst, err = server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !inst.Replication.KnownTarget("dr") {
		t.Fatal("target lost after the change")
	}
	inst.Close()
	for _, f := range []string{"replication.json", filepath.Join("approvals", "apr-test")} {
		raw, err := os.ReadFile(filepath.Join(conf, f))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := iam.OpenSealed(raw, newPW); err != nil {
			t.Fatalf("%s is not sealed with the new root password: %v", f, err)
		}
	}

	// Without the old password, the server still reads them.
	cfg.RootPasswordOld = ""
	inst, err = server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()
	if !inst.Replication.KnownTarget("dr") {
		t.Fatal("target lost after a restart")
	}
	if _, err := inst.Approvals.Get("apr-test"); err != nil {
		t.Fatalf("approval after a restart: %v", err)
	}
}
