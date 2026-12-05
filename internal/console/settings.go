// SPDX-License-Identifier: MIT OR Apache-2.0

package console

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/replication"
)

// The settings of a bucket, as the console's bucket settings page shows
// and changes them. Every change is an S3 (or admin API) request signed with
// the signed-in user's key.

type lockView struct {
	Enabled bool   `json:"enabled"`
	Mode    string `json:"mode"`
	Days    int    `json:"days"`
	Years   int    `json:"years"`
}

type lifecycleView struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	Prefix         string `json:"prefix"`
	ExpireDays     int    `json:"expireDays,omitempty"`
	ExpireDate     string `json:"expireDate,omitempty"`
	NoncurrentDays int    `json:"noncurrentDays,omitempty"`
	KeepVersions   int    `json:"keepVersions,omitempty"`
	AbortDays      int    `json:"abortDays,omitempty"`
	ExpiredMarkers bool   `json:"expiredMarkers,omitempty"`
	// Trash marks the two rules of the trash preset; Other a rule with a
	// filter the console does not show (tags, sizes).
	Trash bool `json:"trash,omitempty"`
	Other bool `json:"other,omitempty"`
}

type replicationView struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	Target        string `json:"target"`
	DestBucket    string `json:"destBucket"`
	Prefix        string `json:"prefix"`
	DeleteMarkers bool   `json:"deleteMarkers"`
}

type settingsView struct {
	Versioning  string            `json:"versioning"`
	Lock        lockView          `json:"lock"`
	Lifecycle   []lifecycleView   `json:"lifecycle"`
	Replication []replicationView `json:"replication"`
	Policy      string            `json:"policy"`
}

func lifecycleRules(ctx context.Context, c *client.Client, bucket string) ([]lifecycle.Rule, error) {
	raw, err := c.GetLifecycle(ctx, bucket)
	if err != nil || raw == nil {
		return nil, err
	}
	lc, err := lifecycle.Parse(raw)
	if err != nil {
		return nil, err
	}
	return lc.Rules, nil
}

func putLifecycle(ctx context.Context, c *client.Client, bucket string, rules []lifecycle.Rule) error {
	if len(rules) == 0 {
		return c.DeleteLifecycle(ctx, bucket)
	}
	return c.PutLifecycle(ctx, bucket, (&lifecycle.Configuration{Rules: rules}).Marshal())
}

func replicationRules(ctx context.Context, c *client.Client, bucket string) ([]replication.Rule, error) {
	raw, err := c.GetReplication(ctx, bucket)
	if err != nil || raw == nil {
		return nil, err
	}
	cfg, err := replication.Parse(raw, nil)
	if err != nil {
		return nil, err
	}
	return cfg.Rules, nil
}

func putReplication(ctx context.Context, c *client.Client, bucket string, rules []replication.Rule) error {
	if len(rules) == 0 {
		return c.DeleteReplication(ctx, bucket)
	}
	return c.PutReplication(ctx, bucket, (&replication.Config{Rules: rules}).Marshal())
}

func viewLifecycle(r lifecycle.Rule) lifecycleView {
	v := lifecycleView{ID: r.ID, Status: r.Status, Trash: r.ID == lifecycle.TrashRuleID || r.ID == lifecycle.TrashMarkerRuleID}
	switch {
	case r.Filter != nil && r.Filter.Prefix != nil:
		v.Prefix = *r.Filter.Prefix
	case r.Prefix != nil:
		v.Prefix = *r.Prefix
	}
	if f := r.Filter; f != nil && (f.Tag != nil || f.And != nil || f.ObjectSizeGreaterThan != nil || f.ObjectSizeLessThan != nil) {
		v.Other = true
		if f.And != nil && f.And.Prefix != nil {
			v.Prefix = *f.And.Prefix
		}
	}
	if e := r.Expiration; e != nil {
		if e.Days != nil {
			v.ExpireDays = *e.Days
		}
		v.ExpireDate = e.Date
		v.ExpiredMarkers = e.ExpiredObjectDeleteMarker != nil && *e.ExpiredObjectDeleteMarker
	}
	if n := r.NoncurrentVersionExpiration; n != nil {
		v.NoncurrentDays = n.NoncurrentDays
		if n.NewerNoncurrentVersions != nil {
			v.KeepVersions = *n.NewerNoncurrentVersions
		}
	}
	if a := r.AbortIncompleteMultipartUpload; a != nil {
		v.AbortDays = a.DaysAfterInitiation
	}
	return v
}

func viewReplication(r replication.Rule) replicationView {
	v := replicationView{ID: r.ID, Status: r.Status, Prefix: r.Prefix, DeleteMarkers: r.ReplicatesDeleteMarkers()}
	v.Target, v.DestBucket, _ = replication.ParseARN(r.Destination.Bucket)
	if r.Filter != nil {
		v.Prefix = r.Filter.Prefix
		if r.Filter.And != nil {
			v.Prefix = r.Filter.And.Prefix
		}
	}
	return v
}

