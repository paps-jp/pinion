// SPDX-License-Identifier: MIT OR Apache-2.0

// Package cli is the command-line face of pinion-search-text, run as
// `pinion search-text ...` (a cli/v1 plugin: Pinion passes
// PINION_CONFIG_DIR and PINION_OUTPUT).
package cli

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/paps-jp/pinion/sdk/go/admin"
)

// Exit codes (Pinion's CLI contract).
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

const usage = `pinion search-text — search the contents of objects

Usage:
  pinion search-text enable ALIAS/BUCKET [--yes] [--bundles FILE]
                                                   index the bucket's contents (shows an estimate first);
                                                   FILE describes bundles (JSON Lines, one document a line);
                                                   changing them rebuilds the index
  pinion search-text disable ALIAS/BUCKET          stop and drop the bucket's index
  pinion search-text status ALIAS[/BUCKET]         indexing progress
  pinion search-text skipped ALIAS/BUCKET [--reason R]
                                                   objects not indexed, and why
  pinion search-text reindex ALIAS/BUCKET [--prefix P] [--yes]
                                                   rebuild the index (the whole bucket: results are
                                                   incomplete until it is done) or send a prefix again
  pinion search-text count ALIAS/BUCKET ['text:WORD'] [--by day,group] [--tz ZONE]
                     [--from DATE] [--to DATE] [--verify] [--dedupe] [--limit 1000]
                                                   count documents (bundle lines, one per other object),
                                                   the largest counts first; --from and --to take a
                                                   date (both days included) or an RFC 3339 time
                                                   (--to excluded); --dedupe counts a document key
                                                   once in each row

Then search with:  pinion search ALIAS/BUCKET 'text:WORD'
`

// App is one run of the command.
type App struct {
	Ctx    context.Context
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// Interactive reports whether Stdin is a terminal (asks before enable).
	Interactive bool
}

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

// Run runs the command and returns the exit code.
func (a *App) Run(args []string) int {
	err := a.run(args)
	if err == nil {
		return ExitOK
	}
	var ue *usageError
	if errors.As(err, &ue) {
		fmt.Fprintln(a.Stderr, "pinion search-text: "+ue.msg)
		fmt.Fprint(a.Stderr, usage)
		return ExitUsage
	}
	if a.json() {
		var ae *admin.Error
		out := map[string]any{"status": "error", "error": err.Error()}
		if errors.As(err, &ae) {
			out["code"], out["message"], out["hint"] = ae.Code, ae.Message, ae.Hint
		}
		json.NewEncoder(a.Stdout).Encode(out)
	} else {
		fmt.Fprintln(a.Stderr, "pinion search-text: "+err.Error())
	}
	return ExitError
}

func (a *App) json() bool { return a.Getenv("PINION_OUTPUT") == "json" }

