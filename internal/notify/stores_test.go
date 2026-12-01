// SPDX-License-Identifier: MIT OR Apache-2.0

package notify

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testMessage(t *testing.T, event, bucket, key string) []byte {
	t.Helper()
	var r Record
	r.EventTime = "2026-12-01T09:00:00.000Z"
	r.EventName = strings.TrimPrefix(event, "s3:")
	r.S3.Bucket.Name, r.S3.Object.Key = bucket, key
	raw, err := json.Marshal(Message{EventName: event, Key: bucket + "/" + key, Records: []Record{r}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type esCall struct {
	Method, Path, Auth string
	Body               map[string]any
}

func fakeES(t *testing.T) (*httptest.Server, func() []esCall) {
	var mu sync.Mutex
	var calls []esCall
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := esCall{Method: r.Method, Path: r.URL.EscapedPath()}
		if u, p, ok := r.BasicAuth(); ok {
			c.Auth = u + ":" + p
		}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			json.Unmarshal(b, &c.Body)
		}
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "missing") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.Contains(r.URL.Path, "broken") {
			http.Error(w, `{"error":"mapper_parsing_exception"}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(ts.Close)
	return ts, func() []esCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]esCall(nil), calls...)
	}
}

func TestElasticsearchNamespace(t *testing.T) {
	ts, calls := fakeES(t)
	s, err := newESSender(ElasticsearchTarget{URL: ts.URL + "/", Index: "events", Username: "elastic", Password: "pw"}, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.send(ctx, testMessage(t, "s3:ObjectCreated:Put", "photos", "a b/c.jpg"), "photos/a b/c.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := s.send(ctx, testMessage(t, "s3:ObjectRemoved:Delete", "photos", "a b/c.jpg"), "photos/a b/c.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := s.send(ctx, testMessage(t, "s3:ObjectRemoved:Delete", "photos", "missing"), "photos/missing"); err != nil {
		t.Fatalf("deleting a missing document: %v", err)
	}
	long := strings.Repeat("k", 600)
	if err := s.send(ctx, testMessage(t, "s3:ObjectCreated:Put", "photos", long), "photos/"+long); err != nil {
		t.Fatal(err)
	}
	if err := s.send(ctx, testMessage(t, "s3:ObjectCreated:Put", "photos", "broken"), "photos/broken"); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("server error: %v", err)
	}
	c := calls()
	if c[0].Method != http.MethodPut || c[0].Path != "/events/_doc/photos%2Fa%20b%2Fc.jpg" || c[0].Auth != "elastic:pw" || c[0].Body["Key"] != "photos/a b/c.jpg" {
		t.Fatalf("put: %+v", c[0])
	}
	if c[1].Method != http.MethodDelete || c[1].Path != "/events/_doc/photos%2Fa%20b%2Fc.jpg" {
		t.Fatalf("delete: %+v", c[1])
	}
	if c[3].Path != "/events/_doc/"+docID("photos/"+long) || len(docID("photos/"+long)) != 64 {
		t.Fatalf("long key: %+v", c[3])
	}
}

func TestElasticsearchAccess(t *testing.T) {
	ts, calls := fakeES(t)
	s, err := newESSender(ElasticsearchTarget{URL: ts.URL, Index: "audit", Format: "access"}, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range []string{"s3:ObjectCreated:Put", "s3:ObjectRemoved:Delete"} {
		if err := s.send(context.Background(), testMessage(t, ev, "b", "k"), "b/k"); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range calls() {
		if c.Method != http.MethodPost || c.Path != "/audit/_doc" || c.Body["event_time"] != "2026-12-01T09:00:00Z" || c.Body["Records"] == nil {
			t.Fatalf("access: %+v", c)
		}
	}
}

func TestStoreValidation(t *testing.T) {
	bad := []func() error{
		func() error { _, err := newESSender(ElasticsearchTarget{URL: "ftp://x", Index: "i"}, nil); return err },
		func() error {
			_, err := newESSender(ElasticsearchTarget{URL: "http://x", Index: "Upper"}, nil)
			return err
		},
		func() error {
			_, err := newESSender(ElasticsearchTarget{URL: "http://x", Index: "i", Format: "other"}, nil)
			return err
		},
		func() error { _, err := newRedisSender(RedisTarget{Address: "x:1"}); return err },
		func() error { _, err := newMQTTSender(MQTTTarget{Broker: "tcp://x:1"}); return err },
		func() error {
			_, err := newPGSender(PostgresTarget{ConnectionString: "host=x", Table: `t"; DROP TABLE x; --`})
			return err
		},
	}
	for i, f := range bad {
		if f() == nil {
			t.Errorf("case %d: no error", i)
		}
	}
	if _, err := newPGSender(PostgresTarget{ConnectionString: "postgres://u:p@h/db", Table: "public.events"}); err != nil {
		t.Errorf("schema.table: %v", err)
	}
	if got := redact("amqp://user:secret@host:5672/"); strings.Contains(got, "secret") {
		t.Errorf("redact: %s", got)
	}
	for _, typ := range []string{TypeElasticsearch, TypeRedis, TypeMQTT, TypeAMQP, TypePostgres} {
		if id, ok := TargetID("arn:minio:sqs::one:" + typ); !ok || id != "one" {
			t.Errorf("ARN of %s: %q %v", typ, id, ok)
		}
	}
}

// fakeRedis answers RESP commands and records them.
func fakeRedis(t *testing.T) (string, func() [][]string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var cmds [][]string
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil || !strings.HasPrefix(line, "*") {
						return
					}
					n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
					var args []string
					for i := 0; i < n; i++ {
						h, _ := br.ReadString('\n')
						l, _ := strconv.Atoi(strings.TrimSpace(h[1:]))
						b := make([]byte, l+2)
						io.ReadFull(br, b)
						args = append(args, string(b[:l]))
					}
					mu.Lock()
					cmds = append(cmds, args)
					mu.Unlock()
					if strings.EqualFold(args[0], "AUTH") || strings.EqualFold(args[0], "PING") {
						io.WriteString(c, "+OK\r\n")
					} else {
						io.WriteString(c, ":1\r\n")
					}
				}
			}()
		}
	}()
	return ln.Addr().String(), func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), cmds...)
	}
}

