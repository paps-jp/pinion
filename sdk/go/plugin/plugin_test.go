// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !wasip1

package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMessagesRoundTrip(t *testing.T) {
	w := WriteRequest{Operation: "PutObject", Bucket: "b", Key: "k", Size: -1, ContentType: "text/plain",
		Metadata: map[string]string{"owner": "a"}, Tags: map[string]string{"t": "1"}, Principal: "p", SourceIP: "1.2.3.4",
		Config: map[string]string{"max": "10"}}
	var w2 WriteRequest
	if err := w2.Unmarshal(w.Marshal()); err != nil || w2.Size != -1 || w2.Metadata["owner"] != "a" || w2.Config["max"] != "10" || w2.SourceIP != "1.2.3.4" {
		t.Fatalf("write request: %+v %v", w2, err)
	}
	e := EventRequest{Events: []Event{{Name: "s3:ObjectCreated:Put", Key: "x", Size: 3}, {Name: "s3:ObjectRemoved:Delete", Key: "y"}}}
	var e2 EventRequest
	if err := e2.Unmarshal(e.Marshal()); err != nil || len(e2.Events) != 2 || e2.Events[1].Key != "y" || e2.Events[0].Size != 3 {
		t.Fatalf("events: %+v %v", e2, err)
	}
	var sr SearchTextRequest
	if err := sr.Unmarshal((&SearchTextRequest{Term: "t", Offset: 3, Cursor: "c1"}).Marshal()); err != nil || sr.Cursor != "c1" || sr.Offset != 3 {
		t.Fatalf("search request: %+v %v", sr, err)
	}
	var sres SearchTextResponse
	if err := sres.Unmarshal((&SearchTextResponse{Truncated: true, Cursor: "c2"}).Marshal()); err != nil || sres.Cursor != "c2" || !sres.Truncated {
		t.Fatalf("search response: %+v %v", sres, err)
	}
	if err := new(WriteRequest).Unmarshal([]byte{0x1a, 0x05, 'a'}); err == nil {
		t.Fatal("truncated message accepted")
	}
}

func frame(b []byte) []byte {
	var h [5]byte
	binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
	return append(h[:], b...)
}

func TestServeGRPC(t *testing.T) {
	HandleWrite(func(r *WriteRequest) *WriteResponse {
		if strings.HasSuffix(r.Key, ".exe") {
			return Deny("no executables")
		}
		if r.Key == "panic" {
			panic("boom")
		}
		return Allow()
	})
	SetInfo("guard", "1.2.3")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	go Serve(ln, "tok", pw)
	line, _ := bufio.NewReader(pr).ReadString('\n')
	addr := strings.TrimSpace(strings.TrimPrefix(line, "pinion-plugin|1|tcp|"))
	if !strings.HasPrefix(line, "pinion-plugin|1|tcp|127.0.0.1:") {
		t.Fatalf("handshake %q", line)
	}
	tr := &http.Transport{}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetUnencryptedHTTP2(true)
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	call := func(method, token string, req []byte) (string, []byte) {
		hr, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+addr+method, bytes.NewReader(frame(req)))
		hr.Header.Set("Content-Type", "application/grpc")
		hr.Header.Set("Authorization", "Bearer "+token)
		resp, err := hc.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		status := resp.Header.Get("Grpc-Status")
		if status == "" {
			status = resp.Trailer.Get("Grpc-Status")
		}
		if len(body) >= 5 {
			body = body[5:]
		}
		return status, body
	}
	st, body := call("/pinion.plugin.v1.Plugin/BeforeWrite", "tok", (&WriteRequest{Key: "a.exe"}).Marshal())
	var res WriteResponse
	if err := res.Unmarshal(body); st != "0" || err != nil || res.Allow || res.Reason != "no executables" {
		t.Fatalf("deny: %s %+v %v", st, res, err)
	}
	st, body = call("/pinion.plugin.v1.Plugin/BeforeWrite", "tok", (&WriteRequest{Key: "panic"}).Marshal())
	res = WriteResponse{}
	if res.Unmarshal(body); st != "0" || res.Allow || !strings.Contains(res.Reason, "boom") {
		t.Fatalf("panic: %s %+v", st, res)
	}
	if st, _ := call("/pinion.plugin.v1.Plugin/BeforeWrite", "wrong", nil); st != "16" {
		t.Fatalf("bad token: %s", st)
	}
	if st, _ := call("/pinion.plugin.v1.Plugin/Transform", "tok", nil); st != "12" {
		t.Fatalf("unimplemented: %s", st)
	}
	st, body = call("/pinion.plugin.v1.Plugin/Info", "tok", nil)
	var info InfoResponse
	if info.Unmarshal(body); st != "0" || info.Name != "guard" || info.APIs[0] != "hook/v1" {
		t.Fatalf("info: %+v", info)
	}
}
