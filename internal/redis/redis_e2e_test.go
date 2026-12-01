// SPDX-License-Identifier: MIT OR Apache-2.0

package redis

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRealServer runs against a real Redis when PINION_REDIS_E2E is set to
// host:port or a redis:// URL (e.g. docker run -p 6379:6379 redis:7). It
// writes keys named pinion-e2e:* and deletes them afterwards; when the
// connection may manage ACLs it also creates and deletes a temporary user.
func TestRealServer(t *testing.T) {
	addr := os.Getenv("PINION_REDIS_E2E")
	if addr == "" {
		t.Skip("set PINION_REDIS_E2E=host:port to test against a real server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := newClient(t, Config{Address: addr})
	do := func(c *Client, args ...string) Value {
		t.Helper()
		v, err := c.Do(ctx, args...)
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		return v
	}
	id := strconv.FormatInt(time.Now().UnixNano(), 36)
	prefix := "pinion-e2e:" + id + ":"
	hash, list := prefix+"hash", prefix+"list"
	other := newClient(t, Config{Address: addr, DB: c.cfg.DB + 1})
	t.Cleanup(func() {
		c.Do(context.Background(), "DEL", hash, list)
		other.Do(context.Background(), "DEL", list)
	})

	if v := do(c, "PING"); v.Kind != '+' || v.Str != "PONG" {
		t.Fatalf("PING: %+v", v)
	}
	if v := do(c, "HSET", hash, "a", "x\r\ny", "b", "2"); v.Kind != ':' || v.Int != 2 {
		t.Errorf("HSET: %+v", v)
	}
	if v := do(c, "HGET", hash, "a"); v.Kind != '$' || v.Str != "x\r\ny" {
		t.Errorf("HGET: %+v", v)
	}
	if v := do(c, "HDEL", hash, "a", "missing"); v.Int != 1 {
		t.Errorf("HDEL: %+v", v)
	}
	if v := do(c, "HGET", hash, "a"); !v.Null {
		t.Errorf("HGET after HDEL: %+v", v)
	}
	do(c, "RPUSH", list, "e1", "e2")
	if v := do(c, "RPUSH", list, "e3\r\n"); v.Int != 3 {
		t.Errorf("RPUSH: %+v", v)
	}
	if v := do(c, "LRANGE", list, "0", "-1"); len(v.Array) != 3 || v.Array[2].Str != "e3\r\n" {
		t.Errorf("LRANGE: %+v", v)
	}

	_, err := c.Do(ctx, "RPUSH", hash, "x")
	if err == nil || err.Error() != "redis: WRONGTYPE Operation against a key holding the wrong kind of value" {
		t.Errorf("RPUSH on a hash: %v", err)
	}

	// SELECT: the other client's list lives in the next database.
	do(other, "RPUSH", list, "elsewhere")
	if v := do(other, "LLEN", list); v.Int != 1 {
		t.Errorf("LLEN in db %d: %+v", other.cfg.DB, v)
	}
	if v := do(c, "LLEN", list); v.Int != 3 {
		t.Errorf("LLEN in db %d: %+v", c.cfg.DB, v)
	}

	// The deadline interrupts a blocked command; the next call reconnects.
	dctx, dcancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer dcancel()
	if _, err := c.Do(dctx, "BLPOP", prefix+"none", "5"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("BLPOP: %v", err)
	}
	if v := do(c, "PING"); v.Str != "PONG" {
		t.Errorf("PING after the deadline: %+v", v)
	}

	t.Run("ACLUser", func(t *testing.T) {
		user, pass := "pinion-e2e-"+id, "pw-"+id
		if _, err := c.Do(ctx, "ACL", "SETUSER", user, "on", ">"+pass, "~pinion-e2e:*", "+@all"); err != nil {
			t.Skipf("cannot create an ACL user: %v", err)
		}
		t.Cleanup(func() { c.Do(context.Background(), "ACL", "DELUSER", user) })
		u := newClient(t, Config{Address: addr, Username: user, Password: pass})
		if v, err := u.Do(ctx, "RPUSH", list, "acl"); err != nil || v.Int != 4 {
			t.Errorf("RPUSH as %s: %+v %v", user, v, err)
		}
		bad := newClient(t, Config{Address: addr, Username: user, Password: "wrong"})
		if _, err := bad.Do(ctx, "PING"); err == nil || !strings.Contains(err.Error(), "WRONGPASS") {
			t.Errorf("wrong password: %v", err)
		}
	})
}
