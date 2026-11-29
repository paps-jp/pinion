// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/migrate"
)

const migrateUsage = `migrate plan SOURCE TARGET [--buckets a,b] [--sample 50] [--max-objects N]
       pinion migrate run  SOURCE TARGET [--buckets a,b] [--workers 4] [--parallel 1] [--versions latest|all] [--retry-until-done] [--dry-run] [--verbose]
       pinion migrate sync SOURCE TARGET [--buckets a,b] [--workers 4] [--parallel 1] [--remove] [--retry-until-done] [--dry-run] [--verbose]
       pinion migrate import DRIVE... TARGET [--plan] [--buckets a,b] [--workers 4] [--parallel 1] [--versions latest|all] [--retry-until-done] [--dry-run] [--verbose]

SOURCE and TARGET are aliases (e.g. "minio" and "local"); ALIAS/BUCKET limits
the migration to one bucket. Objects are copied over the S3 API, so any S3
compatible source works. The source and target listings are compared as
sorted streams, so memory does not grow with the number of objects.

--workers is the number of copies in flight per stream; --parallel N splits
every bucket by its top-level prefixes and runs up to N of them at the same
time (N x workers copies in flight). Progress is saved (--state FILE, by
default under the config directory; --no-state turns it off): when a run
stops, the same command resumes it after the last completed key of every
prefix; --fresh starts over. A run that finished starts over the next time,
comparing everything again (objects already up to date are skipped).

--retry-until-done reruns a run that stopped with an error (an object that
failed after its retries, a lost connection, a listing that failed) from the
saved state after a pause of 10s, doubling up to 5 minutes, until it
finishes. It gives up after an hour without any object copied, and at once
on errors waiting cannot fix (AccessDenied, InvalidAccessKeyId,
SignatureDoesNotMatch). Ctrl+C stops it.

plan lists every object; --max-objects N stops counting a bucket after N
objects (the counts are then lower bounds), for a quick look at very large
buckets. Its progress goes to stderr.

import reads the drives of a stopped MinIO server directly (format "xl" or
"xl-single"; DRIVE may use ellipses such as /data{1...4}), without the MinIO
process: they are opened read-only, missing drives are rebuilt from parity,
and every object is checked against its ETag. --plan reports what would be
migrated, as migrate plan does. Encrypted and compressed objects are not
read; copy them with migrate run while MinIO is up.`

