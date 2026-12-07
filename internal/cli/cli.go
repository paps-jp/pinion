// SPDX-License-Identifier: MIT OR Apache-2.0

// Package cli implements the pinion command line. One binary is both the
// server (pinion server) and the client (pinion mb/ls/cp/rm/...).
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/version"
)

// Exit codes are part of the CLI contract.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// Env abstracts the process environment for testability.
type Env struct {
	Stdout, Stderr io.Writer
	Stdin          io.Reader
	Getenv         func(string) string
	// Environ lists the environment (for prefixed settings); defaults to os.Environ.
	Environ func() []string
	Ctx     context.Context
}

// App is one CLI invocation.
type App struct {
	Env
	JSON bool
	// Insecure skips TLS certificate verification for remote targets.
	Insecure bool
}

type command struct {
	name, usage, summary string
	run                  func(a *App, args []string) error
}

var commands []command

func init() {
	commands = []command{
		{"server", "server [flags] [DIR]", "Start the S3 server (default data dir ~/.pinion/data)", runServer},
		{"mb", "mb [--ignore-existing] [--trash 7d] [--lock governance:30d] ALIAS/BUCKET...", "Make buckets (optionally with the trash or Object Lock enabled)", runMB},
		{"rb", "rb [--force] [--dry-run] ALIAS/BUCKET...", "Remove buckets", runRB},
		{"ls", "ls [--recursive] [--versions] ALIAS[/BUCKET[/PREFIX]]", "List buckets, objects or object versions", runLS},
		{"cp", "cp [--recursive] SOURCE... TARGET", "Copy files and objects (local <-> remote, remote -> remote)", runCP},
		{"rm", "rm [--recursive --force] [--dry-run] ALIAS/BUCKET/KEY...", "Remove objects", runRM},
		{"cat", "cat ALIAS/BUCKET/KEY...", "Write objects to stdout", runCat},
		{"stat", "stat ALIAS/BUCKET/KEY...", "Show object metadata", runStat},
		{"alias", "alias set NAME URL ACCESS_KEY SECRET_KEY [--ca FILE] [--region REGION] | alias ls | alias rm NAME", "Manage server aliases", runAlias},
		{"admin", adminUsage, "Manage users, groups, policies, service accounts and configuration backups", runAdmin},
		{"minio", minioUsage, "Check the drives of a MinIO deployment before an import or takeover (read-only)", runMinio},
		{"migrate", migrateUsage, "Migrate buckets and objects from MinIO or any S3 server (plan, run, sync, import)", runMigrate},
		{"trash", "trash enable|disable|info ALIAS/BUCKET [--days 7d]", "Keep deleted and overwritten data recoverable for N days", runTrash},
		{"quota", quotaUsage, "Hard size limit of a bucket (writes above it are refused)", runQuota},
		{"encrypt", encryptUsage, "Default server-side encryption of a bucket (SSE-S3 or SSE-KMS)", runEncrypt},
		{"lock", lockUsage, "Object Lock default retention of a bucket (WORM, ransomware protection)", runLock},
		{"retention", retentionUsage, "Object Lock retention of an object version", runRetention},
		{"legalhold", legalHoldUsage, "Legal hold of an object version", runLegalHold},
		{"restore", "restore ALIAS/BUCKET[/PREFIX] --at TIME | --ago 1h [--dry-run]", "Rewind objects to their state at a point in time", runRestore},
		{"lifecycle", "lifecycle get|set|rm ALIAS/BUCKET [FILE] | lifecycle run ALIAS [--at TIME]", "Manage lifecycle rules (expiration)", runLifecycle},
		{"status", "status ALIAS", "Show the protection level and the next steps to improve it", runStatus},
		{"apply", "apply -f pinion.yaml ALIAS [--plan]", "Apply a declarative configuration (buckets, policies, users, groups)", runApply},
		{"diff", "diff -f pinion.yaml ALIAS", "Show what `pinion apply` would change", runDiff},
		{"verify", "verify ALIAS[/BUCKET[/PREFIX]] [--no-deep] | verify --replica ALIAS/BUCKET", "Scrub stored data for bitrot and missing shards, or compare with the replicas (read-only)", runVerify},
		{"replicate", replicateUsage, "One-way replication of new versions to another S3 server (Pinion, MinIO, AWS S3, R2)", runReplicate},
		{"backup", backupUsage, "Back up buckets to another Pinion: ask and compare a number, or use a receiving code (no keys to copy)", runBackup},
		{"dev", devUsage, "Run a multi-node cluster in one process for learning and tests (chaos enabled)", runDev},
		{"cluster", clusterUsage, "Create (init), join and inspect multi-node clusters with automatic mutual TLS", runCluster},
		{"join", joinUsage, "Add this machine to a running cluster as a node of a new pool, then run the server", runJoin},
		{"service", serviceUsage, "Run the server as a Windows service (install, start, stop, status, uninstall)", runService},
		{"chaos", chaosUsage, "Inject drive faults into a dev or PINION_CHAOS=1 server (kill, slow, corrupt, revive)", runChaos},
		{"doctor", "doctor [ALIAS] [--data-dir DIR] [--port 9000]", "Diagnose connectivity, clocks, TLS, protection and local disks", runDoctor},
		{"events", "events add|ls|rm ALIAS/BUCKET ... | events targets|replay|retry ALIAS", "Bucket event notifications (webhooks), replay and dead-letter retry", runEvents},
		{"plugin", pluginUsage, "Plugins: WASM and gRPC extensions (status, reload), CLI plugins (pinion-<name> on PATH) and manifests", runPlugin},
		{"mcp", mcpUsage, "Serve the Model Context Protocol for AI agents (read-only by default; writes need a person's approval)", runMCP},
		{"search", searchUsage, "Find objects by key, size, age, content type, metadata, tags and contents (text:)", runSearch},
		{"wait", "wait [--timeout 60s] URL|ALIAS", "Wait until a server is ready (for CI pipelines)", runWait},
		{"version", "version | version enable|suspend|info ALIAS/BUCKET", "Print version information, or manage bucket versioning", runVersion},
	}
}