func (a *App) run(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(a.Stdout, usage)
		return nil
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	yes := fs.Bool("yes", false, "")
	asJSON := fs.Bool("json", false, "")
	prefix := fs.String("prefix", "", "")
	reason := fs.String("reason", "", "")
	bundles := fs.String("bundles", "", "")
	by := fs.String("by", "", "")
	tz := fs.String("tz", "", "")
	from := fs.String("from", "", "")
	to := fs.String("to", "", "")
	verify := fs.Bool("verify", false, "")
	dedupe := fs.Bool("dedupe", false, "")
	limit := fs.Int("limit", 0, "")
	// Flags may come after the target.
	var pos []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return &usageError{err.Error()}
		}
		rest = fs.Args()
		if len(rest) > 0 {
			pos = append(pos, rest[0])
			rest = rest[1:]
		}
	}
	if *asJSON {
		get := a.Getenv
		a.Getenv = func(k string) string {
			if k == "PINION_OUTPUT" {
				return "json"
			}
			return get(k)
		}
	}
	if len(pos) == 2 && args[0] == "count" {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(pos[1])), "text:") {
			return &usageError{"count takes ALIAS/BUCKET and an optional text:WORD"}
		}
	} else if len(pos) != 1 {
		return &usageError{"expected one ALIAS/BUCKET"}
	}
	alias, bucket, _ := strings.Cut(pos[0], "/")
	bucket = strings.TrimSuffix(bucket, "/")
	switch args[0] {
	case "enable":
		if bucket == "" {
			return &usageError{"enable takes ALIAS/BUCKET"}
		}
		var bs json.RawMessage
		if *bundles != "" {
			raw, err := os.ReadFile(*bundles)
			if err != nil {
				return err
			}
			if bs, err = bundleSettings(raw); err != nil {
				return fmt.Errorf("%s: %w", *bundles, err)
			}
		}
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		return a.enable(c, alias, bucket, *yes, bs)
	case "count":
		if bucket == "" {
			return &usageError{"count takes ALIAS/BUCKET"}
		}
		req := countRequest{Bucket: bucket, Verify: *verify, TZ: *tz, Limit: *limit, Dedupe: *dedupe}
		if len(pos) == 2 {
			req.Q = pos[1]
		}
		if *by != "" {
			req.By = strings.Split(*by, ",")
		}
		var err error
		if req.From, err = parseDay(*from, *tz); err != nil {
			return &usageError{"--from: " + err.Error()}
		}
		if req.To, err = parseDay(*to, *tz); err != nil {
			return &usageError{"--to: " + err.Error()}
		}
		if isDate(*to) {
			req.To = req.To.AddDate(0, 0, 1) // a date includes its day
		}
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		return a.count(c, req)
	case "disable":
		if bucket == "" {
			return &usageError{"disable takes ALIAS/BUCKET"}
		}
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		var out map[string]any
		if err := c.Do(a.Ctx, http.MethodDelete, "/text-index/"+url.PathEscape(bucket), nil, &out); err != nil {
			return err
		}
		if a.json() {
			return json.NewEncoder(a.Stdout).Encode(out)
		}
		fmt.Fprintf(a.Stdout, "Text search disabled for %s; its index was dropped.\n", bucket)
		return nil
	case "status":
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		return a.status(c, bucket)
	case "skipped":
		if bucket == "" {
			return &usageError{"skipped takes ALIAS/BUCKET"}
		}
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		return a.skipped(c, bucket, *reason)
	case "reindex":
		if bucket == "" {
			return &usageError{"reindex takes ALIAS/BUCKET"}
		}
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		if *prefix == "" && !*yes {
			if !a.Interactive {
				return &usageError{"pass --yes to rebuild the whole index (results are incomplete until it is done)"}
			}
			fmt.Fprint(a.Stdout, "Drop and rebuild the whole index of "+bucket+"? Results are incomplete until it is done. [y/N] ")
			line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
			if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
				fmt.Fprintln(a.Stdout, "Nothing changed.")
				return nil
			}
		}
		path := "/text-index/" + url.PathEscape(bucket) + "/reindex"
		if *prefix != "" {
			path += "?prefix=" + url.QueryEscape(*prefix)
		}
		var out map[string]any
		if err := c.Do(a.Ctx, http.MethodPost, path, nil, &out); err != nil {
			return err
		}
		if a.json() {
			return json.NewEncoder(a.Stdout).Encode(out)
		}
		if *prefix != "" {
			fmt.Fprintf(a.Stdout, "The objects of %s under %s are being sent again.\n", bucket, *prefix)
		} else {
			fmt.Fprintf(a.Stdout, "The index of %s is being rebuilt: pinion search-text status %s/%s\n", bucket, alias, bucket)
		}
		return nil
	}
	return &usageError{fmt.Sprintf("unknown command %q", args[0])}
}

type estimate struct {
	Objects          int64   `json:"objects"`
	Bytes            int64   `json:"bytes"`
	IndexableObjects int64   `json:"indexableObjects"`
	IndexableBytes   int64   `json:"indexableBytes"`
	IndexBytes       int64   `json:"estimatedIndexBytes"`
	Seconds          float64 `json:"estimatedSeconds"`
}

type enableResult struct {
	Bucket   string   `json:"bucket"`
	Enabled  bool     `json:"enabled"`
	DryRun   bool     `json:"dryRun"`
	Estimate estimate `json:"estimate"`
}