func runMigrate(a *App, args []string) error {
	if len(args) == 0 {
		return usagef("missing subcommand (plan, run, sync or import)")
	}
	sub := args[0]
	fl := newFlags()
	buckets := fl.String("buckets", "")
	sample := fl.String("sample", "50")
	workers := fl.String("workers", "4")
	dryRun := fl.Bool("dry-run")
	remove := fl.Bool("remove")
	verbose := fl.Bool("verbose", "v")
	versions := fl.String("versions", "latest")
	plan := fl.Bool("plan")
	parallel := fl.String("parallel", "1")
	stateFile := fl.String("state", "")
	noState := fl.Bool("no-state")
	fresh := fl.Bool("fresh")
	maxObjects := fl.String("max-objects", "0")
	retryDone := fl.Bool("retry-until-done")
	pos, err := fl.Parse(args[1:])
	if err != nil {
		return err
	}
	var nWorkers, nParallel, nSample int
	var nMax int64
	if _, err := fmt.Sscan(*workers, &nWorkers); err != nil || nWorkers < 1 || nWorkers > 256 {
		return usagef("--workers must be between 1 and 256")
	}
	if _, err := fmt.Sscan(*parallel, &nParallel); err != nil || nParallel < 1 || nParallel > 256 {
		return usagef("--parallel must be between 1 and 256")
	}
	if _, err := fmt.Sscan(*sample, &nSample); err != nil || nSample < 0 {
		return usagef("invalid --sample")
	}
	if _, err := fmt.Sscan(*maxObjects, &nMax); err != nil || nMax < 0 {
		return usagef("invalid --max-objects")
	}
	if *versions != "latest" && *versions != "all" {
		return usagef("--versions must be latest or all")
	}
	run := migrate.RunOptions{Buckets: splitList(*buckets), Workers: nWorkers, Parallel: nParallel, DryRun: *dryRun,
		Remove: *remove, Versions: *versions, Fresh: *fresh}
	state := stateOptions{file: *stateFile, off: *noState}
	if *plan && sub != "import" {
		return usagef("--plan is only available with migrate import (use migrate plan)")
	}
	if sub == "import" {
		if *remove {
			return usagef("--remove is not available with migrate import")
		}
		return a.runImport(pos, importOptions{plan: *plan, sample: nSample, maxObjects: nMax, verbose: *verbose, retry: *retryDone, run: run, state: state})
	}
	if len(pos) != 2 {
		return usagef("migrate %s needs SOURCE and TARGET aliases", sub)
	}
	src, err := a.parseTarget(pos[0], true)
	if err != nil {
		return err
	}
	dst, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	if src.Key != "" || dst.Key != "" || dst.Bucket != "" && dst.Bucket != src.Bucket {
		return usagef("SOURCE and TARGET must be ALIAS or ALIAS/BUCKET (the same bucket name on both sides)")
	}
	if src.Bucket != "" {
		run.Buckets = []string{src.Bucket}
	}
	switch sub {
	case "plan":
		p, err := migrate.MakePlan(a.Ctx, src.c, dst.c, migrate.PlanOptions{Buckets: run.Buckets, Sample: nSample, MaxObjects: nMax,
			Progress: a.planProgress(), ProgressInterval: 5 * time.Second})
		if err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, p)
			return nil
		}
		printPlan(a.Stdout, p, src.Alias, dst.Alias, fmt.Sprintf("pinion migrate run %s %s", src.Alias, dst.Alias))
		return nil
	case "run", "sync":
		if *remove && sub != "sync" {
			return usagef("--remove is only available with migrate sync")
		}
		if *versions == "all" && *remove {
			return usagef("--remove cannot be combined with --versions all")
		}
		run.SourceID, run.TargetID = src.c.Endpoint.String(), dst.c.Endpoint.String()
		if err := a.setState(&run, state, sub); err != nil {
			return err
		}
		return a.runMigration(src.c, dst.c, run, *verbose, *retryDone)
	}
	return usagef("unknown migrate subcommand %q", sub)
}

func (a *App) runMigration(src, dst *client.Client, o migrate.RunOptions, verbose, retry bool) error {
	var count, copied, skipped int64
	start := time.Now()
	last := start
	if o.StateFile != "" && !a.JSON {
		fmt.Fprintf(a.Stderr, "progress is saved to %s: if the run stops, the same command resumes it (--fresh starts over)\n", o.StateFile)
	}
	emit := func(e migrate.Event) {
		if a.JSON {
			a.printJSON(a.Stdout, e)
			return
		}
		count++
		switch e.Type {
		case migrate.EventCopied:
			copied++
		case migrate.EventSkipped:
			skipped++
		}
		switch {
		case e.Type == migrate.EventResumed && e.Key != "":
			fmt.Fprintf(a.Stdout, "resume  %s/%s %s\n", e.Bucket, e.Key, e.Reason)
		case e.Type == migrate.EventResumed:
			fmt.Fprintf(a.Stdout, "resume  %s: %s\n", e.Bucket, e.Reason)
		case e.Type == migrate.EventFailed:
			fmt.Fprintf(a.Stderr, "FAILED  %s/%s: %s\n", e.Bucket, e.Key, e.Error)
		case e.Type == migrate.EventConfig && e.Error != "":
			fmt.Fprintf(a.Stderr, "WARNING %s: %s not copied: %s\n", e.Bucket, e.Reason, e.Error)
		case e.Type == migrate.EventConfig:
			fmt.Fprintf(a.Stdout, "config  %s: %s\n", e.Bucket, e.Reason)
		case e.Type == migrate.EventPlanned && e.Key == "":
			fmt.Fprintf(a.Stdout, "would %s on bucket %s\n", e.Reason, e.Bucket)
		case e.Type == migrate.EventBucket:
			fmt.Fprintf(a.Stdout, "bucket  %s\n", e.Bucket)
		case e.Type == migrate.EventPlanned:
			fmt.Fprintf(a.Stdout, "would %-6s %s/%s (%s)\n", e.Reason, e.Bucket, e.Key, humanSize(e.Size))
		case verbose:
			mark := ""
			if e.Verified {
				mark = " ✔ verified"
			}
			fmt.Fprintf(a.Stdout, "%-7s %s/%s (%s)%s\n", e.Type, e.Bucket, e.Key, humanSize(e.Size), mark)
		case time.Since(last) > 5*time.Second:
			last = time.Now()
			el := time.Since(start)
			fmt.Fprintf(a.Stdout, "...     %s processed (%s copied, %s up to date), %.0f/s, %s\n", thousands(count), thousands(copied),
				thousands(skipped), float64(count)/el.Seconds(), el.Round(time.Second))
		}
	}
	if !retry {
		_, err := a.runOnce(src, dst, o, emit)
		return err
	}
	// --retry-until-done: rerun from the saved state after an error, waiting
	// longer each time, until the run finishes, the error cannot go away,
	// or no attempt made progress for retryGiveUp.
	wait := retryFirstWait
	lastProgress := time.Now()
	for attempt := 1; ; attempt++ {
		sum, err := a.runOnce(src, dst, o, emit)
		if err == nil || a.Ctx.Err() != nil {
			return err
		}
		if sum.Copied+sum.Removed > 0 {
			lastProgress, wait = time.Now(), retryFirstWait
		}
		if code := permanentError(err); code != "" {
			fmt.Fprintf(a.Stderr, "not retrying: %s cannot be fixed by waiting\n", code)
			return err
		}
		if time.Since(lastProgress) > retryGiveUp {
			fmt.Fprintf(a.Stderr, "giving up: no progress for %s\n", retryGiveUp)
			return err
		}
		fmt.Fprintf(a.Stderr, "attempt %d stopped: %v\nresuming in %s (--retry-until-done)\n", attempt, err, wait)
		if err := retrySleep(a.Ctx, wait); err != nil {
			return err
		}
		wait = min(2*wait, retryMaxWait)
		o.Fresh = false // continue from the saved state
	}
}

