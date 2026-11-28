// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The "get-vanilla" case of the AWS Signature Version 4 test suite.
func TestSignVector(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	Sign(req, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "service",
		time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization:\n got %s\nwant %s", got, want)
	}
}

func TestClient(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/pinion/admin/v1/search":
			if r.URL.Query().Get("q") != "tag.a=b" {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "InvalidQuery", "message": "bad", "hint": "fix it"}})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"objects": []map[string]any{{"bucket": "b", "key": "k", "size": 3}}, "scanned": 9})
		default:
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()
	c := New(ts.URL, "ak", "sk")
	res, err := c.Search(context.Background(), "b", "tag.a=b", 10, "")
	if err != nil || len(res.Objects) != 1 || res.Scanned != 9 {
		t.Fatalf("search: %+v %v", res, err)
	}
	_, err = c.Search(context.Background(), "", "nope", 0, "")
	if e, ok := err.(*Error); !ok || e.Code != "InvalidQuery" || !strings.Contains(e.Error(), "fix it") {
		t.Fatalf("error: %v", err)
	}
}
