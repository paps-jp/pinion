// SPDX-License-Identifier: MIT OR Apache-2.0

package pgwire

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// TestRealServer runs against a real PostgreSQL when PINION_PG_E2E holds a
// connection string, e.g.
//
//	docker run -d -p 5432:5432 -e POSTGRES_PASSWORD=secret postgres:16
//	PINION_PG_E2E='postgres://postgres:secret@127.0.0.1:5432/postgres?sslmode=disable'
func TestRealServer(t *testing.T) {
	conn := os.Getenv("PINION_PG_E2E")
	if conn == "" {
		t.Skip("set PINION_PG_E2E to a connection string to test against a real server")
	}
	cfg, err := ParseConfig(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	exec := func(want int64, sql string, args ...any) {
		t.Helper()
		n, err := c.Exec(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if want >= 0 && n != want {
			t.Fatalf("%s: %d rows, want %d", sql, n, want)
		}
	}
	exec(-1, "DROP TABLE IF EXISTS pinion_e2e_events")
	exec(-1, `CREATE TABLE pinion_e2e_events (
		key text PRIMARY KEY, event jsonb NOT NULL, size bigint, ok boolean,
		at timestamptz, note text, raw bytea)`)
	defer c.Exec(context.Background(), "DROP TABLE IF EXISTS pinion_e2e_events")

	at := time.Date(2026, 12, 1, 9, 30, 15, 123456000, time.FixedZone("JST", 9*3600))
	const ins = "INSERT INTO pinion_e2e_events (key, event, size, ok, at, note, raw) VALUES ($1, $2, $3, $4, $5, $6, $7)"
	exec(1, ins, "photos/a'; DROP TABLE pinion_e2e_events;--", `{"EventName":"s3:ObjectCreated:Put"}`, int64(1024), true, at, nil, []byte{0, 1, 0xff})
	exec(1, ins, "photos/b", `{"EventName":"s3:ObjectCreated:Put"}`, int64(1), false, at, "first", nil)

	// The values round-trip unchanged (the WHERE clause only matches if so).
	exec(1, `UPDATE pinion_e2e_events SET note = 'checked'
		WHERE key = $1 AND at = $2 AND raw = $3 AND note IS NULL AND size = $4 AND ok AND event->>'EventName' = $5`,
		"photos/a'; DROP TABLE pinion_e2e_events;--", at, []byte{0, 1, 0xff}, int64(1024), "s3:ObjectCreated:Put")

	const upsert = `INSERT INTO pinion_e2e_events (key, event, size) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET event = EXCLUDED.event, size = EXCLUDED.size`
	exec(1, upsert, "photos/b", `{"EventName":"s3:ObjectCreated:Copy"}`, int64(2))
	exec(1, upsert, "photos/c", `{"EventName":"s3:ObjectCreated:Put"}`, int64(3))
	exec(1, "UPDATE pinion_e2e_events SET ok = true WHERE key = $1 AND size = 2 AND event->>'EventName' = 's3:ObjectCreated:Copy'", "photos/b")
	exec(3, "SELECT key FROM pinion_e2e_events")

	// An error leaves the connection usable.
	_, err = c.Exec(ctx, "INSERT INTO pinion_e2e_missing VALUES ($1)", "x")
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != "42P01" {
		t.Fatalf("missing table: %v", err)
	}
	t.Log(err)
	_, err = c.Exec(ctx, upsert, "photos/c", "not json", int64(4))
	if !errors.As(err, &pe) || pe.Code != "22P02" {
		t.Fatalf("invalid json: %v", err)
	}
	_, err = c.Exec(ctx, "INSERT INTO pinion_e2e_events (key, event) VALUES ($1, $2)", "photos/c", "{}")
	if !errors.As(err, &pe) || pe.Code != "23505" || pe.Detail == "" {
		t.Fatalf("duplicate key: %v", err)
	}
	t.Logf("%v (detail: %s)", err, pe.Detail)

	exec(1, "DELETE FROM pinion_e2e_events WHERE key = $1", "photos/c")
	exec(2, "DELETE FROM pinion_e2e_events")
	exec(0, "DELETE FROM pinion_e2e_events")
}