// Retry timing for --retry-until-done (variables for tests).
var (
	retryFirstWait = 10 * time.Second
	retryMaxWait   = 5 * time.Minute
	retryGiveUp    = time.Hour
	retrySleep     = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
)

// permanentError returns the S3 error code of err when retrying cannot help
// (wrong credentials or permissions), else "".
func permanentError(err error) string {
	var ae *client.APIError
	if errors.As(err, &ae) {
		switch ae.Code {
		case "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidBucketName", "AllAccessDisabled":
			return ae.Code
		}
	}
	return ""
}

// runOnce runs the migration once and prints its summary.
func (a *App) runOnce(src, dst *client.Client, o migrate.RunOptions, emit func(migrate.Event)) (migrate.Summary, error) {
	sum, err := migrate.Run(a.Ctx, src, dst, o, emit)
	if a.JSON {
		a.printJSON(a.Stdout, map[string]any{"type": "summary", "summary": sum})
	} else {
		fmt.Fprintf(a.Stdout, "\nbuckets %d, copied %d (%s, %d verified end to end), skipped %d (already up to date), removed %d, failed %d, in %s\n",
			sum.Buckets, sum.Copied, humanSize(sum.Bytes), sum.Verified, sum.Skipped, sum.Removed, sum.Failed, sum.Duration.Round(time.Millisecond))
		if sum.Configs+sum.ConfigErrors > 0 {
			fmt.Fprintf(a.Stdout, "bucket settings: %d copied, %d not copied (see the warnings)\n", sum.Configs, sum.ConfigErrors)
		}
		if o.DryRun {
			fmt.Fprintf(a.Stdout, "dry run: %d actions planned, nothing was changed\n", sum.Planned)
		}
	}
	return sum, err
}

