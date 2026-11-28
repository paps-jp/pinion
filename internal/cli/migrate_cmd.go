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

SOURCE and TARGET are aliases (e.g. "minio" and "local"); ALIAS/BUCKET limits
the migration to one bucket. Objects are copied over the S3 API, so any S3
compatible source works. run and sync are resumable: objects that are already
up to date on the target are skipped.`

func runMigrate(a *App, args []string) error {
	if len(args) == 0 {
		return usagef("missing subcommand (plan, run or sync)")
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
	pos, err := fl.Parse(args[1:])
	if err != nil {
		return err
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
		p, err := migrate.MakePlan(a.Ctx, src.c, dst.c, migrate.PlanOptions{Buckets: only, Sample: n})
		if err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, p)
			return nil
		}
		printPlan(a.Stdout, p, src.Alias, dst.Alias)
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
		if o.DryRun {
			fmt.Fprintf(a.Stdout, "dry run: %d actions planned, nothing was changed\n", sum.Planned)
		}
	}
	return err
}

func printPlan(w io.Writer, p *migrate.Plan, srcAlias, dstAlias string) {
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
	fmt.Fprintf(w, "\nNext: pinion migrate run %s %s   (resumable; add --dry-run to preview)\n", srcAlias, dstAlias)
}
