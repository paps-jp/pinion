// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// parseLockSpec parses "governance:30d" or "compliance:1y".
func parseLockSpec(v string) (client.LockConfig, error) { return client.ParseLockSpec(v) }

func describeLock(lc client.LockConfig) string {
	switch {
	case !lc.Enabled:
		return "off"
	case lc.Mode == "":
		return "enabled (no default retention)"
	case lc.Years > 0:
		return fmt.Sprintf("%s %dy", lc.Mode, lc.Years)
	}
	return fmt.Sprintf("%s %dd", lc.Mode, lc.Days)
}

const lockUsage = "lock info|set|clear ALIAS/BUCKET [governance:30d|compliance:1y]"

// runLock shows or changes a bucket's default Object Lock retention.
func runLock(a *App, args []string) error {
	if len(args) < 2 {
		return usagef("expected info|set|clear ALIAS/BUCKET")
	}
	t, err := a.parseTarget(args[1], true)
	if err != nil {
		return err
	}
	if t.Bucket == "" || t.Key != "" {
		return usagef("expected ALIAS/BUCKET")
	}
	switch args[0] {
	case "info":
		lc, err := t.c.GetLockConfig(a.Ctx, t.Bucket)
		if err != nil {
			return err
		}
		a.emit(map[string]any{"bucket": t.String(), "enabled": lc.Enabled, "mode": lc.Mode, "days": lc.Days, "years": lc.Years},
			fmt.Sprintf("Object Lock on `%s`: %s", t, describeLock(lc)))
	case "set":
		if len(args) != 3 {
			return usagef("expected lock set ALIAS/BUCKET MODE:DURATION")
		}
		lc, err := parseLockSpec(args[2])
		if err != nil {
			return usagef("%v", err)
		}
		if err := t.c.PutLockConfig(a.Ctx, t.Bucket, lc); err != nil {
			return err
		}
		a.emit(map[string]any{"bucket": t.String(), "enabled": true, "mode": lc.Mode, "days": lc.Days, "years": lc.Years},
			fmt.Sprintf("New objects in `%s` are locked: %s.", t, describeLock(lc)))
	case "clear":
		if err := t.c.PutLockConfig(a.Ctx, t.Bucket, client.LockConfig{Enabled: true}); err != nil {
			return err
		}
		a.emit(map[string]any{"bucket": t.String(), "enabled": true, "mode": ""},
			fmt.Sprintf("Default retention removed from `%s` (existing locks stay until they expire).", t))
	default:
		return usagef("unknown lock subcommand %q", args[0])
	}
	return nil
}

const retentionUsage = "retention info|set|clear ALIAS/BUCKET/KEY [governance|compliance] [--until TIME|--days N] [--version-id V] [--bypass]"

// runRetention shows or changes the retention of one object version.
func runRetention(a *App, args []string) error {
	fl := newFlags()
	until := fl.String("until", "")
	days := fl.String("days", "")
	vid := fl.String("version-id", "")
	bypass := fl.Bool("bypass")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected info|set|clear ALIAS/BUCKET/KEY")
	}
	t, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	if t.Key == "" {
		return usagef("expected ALIAS/BUCKET/KEY")
	}
	switch pos[0] {
	case "info":
		r, err := t.c.GetRetention(a.Ctx, t.Bucket, t.Key, *vid)
		if err != nil {
			return err
		}
		hold, err := t.c.GetLegalHold(a.Ctx, t.Bucket, t.Key, *vid)
		if err != nil {
			return err
		}
		out := map[string]any{"object": t.String(), "legalHold": hold}
		txt := fmt.Sprintf("`%s`: no retention", t)
		if r != nil {
			out["mode"], out["until"] = r.Mode, r.Until
			txt = fmt.Sprintf("`%s`: %s until %s", t, r.Mode, r.Until.Format(time.RFC3339))
		}
		if hold {
			txt += ", legal hold ON"
		}
		a.emit(out, txt)
	case "set":
		if len(pos) != 3 {
			return usagef("expected retention set ALIAS/BUCKET/KEY governance|compliance --until TIME|--days N")
		}
		mode := strings.ToUpper(pos[2])
		if mode != "GOVERNANCE" && mode != "COMPLIANCE" {
			return usagef("mode must be governance or compliance")
		}
		var u time.Time
		switch {
		case *until != "":
			if u, err = parseWhen(*until); err != nil {
				return usagef("--until: %v", err)
			}
		case *days != "":
			n, err := parseDays(*days)
			if err != nil {
				return usagef("--days: %v", err)
			}
			u = time.Now().Add(time.Duration(n) * 24 * time.Hour)
		default:
			return usagef("give --until TIME or --days N")
		}
		if err := t.c.PutRetention(a.Ctx, t.Bucket, t.Key, *vid, &client.Retention{Mode: mode, Until: u}, *bypass); err != nil {
			return err
		}
		a.emit(map[string]any{"object": t.String(), "mode": mode, "until": u}, fmt.Sprintf("`%s` locked: %s until %s", t, mode, u.UTC().Format(time.RFC3339)))
	case "clear":
		if err := t.c.PutRetention(a.Ctx, t.Bucket, t.Key, *vid, nil, *bypass); err != nil {
			return err
		}
		a.emit(map[string]any{"object": t.String(), "mode": ""}, fmt.Sprintf("Retention removed from `%s`.", t))
	default:
		return usagef("unknown retention subcommand %q", pos[0])
	}
	return nil
}

const legalHoldUsage = "legalhold info|on|off ALIAS/BUCKET/KEY [--version-id V]"

// runLegalHold sets or clears the legal hold of one object version.
func runLegalHold(a *App, args []string) error {
	fl := newFlags()
	vid := fl.String("version-id", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("expected info|on|off ALIAS/BUCKET/KEY")
	}
	t, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	if t.Key == "" {
		return usagef("expected ALIAS/BUCKET/KEY")
	}
	switch pos[0] {
	case "info":
		on, err := t.c.GetLegalHold(a.Ctx, t.Bucket, t.Key, *vid)
		if err != nil {
			return err
		}
		a.emit(map[string]any{"object": t.String(), "legalHold": on}, fmt.Sprintf("Legal hold on `%s`: %v", t, map[bool]string{true: "ON", false: "OFF"}[on]))
	case "on", "off":
		on := pos[0] == "on"
		if err := t.c.PutLegalHold(a.Ctx, t.Bucket, t.Key, *vid, on); err != nil {
			return err
		}
		a.emit(map[string]any{"object": t.String(), "legalHold": on}, fmt.Sprintf("Legal hold %s on `%s`.", strings.ToUpper(pos[0]), t))
	default:
		return usagef("unknown legalhold subcommand %q", pos[0])
	}
	return nil
}