// bundleSettings reads a bundles file: {"bundles": [...]} or the list
// alone.
func bundleSettings(raw []byte) (json.RawMessage, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		return json.Marshal(map[string]any{"bundles": list})
	}
	var doc struct {
		Bundles []json.RawMessage `json:"bundles"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Bundles == nil {
		return nil, errors.New(`expected {"bundles": [{"match": "crawl/*.jsonl", "key": "url", "fields": {"body": "text"}}]}`)
	}
	return json.Marshal(map[string]any{"bundles": doc.Bundles})
}

type countRequest struct {
	Bucket string    `json:"bucket"`
	Q      string    `json:"q,omitempty"`
	Verify bool      `json:"verify,omitempty"`
	From   time.Time `json:"from,omitzero"`
	To     time.Time `json:"to,omitzero"`
	By     []string  `json:"by,omitempty"`
	TZ     string    `json:"tz,omitempty"`
	Limit  int       `json:"limit,omitempty"`
	Dedupe bool      `json:"dedupe,omitempty"`
}

// isDate reports whether s is a date alone (2026-12-01), not a time.
func isDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// parseDay reads a date (the start of that day in the zone tz) or an RFC
// 3339 time.
func parseDay(s, tz string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	loc := time.UTC
	if tz != "" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			return time.Time{}, fmt.Errorf("unknown time zone %q", tz)
		}
		loc = l
	}
	t, err := time.ParseInLocation(time.DateOnly, s, loc)
	if err != nil {
		return time.Time{}, errors.New("use a date (2026-12-01) or an RFC 3339 time")
	}
	return t, nil
}

func (a *App) count(c *admin.Client, req countRequest) error {
	var out struct {
		Rows []struct {
			Day   string `json:"day"`
			Group string `json:"group"`
			Count int64  `json:"count"`
		} `json:"rows"`
		Truncated bool `json:"truncated"`
	}
	if err := c.Do(a.Ctx, http.MethodPost, "/search/count", req, &out); err != nil {
		return err
	}
	if a.json() {
		enc := json.NewEncoder(a.Stdout)
		for _, r := range out.Rows {
			if err := enc.Encode(r); err != nil {
				return err
			}
		}
		return nil
	}
	tw := tabwriter.NewWriter(a.Stdout, 0, 4, 2, ' ', 0)
	var head []string
	for _, b := range req.By {
		head = append(head, strings.ToUpper(b))
	}
	fmt.Fprintln(tw, strings.Join(append(head, "COUNT"), "\t"))
	var total int64
	for _, r := range out.Rows {
		var cols []string
		for _, b := range req.By {
			v := r.Day
			if b == "group" {
				v = r.Group
			}
			if v == "" {
				v = "-"
			}
			cols = append(cols, v)
		}
		fmt.Fprintln(tw, strings.Join(append(cols, fmt.Sprint(r.Count)), "\t"))
		total += r.Count
	}
	tw.Flush()
	if out.Truncated {
		fmt.Fprintf(a.Stderr, "More rows than shown (--limit); these hold %d document(s)\n", total)
	} else if len(req.By) > 0 {
		fmt.Fprintf(a.Stderr, "%d document(s)\n", total)
	}
	return nil
}

func (a *App) enable(c *admin.Client, alias, bucket string, yes bool, bundles json.RawMessage) error {
	path := "/text-index/" + url.PathEscape(bucket)
	var in any
	if bundles != nil {
		in = bundles
	}
	var dry enableResult
	if err := c.Do(a.Ctx, http.MethodPut, path+"?dryRun=true", in, &dry); err != nil {
		return err
	}
	e := dry.Estimate
	if !a.json() {
		fmt.Fprintf(a.Stdout, "%s: %d objects (%s); about %d look like text (%s).\n", bucket, e.Objects, size(e.Bytes), e.IndexableObjects, size(e.IndexableBytes))
		fmt.Fprintf(a.Stdout, "The index will take about %s of disk and %s to build (estimates).\n", size(e.IndexBytes), duration(e.Seconds))
	}
	if dry.Enabled && bundles == nil {
		if a.json() {
			return json.NewEncoder(a.Stdout).Encode(dry)
		}
		fmt.Fprintln(a.Stdout, "Text search is already enabled for this bucket.")
		return nil
	}
	if !yes {
		if !a.Interactive {
			return &usageError{"pass --yes to enable text search without a question"}
		}
		q := "Enable text search for " + bucket + "? [y/N] "
		if dry.Enabled {
			q = "Change the bundles of " + bucket + "? If they differ, the index is rebuilt (results are incomplete until it is done). [y/N] "
		}
		fmt.Fprint(a.Stdout, q)
		line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(a.Stdout, "Nothing changed.")
			return nil
		}
	}
	var out enableResult
	if err := c.Do(a.Ctx, http.MethodPut, path, in, &out); err != nil {
		return err
	}
	if a.json() {
		return json.NewEncoder(a.Stdout).Encode(out)
	}
	fmt.Fprintf(a.Stdout, "Text search enabled for %s. Indexing runs in the background: pinion search-text status %s/%s\n", bucket, alias, bucket)
	fmt.Fprintf(a.Stdout, "Search with: pinion search %s/%s 'text:WORD'\n", alias, bucket)
	return nil
}

type bucketStatus struct {
	Bucket       string           `json:"bucket"`
	Enabled      bool             `json:"enabled"`
	Since        time.Time        `json:"since"`
	Objects      int64            `json:"objects"`
	Skipped      int64            `json:"skipped"`
	SkipReasons  map[string]int64 `json:"skipReasons"`
	BackfillDone bool             `json:"backfillDone"`
	Updated      time.Time        `json:"updated"`
	DiskBytes    int64            `json:"diskBytes"`
	Progress     float64          `json:"progress"`
	Retry        int64            `json:"retry"`
	MergeNote    string           `json:"mergeNote"`
	Documents    int64            `json:"documents"`
	Bundles      []any            `json:"bundles"`
}

func (a *App) skipped(c *admin.Client, bucket, reason string) error {
	after, n := "", 0
	for {
		q := url.Values{"limit": {"1000"}}
		if reason != "" {
			q.Set("reason", reason)
		}
		if after != "" {
			q.Set("after", after)
		}
		var out struct {
			Objects []struct {
				Key    string `json:"key"`
				Reason string `json:"reason"`
			} `json:"objects"`
			Truncated bool   `json:"truncated"`
			Next      string `json:"next"`
		}
		if err := c.Do(a.Ctx, http.MethodGet, "/text-index/"+url.PathEscape(bucket)+"/skipped?"+q.Encode(), nil, &out); err != nil {
			return err
		}
		for _, o := range out.Objects {
			n++
			if a.json() {
				json.NewEncoder(a.Stdout).Encode(o)
			} else {
				fmt.Fprintf(a.Stdout, "%-22s %s\n", o.Reason, o.Key)
			}
		}
		if !out.Truncated || out.Next == "" {
			break
		}
		after = out.Next
	}
	if !a.json() {
		fmt.Fprintf(a.Stderr, "%d object(s) not indexed\n", n)
	}
	return nil
}

func (a *App) status(c *admin.Client, bucket string) error {
	path := "/text-index"
	if bucket != "" {
		path += "/" + url.PathEscape(bucket)
	}
	var out struct {
		Buckets []bucketStatus `json:"buckets"`
		Duty    string         `json:"duty"` // a cluster: the node holding the index
	}
	if err := c.Do(a.Ctx, http.MethodGet, path, nil, &out); err != nil {
		return err
	}
	if a.json() {
		enc := json.NewEncoder(a.Stdout)
		for _, b := range out.Buckets {
			if err := enc.Encode(b); err != nil {
				return err
			}
		}
		return nil
	}
	if len(out.Buckets) == 0 {
		fmt.Fprintln(a.Stdout, "No bucket has text search. Enable it with: pinion search-text enable ALIAS/BUCKET")
		return nil
	}
	tw := tabwriter.NewWriter(a.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "BUCKET\tSTATE\tINDEXED\tSKIPPED\tINDEX SIZE\tUPDATED")
	for _, b := range out.Buckets {
		state := "off"
		switch {
		case b.Enabled && b.BackfillDone:
			state = "ready"
		case b.Enabled:
			state = fmt.Sprintf("indexing %d%%", int(b.Progress*100))
		}
		upd := "-"
		if !b.Updated.IsZero() {
			upd = b.Updated.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n", b.Bucket, state, b.Objects, b.Skipped, size(b.DiskBytes), upd)
	}
	tw.Flush()
	if out.Duty != "" {
		fmt.Fprintf(a.Stdout, "The index is held by %s (the cluster's metadata leader); every node answers.\n", out.Duty)
	}
	for _, b := range out.Buckets {
		if len(b.SkipReasons) > 0 {
			var parts []string
			for r, n := range b.SkipReasons {
				parts = append(parts, fmt.Sprintf("%s %d", r, n))
			}
			sort.Strings(parts)
			fmt.Fprintf(a.Stdout, "%s: not indexed: %s (pinion search-text skipped ALIAS/%s)\n", b.Bucket, strings.Join(parts, ", "), b.Bucket)
		}
		if b.Retry > 0 {
			fmt.Fprintf(a.Stdout, "%s: %d object(s) are being sent again to the newer extractors\n", b.Bucket, b.Retry)
		}
		if b.MergeNote != "" {
			fmt.Fprintf(a.Stdout, "%s: %s\n", b.Bucket, b.MergeNote)
		}
		if len(b.Bundles) > 0 {
			fmt.Fprintf(a.Stdout, "%s: %d bundle rule(s); %d document(s) indexed\n", b.Bucket, len(b.Bundles), b.Documents)
		}
	}
	return nil
}

func size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func duration(sec float64) string {
	d := time.Duration(sec * float64(time.Second))
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()+0.5))
	}
	return fmt.Sprintf("%.1f hours", d.Hours())
}

// ---------------------------------------------------------------- aliases

type alias struct {
	URL       string `json:"url"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
	Region    string `json:"region"`
	CAFile    string `json:"caFile"`
	Insecure  bool   `json:"insecure"`
}

