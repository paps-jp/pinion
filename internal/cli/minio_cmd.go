// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/minioformat"
	"github.com/paps-jp/pinion/internal/topology"
)

const minioUsage = `minio check DRIVE... [--buckets a,b] [--prefix P] [--sample 10000] [--all] [--no-read]

Reads the drives of a MinIO deployment (format "xl" or "xl-single"; DRIVE may
use ellipses such as /data{1...4}) and reports what an import or a takeover
would meet: the xl.meta versions, objects that cannot be read (encrypted or
compressed), keys stored below another key (MinIO does not list them), and
every object whose data does not match its ETag. Only reads: MinIO may keep
running (objects written during the check may then show up as failures).

--sample N checks N keys per bucket spread over its top-level prefixes
(default 10000); --all checks every key; --no-read reads only the metadata.
The IAM section counts the users, policies and other entries MinIO keeps,
without reading their names or contents.`

func runMinio(a *App, args []string) error {
	if len(args) == 0 || args[0] != "check" {
		return usagef("usage: pinion %s", minioUsage)
	}
	fl := newFlags()
	buckets := fl.String("buckets", "")
	prefix := fl.String("prefix", "")
	sample := fl.String("sample", "10000")
	all := fl.Bool("all")
	noRead := fl.Bool("no-read")
	pos, err := fl.Parse(args[1:])
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usagef("minio check needs the MinIO drive directories")
	}
	var n int
	if _, err := fmt.Sscan(*sample, &n); err != nil || n < 1 {
		return usagef("invalid --sample")
	}
	if *all {
		n = 0
	}
	dirs, err := topology.ExpandEllipses(pos)
	if err != nil {
		return usagef("%v", err)
	}
	dep, err := minioformat.Open(dirs)
	if err != nil {
		return fmt.Errorf("open the MinIO drives: %w", err)
	}
	progress := func(b minioformat.BucketCheck) {
		if a.JSON {
			return
		}
		fmt.Fprintf(a.Stderr, "checking %s: %s keys, %s read (%s), %d failed\n", b.Name, thousands(b.Keys), thousands(b.Read), humanSize(b.ReadBytes), b.Failed)
	}
	rep, err := dep.Check(a.Ctx, minioformat.CheckOptions{Buckets: splitList(*buckets), Prefix: *prefix, Sample: n, NoRead: *noRead}, progress)
	if err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, rep)
	} else {
		printMinioCheck(a, rep, n)
	}
	for _, b := range rep.Buckets {
		if b.Failed > 0 {
			return fmt.Errorf("%d objects could not be read or did not match their ETag", b.Failed)
		}
	}
	return nil
}

func printMinioCheck(a *App, rep *minioformat.CheckReport, sample int) {
	w := a.Stdout
	scope := "every key"
	if sample > 0 {
		scope = fmt.Sprintf("a sample of up to %d keys per bucket", sample)
	}
	fmt.Fprintf(w, "MinIO deployment %s: format %s, %d set(s), %d drive(s); checked %s in %s\n\n", rep.DeploymentID, rep.Format, rep.Sets, rep.Drives,
		scope, (time.Duration(rep.DurationMs) * time.Millisecond).Round(time.Millisecond))
	fmt.Fprintf(w, "%-20s %10s %10s %10s %10s %8s %8s %8s %8s %8s  %s\n", "BUCKET", "KEYS", "VERSIONS", "SIZE", "READ OK", "INLINE", "MPU", "SSE", "COMPR", "FAILED", "XL.META")
	for _, b := range rep.Buckets {
		var mv []string
		for k, v := range b.MetaVersions {
			mv = append(mv, fmt.Sprintf("%s:%d", k, v))
		}
		fmt.Fprintf(w, "%-20s %10d %10d %10s %10d %8d %8d %8d %8d %8d  %s\n", b.Name, b.Keys, b.Versions, humanSize(b.Bytes), b.Read,
			b.Inline, b.Multipart, b.Encrypted, b.Compressed, b.Failed, strings.Join(mv, " "))
		if b.Hidden > 0 {
			fmt.Fprintf(w, "  %d keys are below another key (MinIO serves them but does not list them)\n", b.Hidden)
		}
		for _, e := range b.Errors {
			fmt.Fprintf(w, "  FAILED %s\n", e)
		}
	}
	if len(rep.IAM) > 0 {
		var parts []string
		for k, v := range rep.IAM {
			parts = append(parts, fmt.Sprintf("%s %d", k, v))
		}
		fmt.Fprintf(w, "\nIAM entries kept by MinIO (recreate them on Pinion): %s\n", strings.Join(parts, ", "))
	}
}
