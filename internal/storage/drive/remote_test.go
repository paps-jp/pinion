// SPDX-License-Identifier: MIT OR Apache-2.0

package drive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/paps-jp/pinion/internal/rpc"
)

func TestRemoteDrive(t *testing.T) {
	key := rpc.Key("ak", "sk")
	local, err := NewLocal(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer(key)
	NewService(map[string]Drive{"/data1": local}).Register(srv)
	ts := httptest.NewUnstartedServer(srv)
	ts.Config.Protocols = new(http.Protocols)
	ts.Config.Protocols.SetUnencryptedHTTP2(true)
	ts.Start()
	defer ts.Close()

	ctx := context.Background()
	d := NewRemote(rpc.NewClient(ts.URL, key, rpc.NewTransport(nil)), "/data1")
	if err := d.WriteFile(ctx, "a/b/meta.json", []byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	if b, err := d.ReadFile(ctx, "a/b/meta.json"); err != nil || string(b) != `{"x":1}` {
		t.Fatalf("read: %q %v", b, err)
	}
	if b, err := d.ReadFile(ctx, "empty"); !IsNotFound(err) {
		t.Fatalf("missing file: %q %v", b, err)
	}
	d.WriteFile(ctx, "empty", nil)
	if b, err := d.ReadFile(ctx, "empty"); err != nil || len(b) != 0 {
		t.Fatalf("empty file: %v", err)
	}
	big := bytes.Repeat([]byte("0123456789"), 300000)
	w, err := d.Create(ctx, "tmp/big")
	if err != nil {
		t.Fatal(err)
	}
	w.Write(big[:7])
	w.Write(big[7:])
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	rd, err := d.Open(ctx, "tmp/big", 5, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rd)
	rd.Close()
	if err != nil || !bytes.Equal(got, big[5:2_000_005]) {
		t.Fatalf("range read: %d %v", len(got), err)
	}
	if err := d.Rename(ctx, "tmp/big", "x/y/big"); err != nil {
		t.Fatal(err)
	}
	if fi, err := d.Stat(ctx, "x/y/big"); err != nil || fi.Size != int64(len(big)) {
		t.Fatalf("stat: %+v %v", fi, err)
	}
	ents, err := d.List(ctx, "x")
	if err != nil || len(ents) != 1 || ents[0].Name != "y" || !ents[0].Dir {
		t.Fatalf("list: %+v %v", ents, err)
	}
	if info, err := d.Info(ctx); err != nil || !info.Online || info.Total == 0 {
		t.Fatalf("info: %+v %v", info, err)
	}
	if err := d.Remove(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(ctx, "x/y/big"); !IsNotFound(err) {
		t.Fatalf("after remove: %v", err)
	}
	unknown := NewRemote(rpc.NewClient(ts.URL, key, rpc.NewTransport(nil)), "/nope")
	if _, err := unknown.ReadFile(ctx, "a"); err == nil || IsNotFound(err) {
		t.Fatalf("unknown drive: %v", err)
	}
	ts.Close()
	if _, err := d.ReadFile(ctx, "a/b/meta.json"); !errors.Is(err, ErrOffline) {
		t.Fatalf("node down: %v", err)
	}
	// Fails fast while the node is marked down.
	if _, err := d.Stat(ctx, "a"); !errors.Is(err, ErrOffline) {
		t.Fatalf("backoff: %v", err)
	}
}
