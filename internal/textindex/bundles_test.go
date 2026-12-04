// SPDX-License-Identifier: MIT OR Apache-2.0

package textindex

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

// Bundle settings: a field names one member (a string) or several (a
// list), and keeps that form when stored.
func TestValidateBundles(t *testing.T) {
	var bs []storage.TextBundle
	raw := `[{"match": "pages/*.jsonl", "key": "crawl_id", "group": "site", "time": "fetched_at",
		"fields": {"title": "title", "heading": ["h1", "ld"], "body": "body"}, "attrs": ["image_ids"]}]`
	if err := json.Unmarshal([]byte(raw), &bs); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBundles(bs); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(bs[0].Fields)
	if string(out) != `{"body":"body","heading":["h1","ld"],"title":"title"}` {
		t.Fatalf("stored: %s", out)
	}
	for _, f := range []storage.TextMembers{{}, {""}, {"h1", ""}} {
		b := bs[0]
		b.Fields = map[string]storage.TextMembers{"heading": f}
		if ValidateBundles([]storage.TextBundle{b}) == nil {
			t.Fatalf("fields %q accepted", f)
		}
	}
	if err := json.Unmarshal([]byte(`[{"fields": {"body": 3}}]`), &bs); err == nil {
		t.Fatal("a number as a member was accepted")
	}
}

type listLayer struct {
	Layer
	objs    []storage.ObjectInfo
	bundles []storage.TextBundle
}

func (l listLayer) ListObjects(context.Context, string, string, string, string, int) (storage.ListResult, error) {
	return storage.ListResult{Objects: l.objs}, nil
}

func (l listLayer) GetBucketConfig(context.Context, string) (storage.BucketConfig, error) {
	return storage.BucketConfig{TextIndex: &storage.BucketTextIndex{Bundles: l.bundles}}, nil
}

// The estimate counts the objects a bundle matches whatever their type
// (gzip bundles), with the bundles set or about to be set.
func TestEstimateBundles(t *testing.T) {
	objs := []storage.ObjectInfo{
		{Key: "notes.txt", ContentType: "text/plain", Size: 10},
		{Key: "crawl/1.jsonl.gz", ContentType: "application/gzip", Size: 100},
		{Key: "photo.jpg", ContentType: "image/jpeg", Size: 1000},
	}
	gz := []storage.TextBundle{{Match: "crawl/*.jsonl.gz"}}
	f := &Feeder{Layer: listLayer{objs: objs, bundles: gz}}
	for name, run := range map[string]func() (Estimate, error){
		"set": func() (Estimate, error) { return f.Estimate(context.Background(), "b") },
		"to be set": func() (Estimate, error) {
			return (&Feeder{Layer: listLayer{objs: objs}}).EstimateWith(context.Background(), "b", gz)
		},
	} {
		e, err := run()
		if err != nil || e.Objects != 3 || e.IndexableObjects != 2 || e.IndexableBytes != 110 {
			t.Fatalf("%s: %+v %v", name, e, err)
		}
	}
	if e, _ := (&Feeder{Layer: listLayer{objs: objs}}).Estimate(context.Background(), "b"); e.IndexableObjects != 1 {
		t.Fatalf("no bundles: %+v", e)
	}
}