func TestRedisFormats(t *testing.T) {
	addr, cmds := fakeRedis(t)
	ns, err := newRedisSender(RedisTarget{Address: addr, Key: "bucketevents", Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	defer ns.close()
	ac, err := newRedisSender(RedisTarget{Address: addr, Key: "log", Format: "access"})
	if err != nil {
		t.Fatal(err)
	}
	defer ac.close()
	ctx := context.Background()
	put, del := testMessage(t, "s3:ObjectCreated:Put", "b", "k"), testMessage(t, "s3:ObjectRemoved:Delete", "b", "k")
	for _, step := range []struct {
		s   sender
		raw []byte
	}{{ns, put}, {ns, del}, {ac, put}} {
		if err := step.s.send(ctx, step.raw, "b/k"); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, c := range cmds() {
		if c[0] != "AUTH" {
			got = append(got, c[0]+" "+c[1]+" "+c[2])
		}
	}
	want := []string{"HSET bucketevents b/k", "HDEL bucketevents b/k"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || !strings.HasPrefix(got[2], `RPUSH log ["2026-12-01T09:00:00Z",{`) {
		t.Fatalf("commands: %q", got)
	}
}

// TestRealStores delivers to real servers named by PINION_*_E2E variables
// (each part is skipped without its variable).
func TestRealStores(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	put, del := testMessage(t, "s3:ObjectCreated:Put", "e2e", "k"), testMessage(t, "s3:ObjectRemoved:Delete", "e2e", "k")
	run := func(name string, s sender, err error) {
		t.Run(name, func(t *testing.T) {
			if err != nil {
				t.Fatal(err)
			}
			defer s.close()
			for _, raw := range [][]byte{put, del} {
				if err := s.send(ctx, raw, "e2e/k"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	if v := os.Getenv("PINION_ES_E2E"); v != "" { // http://host:9200
		s, err := newESSender(ElasticsearchTarget{URL: v, Index: "pinion-e2e"}, http.DefaultClient)
		run("elasticsearch", s, err)
	}
	if v := os.Getenv("PINION_REDIS_E2E"); v != "" {
		s, err := newRedisSender(RedisTarget{Address: v, Key: "pinion-e2e:events"})
		run("redis", s, err)
	}
	if v := os.Getenv("PINION_MQTT_E2E"); v != "" {
		s, err := newMQTTSender(MQTTTarget{Broker: v, Topic: "pinion/e2e", QoS: 1})
		run("mqtt", s, err)
	}
	if v := os.Getenv("PINION_AMQP_E2E"); v != "" {
		s, err := newAMQPSender(AMQPTarget{URL: v, Exchange: "pinion-e2e", ExchangeType: "fanout", PublisherConfirms: true})
		run("amqp", s, err)
	}
	if v := os.Getenv("PINION_PG_E2E"); v != "" {
		s, err := newPGSender(PostgresTarget{ConnectionString: v, Table: "pinion_e2e_events"})
		run("postgresql", s, err)
		s2, err := newPGSender(PostgresTarget{ConnectionString: v, Table: "pinion_e2e_log", Format: "access"})
		run("postgresql-access", s2, err)
	}
}