// UsageError is reported with exit code 2.
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func usagef(format string, args ...any) error { return &UsageError{fmt.Sprintf(format, args...)} }

// Main runs the CLI and returns the exit code.
func Main(args []string, env Env) int {
	if env.Ctx == nil {
		env.Ctx = context.Background()
	}
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	if env.Environ == nil {
		env.Environ = os.Environ
	}
	a := &App{Env: env}
	// Global flags may appear anywhere.
	var rest []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			a.JSON = true
		case "--output", "-o":
			if i+1 < len(args) {
				a.JSON = args[i+1] == "json"
				i++
			}
		case "--output=json", "-o=json":
			a.JSON = true
		case "--insecure":
			a.Insecure = true
		default:
			rest = append(rest, args[i])
		}
	}
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "--help" || rest[0] == "-h" {
		a.printUsage(a.Stdout)
		return ExitOK
	}
	if rest[0] == "--version" {
		rest[0] = "version"
	}
	for _, c := range commands {
		if c.name == rest[0] {
			err := c.run(a, rest[1:])
			return a.finish(c, err)
		}
	}
	if code, ok := a.runExternal(rest[0], rest[1:]); ok {
		return code
	}
	a.reportError(usagef("unknown command %q", rest[0]))
	a.printUsage(a.Stderr)
	return ExitUsage
}

func (a *App) finish(c command, err error) int {
	if err == nil {
		return ExitOK
	}
	a.reportError(err)
	var ue *UsageError
	if errors.As(err, &ue) {
		if !a.JSON {
			fmt.Fprintf(a.Stderr, "usage: pinion %s\n", c.usage)
		}
		return ExitUsage
	}
	return ExitError
}

func (a *App) printUsage(w io.Writer) {
	fmt.Fprintf(w, "Pinion %s - S3 compatible object storage (MinIO compatible)\n\nUsage:\n", version.Version)
	for _, c := range commands {
		fmt.Fprintf(w, "  pinion %-10s %s\n", c.name, c.summary)
	}
	fmt.Fprint(w, "\nGlobal flags:\n  --output json   machine-readable output (one JSON document per line)\n  --insecure      skip TLS certificate verification (development only)\n\n"+
		"Quick start:\n  pinion server            # start a server; registers the alias \"local\"\n"+
		"  pinion mb local/photos   # create a bucket\n  pinion cp a.jpg local/photos/\n")
}

type jsonError struct {
	Status string         `json:"status"`
	Error  map[string]any `json:"error"`
}

func (a *App) reportError(err error) {
	code, msg, hint := "Error", err.Error(), ""
	var ae *client.APIError
	var ue *UsageError
	switch {
	case errors.As(err, &ae):
		code, msg, hint = ae.Code, ae.Message, ae.Hint
		if msg == "" {
			msg = ae.Error()
		}
	case errors.As(err, &ue):
		code = "UsageError"
	}
	if a.JSON {
		e := map[string]any{"code": code, "message": msg}
		if hint != "" {
			e["hint"] = hint
		}
		a.printJSON(a.Stderr, jsonError{Status: "error", Error: e})
		return
	}
	fmt.Fprintf(a.Stderr, "pinion: %s: %s\n", code, msg)
	if hint != "" {
		fmt.Fprintf(a.Stderr, "  hint: %s\n", hint)
	}
}

func (a *App) printJSON(w io.Writer, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintln(w, string(b))
}

// emit prints v as JSON in --output json mode, or text otherwise.
func (a *App) emit(v any, text string) {
	if a.JSON {
		a.printJSON(a.Stdout, v)
		return
	}
	if text != "" {
		fmt.Fprintln(a.Stdout, text)
	}
}

// ---------------------------------------------------------------- flags

type flagSet struct {
	bools   map[string]*bool
	strings map[string]*string
	aliases map[string]string
}

func newFlags() *flagSet {
	return &flagSet{bools: map[string]*bool{}, strings: map[string]*string{}, aliases: map[string]string{}}
}

func (f *flagSet) Bool(name string, aliases ...string) *bool {
	v := new(bool)
	f.bools[name] = v
	for _, al := range aliases {
		f.aliases[al] = name
	}
	return v
}

func (f *flagSet) String(name, def string, aliases ...string) *string {
	v := &def
	f.strings[name] = v
	for _, al := range aliases {
		f.aliases[al] = name
	}
	return v
}

// Parse accepts flags anywhere (interspersed with positional arguments),
// like MinIO's `minio server /data --console-address :9001`.
func (f *flagSet) Parse(args []string) ([]string, error) {
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if al, ok := f.aliases[name]; ok {
			name = al
		}
		if b, ok := f.bools[name]; ok {
			*b = !hasVal || val == "true" || val == "1"
			continue
		}
		if s, ok := f.strings[name]; ok {
			if !hasVal {
				if i+1 >= len(args) {
					return nil, usagef("flag --%s needs a value", name)
				}
				i++
				val = args[i]
			}
			*s = val
			continue
		}
		return nil, usagef("unknown flag %s (known: %s)", a, f.known())
	}
	return pos, nil
}

func (f *flagSet) known() string {
	var n []string
	for k := range f.bools {
		n = append(n, "--"+k)
	}
	for k := range f.strings {
		n = append(n, "--"+k)
	}
	sort.Strings(n)
	return strings.Join(n, ", ")
}

func humanSize(n int64) string {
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

func fmtTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02 15:04:05 MST")
}