func badRequest(msg string) error {
	return &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: msg}
}

func decodeBody(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v); err != nil {
		return badRequest("invalid JSON")
	}
	return nil
}

// bucketSettings serves the settings operations of a bucket; ok is false
// for an operation it does not know.
func (h *Handler) bucketSettings(ctx context.Context, w http.ResponseWriter, r *http.Request, c *client.Client, bucket, op string) (ok bool, err error) {
	m := r.Method
	switch {
	case op == "settings" && m == http.MethodGet:
		out := settingsView{Lifecycle: []lifecycleView{}, Replication: []replicationView{}}
		if out.Versioning, err = c.Versioning(ctx, bucket); err != nil {
			return true, err
		}
		lc, err := c.GetLockConfig(ctx, bucket)
		if err != nil {
			return true, err
		}
		out.Lock = lockView(lc)
		rules, err := lifecycleRules(ctx, c, bucket)
		if err != nil {
			return true, err
		}
		for _, rr := range rules {
			out.Lifecycle = append(out.Lifecycle, viewLifecycle(rr))
		}
		reps, err := replicationRules(ctx, c, bucket)
		if err != nil {
			return true, err
		}
		for _, rr := range reps {
			out.Replication = append(out.Replication, viewReplication(rr))
		}
		pol, err := c.GetBucketPolicy(ctx, bucket)
		if err != nil {
			return true, err
		}
		out.Policy = string(pol)
		writeJSON(w, http.StatusOK, out)

	case op == "versioning" && m == http.MethodPost:
		var in struct {
			Status string `json:"status"`
		}
		if err := decodeBody(r, &in); err != nil {
			return true, err
		}
		if in.Status != "Enabled" && in.Status != "Suspended" {
			return true, badRequest("status must be Enabled or Suspended")
		}
		if err := c.SetVersioning(ctx, bucket, in.Status); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case op == "lock" && m == http.MethodPost:
		// Sets (or, with no mode, removes) the default retention. On a
		// bucket without Object Lock this enables it for good, after
		// enabling versioning, which it needs.
		var in struct {
			Mode  string `json:"mode"`
			Days  int    `json:"days"`
			Years int    `json:"years"`
		}
		if err := decodeBody(r, &in); err != nil {
			return true, err
		}
		in.Mode = strings.ToUpper(in.Mode)
		switch {
		case in.Mode == "" && (in.Days != 0 || in.Years != 0):
			return true, badRequest("choose GOVERNANCE or COMPLIANCE")
		case in.Mode != "" && in.Mode != "GOVERNANCE" && in.Mode != "COMPLIANCE":
			return true, badRequest("the mode is GOVERNANCE or COMPLIANCE")
		case in.Mode != "" && (in.Days < 0 || in.Years < 0 || (in.Days == 0) == (in.Years == 0) || in.Days > 36500 || in.Years > 100):
			return true, badRequest("give the retention in days (1 to 36500) or years (1 to 100)")
		}
		if v, err := c.Versioning(ctx, bucket); err != nil {
			return true, err
		} else if v != "Enabled" {
			if err := c.SetVersioning(ctx, bucket, "Enabled"); err != nil {
				return true, err
			}
		}
		if err := c.PutLockConfig(ctx, bucket, client.LockConfig{Enabled: true, Mode: in.Mode, Days: in.Days, Years: in.Years}); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case op == "lifecycle" && m == http.MethodPost:
		// Adds a rule, or replaces the rule with the same ID.
		var in struct {
			ID             string `json:"id"`
			Prefix         string `json:"prefix"`
			ExpireDays     int    `json:"expireDays"`
			NoncurrentDays int    `json:"noncurrentDays"`
			KeepVersions   int    `json:"keepVersions"`
			AbortDays      int    `json:"abortDays"`
		}
		if err := decodeBody(r, &in); err != nil {
			return true, err
		}
		in.ID = strings.TrimSpace(in.ID)
		switch {
		case in.ID == "" || len(in.ID) > 255:
			return true, badRequest("give the rule a name (up to 255 characters)")
		case strings.HasPrefix(in.ID, lifecycle.TrashRuleID):
			return true, badRequest("names starting with " + lifecycle.TrashRuleID + " belong to the trash; set the trash on its own panel")
		case in.ExpireDays < 0 || in.NoncurrentDays < 0 || in.KeepVersions < 0 || in.AbortDays < 0:
			return true, badRequest("the numbers cannot be negative")
		case in.ExpireDays == 0 && in.NoncurrentDays == 0 && in.AbortDays == 0:
			return true, badRequest("choose at least one action: expire objects, expire old versions or clean up uploads")
		case in.KeepVersions > 0 && in.NoncurrentDays == 0:
			return true, badRequest("keeping old versions needs a number of days for the older ones")
		}
		prefix := in.Prefix
		rule := lifecycle.Rule{ID: in.ID, Status: "Enabled", Filter: &lifecycle.Filter{Prefix: &prefix}}
		if in.ExpireDays > 0 {
			d := in.ExpireDays
			rule.Expiration = &lifecycle.Expiration{Days: &d}
		}
		if in.NoncurrentDays > 0 {
			rule.NoncurrentVersionExpiration = &lifecycle.NoncurrentVersionExpiration{NoncurrentDays: in.NoncurrentDays}
			if in.KeepVersions > 0 {
				k := in.KeepVersions
				rule.NoncurrentVersionExpiration.NewerNoncurrentVersions = &k
			}
		}
		if in.AbortDays > 0 {
			rule.AbortIncompleteMultipartUpload = &lifecycle.AbortIncompleteMultipartUpload{DaysAfterInitiation: in.AbortDays}
		}
		rules, err := lifecycleRules(ctx, c, bucket)
		if err != nil {
			return true, err
		}
		out := []lifecycle.Rule{}
		for _, rr := range rules {
			if rr.ID != rule.ID {
				out = append(out, rr)
			}
		}
		if err := putLifecycle(ctx, c, bucket, append(out, rule)); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case op == "lifecycle" && m == http.MethodDelete:
		id := r.URL.Query().Get("id")
		rules, err := lifecycleRules(ctx, c, bucket)
		if err != nil {
			return true, err
		}
		out := []lifecycle.Rule{}
		for _, rr := range rules {
			if rr.ID != id {
				out = append(out, rr)
			}
		}
		if len(out) == len(rules) {
			return true, &apiErr{Status: http.StatusNotFound, Code: "NoSuchRule", Message: "no lifecycle rule " + id}
		}
		if err := putLifecycle(ctx, c, bucket, out); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case op == "replication" && m == http.MethodPost:
		// Replicates the bucket to a registered target, as
		// `pinion replicate add` does: versioning on, one rule per target.
		var in struct {
			Target        string `json:"target"`
			Prefix        string `json:"prefix"`
			DeleteMarkers bool   `json:"deleteMarkers"`
		}
		if err := decodeBody(r, &in); err != nil {
			return true, err
		}
		var st struct {
			Targets []replication.TargetStatus `json:"targets"`
		}
		if err := c.Admin(ctx, http.MethodGet, "/replication/targets", nil, nil, &st); err != nil {
			return true, err
		}
		var target *replication.Target
		for i := range st.Targets {
			if st.Targets[i].ID == in.Target {
				target = &st.Targets[i].Target
			}
		}
		if target == nil {
			return true, badRequest("no replication target " + in.Target + "; add it on the Protection page first")
		}
		if v, err := c.Versioning(ctx, bucket); err != nil {
			return true, err
		} else if v != "Enabled" {
			if err := c.SetVersioning(ctx, bucket, "Enabled"); err != nil {
				return true, err
			}
		}
		rule := replication.Rule{ID: "to-" + target.ID, Status: "Enabled", Priority: 1, Filter: &replication.Filter{Prefix: in.Prefix}}
		rule.Destination.Bucket = target.ARN()
		markers := "Disabled"
		if in.DeleteMarkers {
			markers = "Enabled"
		}
		rule.DeleteMarkerReplication = &replication.Status{Status: markers}
		rules, err := replicationRules(ctx, c, bucket)
		if err != nil {
			return true, err
		}
		out := []replication.Rule{rule}
		for _, rr := range rules {
			if rr.ID != rule.ID {
				out = append(out, rr)
			}
		}
		if err := putReplication(ctx, c, bucket, out); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": rule.ID})

	case op == "replication" && m == http.MethodDelete:
		id := r.URL.Query().Get("rule")
		rules, err := replicationRules(ctx, c, bucket)
		if err != nil {
			return true, err
		}
		out := []replication.Rule{}
		for _, rr := range rules {
			if rr.ID != id {
				out = append(out, rr)
			}
		}
		if len(out) == len(rules) {
			return true, &apiErr{Status: http.StatusNotFound, Code: "NoSuchRule", Message: "no replication rule " + id}
		}
		if err := putReplication(ctx, c, bucket, out); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case op == "policy" && m == http.MethodPut:
		raw, err := io.ReadAll(io.LimitReader(r.Body, 20<<10+1))
		if err != nil {
			return true, err
		}
		if len(raw) > 20<<10 {
			return true, badRequest("a bucket policy is at most 20 KiB")
		}
		if !json.Valid(raw) {
			return true, badRequest("the policy is not valid JSON")
		}
		if err := c.PutBucketPolicy(ctx, bucket, raw); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case op == "policy" && m == http.MethodDelete:
		if err := c.DeleteBucketPolicy(ctx, bucket); err != nil {
			return true, err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		return false, nil
	}
	return true, nil
}
