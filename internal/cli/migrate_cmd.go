// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/migrate"
)

const migrateUsage = `migrate plan SOURCE TARGET [--buckets a,b] [--sample 50]
       pinion migrate run  SOURCE TARGET [--buckets a,b] [--workers 4] [--versions latest|all] [--dry-run] [--verbose]
       pinion migrate sync SOURCE TARGET [--buckets a,b] [--workers 4] [--dry-run] [--remove] [--verbose]
       pinion migrate import DRIVE... TARGET [--plan] [--buckets a,b] [--workers 4] [--versions latest|all] [--dry-run] [--verbose]

SOURCE and TARGET are aliases (e.g. "minio" and "local"); ALIAS/BUCKET limits
the migration to one bucket. Objects are copied over the S3 API, so any S3
compatible source works. run and sync are resumable: objects that are already
up to date on the target are skipped.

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
	pos, err := fl.Parse(args[1:])
	if err != nil {
		return err
	}
	if *plan && sub != "import" {
		return usagef("--plan is only available with migrate import (use migrate plan)")
	}
	if sub == "import" {
		var n, s int
		if _, err := fmt.Sscan(*workers, &n); err != nil || n < 1 || n > 64 {
			return usagef("--workers must be between 1 and 64")
		}
		if _, err := fmt.Sscan(*sample, &s); err != nil {
			return usagef("invalid --sample")
		}
		if *versions != "latest" && *versions != "all" {
			return usagef("--versions must be latest or all")
		}
		if *remove {
			return usagef("--remove is not available with migrate import")
		}
		return a.runImport(pos, importOptions{plan: *plan, sample: s, verbose: *verbose,
			run: migrate.RunOptions{Buckets: splitList(*buckets), Workers: n, DryRun: *dryRun, Versions: *versions}})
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
	only := splitList(*buckets)
	if src.Bucket != "" {
		only = []string{src.Bucket}
	}
	switch sub {
	case "plan":
		var n int
		if _, err := fmt.Sscan(*sample, &n); err != nil {
			return usagef("invalid --sample")
		}
		p, err := migrate.MakePlan(a.Ctx, src.c, dst.c, migrate.PlanOptions{Buckets: only, Sample: n, Progress: a.planProgress(), ProgressInterval: 5 * time.Second})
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
		var n int
		if _, err := fmt.Sscan(*workers, &n); err != nil || n < 1 || n > 64 {
			return usagef("--workers must be between 1 and 64")
		}
		if *remove && sub != "sync" {
			return usagef("--remove is only available with migrate sync")
		}
		if *versions != "latest" && *versions != "all" {
			return usagef("--versions must be latest or all")
		}
		if *versions == "all" && *remove {
			return usagef("--remove cannot be combined with --versions all")
		}
		return a.runMigration(src.c, dst.c, migrate.RunOptions{Buckets: only, Workers: n, DryRun: *dryRun, Remove: *remove, Versions: *versions}, *verbose)
	}
	return usagef("unknown migrate subcommand %q", sub)
}

func (a *App) runMigration(src, dst *client.Client, o migrate.RunOptions, verbose bool) error {
	var count int64
	last := time.Now()
	emit := func(e migrate.Event) {
		if a.JSON {
			a.printJSON(a.Stdout, e)
			return
		}
		count++
		switch {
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
		case time.Since(last) > 2*time.Second:
			last = time.Now()
			fmt.Fprintf(a.Stdout, "...     %d objects processed\n", count)
		}
	}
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
	return err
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
		fmt.Fprintf(w, "%-24s %10d %10s %10s  %s\n", b.Name, b.Objects, humanSize(b.Bytes), onTarget, strings.Join(notes, "; "))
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