// lookup finds an alias like Pinion's CLI does: PINION_HOST_<alias>,
// MC_HOST_<alias>, then the config file of PINION_CONFIG_DIR (or ~/.pinion).
func (a *App) lookup(name string) (alias, error) {
	for _, prefix := range []string{"PINION_HOST_", "MC_HOST_"} {
		v := a.Getenv(prefix + name)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.User == nil {
			continue
		}
		sk, _ := u.User.Password()
		al := alias{AccessKey: u.User.Username(), SecretKey: sk}
		u.User = nil
		al.URL = u.String()
		return al, nil
	}
	dir := a.Getenv("PINION_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return alias{}, err
		}
		dir = filepath.Join(home, ".pinion")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return alias{}, err
	}
	var cf struct {
		Aliases map[string]alias `json:"aliases"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cf); err != nil {
			return alias{}, fmt.Errorf("parse %s: %w", filepath.Join(dir, "config.json"), err)
		}
	}
	al, ok := cf.Aliases[name]
	if !ok {
		return alias{}, fmt.Errorf("unknown alias %q (add it with `pinion alias set %s URL ACCESS_KEY SECRET_KEY`)", name, name)
	}
	return al, nil
}

func (a *App) client(name string) (*admin.Client, error) {
	al, err := a.lookup(name)
	if err != nil {
		return nil, err
	}
	c := admin.New(al.URL, al.AccessKey, al.SecretKey)
	c.Region = al.Region
	if al.CAFile != "" || al.Insecure {
		cfg := &tls.Config{InsecureSkipVerify: al.Insecure} //nolint:gosec // the alias asks for it (development)
		if al.CAFile != "" {
			pem, err := os.ReadFile(al.CAFile)
			if err != nil {
				return nil, err
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("%s holds no PEM certificate", al.CAFile)
			}
			cfg.RootCAs = pool
		}
		c.HTTP = &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, Proxy: http.ProxyFromEnvironment}}
	}
	return c, nil
}