func printPlan(w io.Writer, p *migrate.Plan, srcAlias, dstAlias, next string) {
	fmt.Fprintf(w, "Migration plan: %s (%s, server %q) -> %s (%s, server %q)\n\n", srcAlias, p.Source, p.SourceServer, dstAlias, p.Target, p.TargetServer)
	fmt.Fprintf(w, "%-24s %10s %10s %10s  %s\n", "BUCKET", "OBJECTS", "SIZE", "ON TARGET", "NOTES")
	for _, b := range p.Buckets {
		onTarget := "-"
		if b.TargetExists {
			onTarget = fmt.Sprint(b.TargetObjects)
		}
		var notes []string
		for _, f := range b.Features {
			notes = append(notes, "["+f.Impact+"] "+f.Name)
		}
		if b.SampledTagged > 0 {
			notes = append(notes, fmt.Sprintf("[ok] tags on %d/%d sampled objects", b.SampledTagged, b.Sampled))
		}
		if len(notes) == 0 {
			notes = []string{"ok"}
		}
		objects := fmt.Sprint(b.Objects)
		if b.Truncated {
			objects = ">=" + objects
			notes = append(notes, "[info] counted up to --max-objects; the figures are lower bounds")
		}
		fmt.Fprintf(w, "%-24s %10s %10s %10s  %s\n", b.Name, objects, humanSize(b.Bytes), onTarget, strings.Join(notes, "; "))
	}
	fmt.Fprintf(w, "%-24s %10d %10s\n\n", "TOTAL", p.Objects, humanSize(p.Bytes))
	for _, b := range p.Buckets {
		for _, f := range b.Features {
			fmt.Fprintf(w, "  %s / %s [%s]: %s\n", b.Name, f.Name, f.Impact, f.Detail)
		}
	}
	section := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s\n", title)
		for _, it := range items {
			fmt.Fprintf(w, "  - %s\n", it)
		}
	}
	section("BLOCKERS (fix before migrating):", p.Blockers)
	section("Will be migrated:", p.WillMigrate)
	section("Will NOT be migrated:", p.NotMigrated)
	section("Manual steps:", p.ManualSteps)
	fmt.Fprintf(w, "\nNext: %s   (resumable; add --dry-run to preview)\n", next)
}

// planProgress prints MakePlan's progress to stderr (stdout keeps only the
// plan): a line every few seconds and one when a bucket is done; JSON lines
// with --output json.
func (a *App) planProgress() func(migrate.PlanProgress) {
	return func(p migrate.PlanProgress) {
		if a.JSON {
			a.printJSON(a.Stderr, map[string]any{"type": "progress", "progress": p})
			return
		}
		el := p.Elapsed.Round(time.Second)
		switch p.Phase {
		case migrate.PhaseDone:
			fmt.Fprintf(a.Stderr, "scanned  %s (%d/%d): %s objects, %s in %s\n", p.Bucket, p.Index, p.Buckets, thousands(p.Objects), humanSize(p.Bytes), el)
		case migrate.PhaseVersions:
			fmt.Fprintf(a.Stderr, "scanning %s (%d/%d): counting old versions, %s seen, %s\n", p.Bucket, p.Index, p.Buckets, thousands(p.Versions), el)
		case migrate.PhaseSample:
			fmt.Fprintf(a.Stderr, "scanning %s (%d/%d): inspecting sampled objects, %s\n", p.Bucket, p.Index, p.Buckets, el)
		case migrate.PhaseTarget:
			fmt.Fprintf(a.Stderr, "scanning %s (%d/%d): counting objects on the target, %s\n", p.Bucket, p.Index, p.Buckets, el)
		default:
			fmt.Fprintf(a.Stderr, "scanning %s (%d/%d): %s objects, %s so far, %s\n", p.Bucket, p.Index, p.Buckets, thousands(p.Objects), humanSize(p.Bytes), el)
		}
	}
}

// thousands formats n with comma separators (1,234,567).
func thousands(n int64) string {
	s := fmt.Sprint(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// stateOptions are the --state / --no-state flags.
type stateOptions struct {
	file string
	off  bool
}

// setState picks the file that records the progress of a run: --state, or
// a file under the config directory named after the source, the target and
// the options, so rerunning the same command resumes it.
func (a *App) setState(o *migrate.RunOptions, st stateOptions, sub string) error {
	if st.off || o.DryRun {
		if st.file != "" && st.off {
			return usagef("--state and --no-state cannot be combined")
		}
		return nil
	}
	if st.file != "" {
		o.StateFile = st.file
		return nil
	}
	id := strings.Join([]string{sub, o.SourceID, o.TargetID, o.Versions, fmt.Sprint(o.Remove), fmt.Sprint(o.Parallel > 1), strings.Join(o.Buckets, ",")}, "\n")
	sum := sha256.Sum256([]byte(id))
	o.StateFile = filepath.Join(a.configDir(), "migrate", hex.EncodeToString(sum[:8])+".json")
	return nil
}
