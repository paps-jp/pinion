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
  pinion search-text enable ALIAS/BUCKET [--yes]   index the bucket's contents (shows an estimate first)
  pinion search-text disable ALIAS/BUCKET          stop and drop the bucket's index
  pinion search-text status ALIAS[/BUCKET]         indexing progress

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
	if len(pos) != 1 {
		return &usageError{"expected one ALIAS/BUCKET"}
	}
	alias, bucket, _ := strings.Cut(pos[0], "/")
	bucket = strings.TrimSuffix(bucket, "/")
	switch args[0] {
	case "enable":
		if bucket == "" {
			return &usageError{"enable takes ALIAS/BUCKET"}
		}
		c, err := a.client(alias)
		if err != nil {
			return err
		}
		return a.enable(c, alias, bucket, *yes)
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

func (a *App) enable(c *admin.Client, alias, bucket string, yes bool) error {
	path := "/text-index/" + url.PathEscape(bucket)
	var dry enableResult
	if err := c.Do(a.Ctx, http.MethodPut, path+"?dryRun=true", nil, &dry); err != nil {
		return err
	}
	e := dry.Estimate
	if !a.json() {
		fmt.Fprintf(a.Stdout, "%s: %d objects (%s); about %d look like text (%s).\n", bucket, e.Objects, size(e.Bytes), e.IndexableObjects, size(e.IndexableBytes))
		fmt.Fprintf(a.Stdout, "The index will take about %s of disk and %s to build (estimates).\n", size(e.IndexBytes), duration(e.Seconds))
	}
	if dry.Enabled {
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
		fmt.Fprint(a.Stdout, "Enable text search for "+bucket+"? [y/N] ")
		line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(a.Stdout, "Nothing changed.")
			return nil
		}
	}
	var out enableResult
	if err := c.Do(a.Ctx, http.MethodPut, path, nil, &out); err != nil {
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
}

func (a *App) status(c *admin.Client, bucket string) error {
	path := "/text-index"
	if bucket != "" {
		path += "/" + url.PathEscape(bucket)
	}
	var out struct {
		Buckets []bucketStatus `json:"buckets"`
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
			state = "indexing"
		}
		upd := "-"
		if !b.Updated.IsZero() {
			upd = b.Updated.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n", b.Bucket, state, b.Objects, b.Skipped, size(b.DiskBytes), upd)
	}
	tw.Flush()
	for _, b := range out.Buckets {
		if len(b.SkipReasons) > 0 {
			var parts []string
			for r, n := range b.SkipReasons {
				parts = append(parts, fmt.Sprintf("%s %d", r, n))
			}
			fmt.Fprintf(a.Stdout, "%s: not indexed: %s\n", b.Bucket, strings.Join(parts, ", "))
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
