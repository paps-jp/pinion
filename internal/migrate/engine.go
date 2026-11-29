// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// EventResumed reports a shard that continues an interrupted run (Reason
// holds the key it continues after).
const EventResumed = "resumed"

// shard is a part of a bucket that is compared and copied as one stream: a
// top-level prefix, the objects directly in the bucket (delimiter "/"), or
// the whole bucket.
type shard struct {
	id     string // checkpoint key
	prefix string
	delim  string
}

// shards splits a bucket by its top-level prefixes when o.Parallel > 1.
func shards(ctx context.Context, src, dst *client.Client, bucket string, o RunOptions) ([]shard, error) {
	if o.Parallel <= 1 {
		return []shard{{id: "*"}}, nil
	}
	set := map[string]bool{}
	collect := func(c *client.Client) error {
		return c.List(ctx, bucket, "", "/", func(pg client.ListPage) error {
			for _, p := range pg.Prefixes {
				set[p] = true
			}
			return nil
		})
	}
	if err := collect(src); err != nil {
		return nil, fmt.Errorf("list source prefixes: %w", err)
	}
	if o.Remove { // prefixes that exist only on the target are compared too
		if err := collect(dst); err != nil && !client.IsCode(err, "NoSuchBucket") {
			return nil, fmt.Errorf("list target prefixes: %w", err)
		}
	}
	out := []shard{{id: "/", delim: "/"}}
	for p := range set {
		out = append(out, shard{id: p, prefix: p})
	}
	return out, nil
}

// runBucket migrates one bucket: its shards in parallel, then its settings.
func runBucket(ctx context.Context, src, dst *client.Client, bucket string, o RunOptions, cp *checkpoint, report func(Event)) error {
	lock, err := makeTargetBucket(ctx, src, dst, bucket, o.DryRun)
	if err != nil {
		return err
	}
	o.targetLock = lock
	if o.Versions == "all" && !o.DryRun {
		// An unversioned source bucket has one (null) version per key: it
		// is replayed without turning versioning on for the target.
		status, err := src.Versioning(ctx, bucket)
		if err != nil {
			return fmt.Errorf("read source versioning: %w", err)
		}
		if status != "" {
			if err := dst.SetVersioning(ctx, bucket, "Enabled"); err != nil {
				return fmt.Errorf("enable versioning on target: %w", err)
			}
		}
	}
	report(Event{Type: EventBucket, Bucket: bucket})
	defer finishBucket(ctx, src, dst, bucket, o, report)
	if cp.bucketDone(bucket) {
		report(Event{Type: EventResumed, Bucket: bucket, Reason: "bucket already migrated by the interrupted run"})
		return nil
	}
	list, err := shards(ctx, src, dst, bucket, o)
	if err != nil {
		return err
	}
	work := make(chan shard)
	var mu sync.Mutex
	var firstErr error
	allDone := true
	var wg sync.WaitGroup
	for i := 0; i < max(o.Parallel, 1); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for sh := range work {
				done, err := runShard(ctx, src, dst, bucket, sh, o, cp, report)
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", shardName(sh), err)
				}
				allDone = allDone && done && err == nil
				mu.Unlock()
			}
		}()
	}
	for _, sh := range list {
		if cp.shard(bucket, sh.id).Done {
			continue
		}
		select {
		case work <- sh:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if allDone && !o.DryRun {
		return cp.finishBucket(bucket)
	}
	return nil
}

func shardName(sh shard) string {
	switch {
	case sh.delim != "":
		return "objects at the top level"
	case sh.prefix == "":
		return "bucket"
	}
	return "prefix " + sh.prefix
}

// runShard compares one shard of the source with the target and copies what
// is missing or out of date. It reports whether the shard finished without
// failures.
func runShard(ctx context.Context, src, dst *client.Client, bucket string, sh shard, o RunOptions, cp *checkpoint, report func(Event)) (bool, error) {
	st := cp.shard(bucket, sh.id)
	if st.After != "" {
		report(Event{Type: EventResumed, Bucket: bucket, Key: sh.prefix, Reason: "after " + st.After})
	}
	if o.DryRun {
		cp = nil
	}
	if o.Versions == "all" {
		return runShardVersions(ctx, src, dst, bucket, sh, st.After, o, cp, report)
	}
	s := listObjects(ctx, src, bucket, sh.prefix, sh.delim, st.After)
	defer s.close()
	t := listObjects(ctx, dst, bucket, sh.prefix, sh.delim, st.After)
	defer t.close()
	wm := newWatermark(st.After)

	type job struct {
		obj client.Object
		seq int64
	}
	work := make(chan job, o.Workers*4)
	var wg sync.WaitGroup
	for i := 0; i < o.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				var ev Event
				for attempt := 0; attempt <= o.Retries; attempt++ {
					ev = copyVersion(ctx, src, dst, bucket, j.obj, "", o.targetLock)
					if ev.Type != EventFailed || ctx.Err() != nil {
						break
					}
					time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
				}
				if ev.Type == EventFailed && ctx.Err() != nil {
					wm.complete(j.seq, false) // interrupted, not failed: copied again on resume
					continue
				}
				report(ev)
				wm.complete(j.seq, ev.Type != EventFailed)
			}
		}()
	}

	// Keys that exist only on the target (sync --remove) are deleted in
	// batches, before any checkpoint that would skip past them.
	var dels []string
	var delErr error
	flush := func() {
		if len(dels) == 0 || delErr != nil {
			return
		}
		if o.DryRun {
			for _, k := range dels {
				report(Event{Type: EventPlanned, Bucket: bucket, Key: k, Reason: "remove"})
			}
			dels = dels[:0]
			return
		}
		failed, err := dst.DeleteMany(ctx, bucket, dels)
		if err != nil {
			delErr = fmt.Errorf("remove extra objects: %w", err)
			return
		}
		for _, k := range dels {
			if e, ok := failed[k]; ok {
				report(Event{Type: EventFailed, Bucket: bucket, Key: k, Error: "remove: " + e.Error()})
				continue
			}
			report(Event{Type: EventRemoved, Bucket: bucket, Key: k})
		}
		dels = dels[:0]
	}
	extra := func(key string) {
		if !o.Remove {
			return
		}
		dels = append(dels, key)
		if len(dels) >= 1000 {
			flush()
		}
	}
	save := func() {
		if !cp.due() {
			return
		}
		flush()
		if mark, _ := wm.get(); mark != "" && delErr == nil {
			cp.update(bucket, sh.id, shardState{After: mark}, false)
		}
	}

	var err error
loop:
	for s.ok {
		obj := s.cur
		for t.ok && t.cur.Key < obj.Key {
			extra(t.cur.Key)
			t.next()
		}
		if t.ok && t.cur.Key == obj.Key {
			te := t.cur
			t.next()
			mod, _ := time.Parse(time.RFC3339, te.LastModified)
			if upToDate(obj, targetEntry{te.Size, te.ETag, mod}) {
				seq := wm.add(obj.Key)
				report(Event{Type: EventSkipped, Bucket: bucket, Key: obj.Key, Size: obj.Size, Reason: "up to date"})
				wm.complete(seq, true)
				s.next()
				save()
				continue
			}
		}
		seq := wm.add(obj.Key)
		if o.DryRun {
			report(Event{Type: EventPlanned, Bucket: bucket, Key: obj.Key, Size: obj.Size, Reason: "copy"})
			wm.complete(seq, true)
		} else {
			select {
			case work <- job{obj, seq}:
			case <-ctx.Done():
				err = ctx.Err()
				break loop
			}
		}
		s.next()
		save()
	}
	if err == nil && s.err != nil {
		err = fmt.Errorf("list source: %w", s.err)
	}
	if err == nil {
		for t.ok {
			extra(t.cur.Key)
			t.next()
		}
		if t.err != nil && !(o.DryRun && client.IsCode(t.err, "NoSuchBucket")) {
			err = fmt.Errorf("list target: %w", t.err)
		}
	}
	close(work)
	wg.Wait()
	if err == nil {
		flush()
		err = delErr
	}
	mark, stuck := wm.get()
	if err == nil && !stuck {
		return true, cp.update(bucket, sh.id, shardState{Done: true}, true)
	}
	if mark != "" && delErr == nil {
		cp.update(bucket, sh.id, shardState{After: mark}, true)
	}
	return false, err
}

// runShardVersions replays the version history of every key of a shard,
// oldest first, comparing it with the target's history key by key.
func runShardVersions(ctx context.Context, src, dst *client.Client, bucket string, sh shard, after string, o RunOptions, cp *checkpoint, report func(Event)) (bool, error) {
	s := listGroups(ctx, src, bucket, sh.prefix, sh.delim, after)
	defer s.close()
	t := listGroups(ctx, dst, bucket, sh.prefix, sh.delim, after)
	defer t.close()
	wm := newWatermark(after)
	type job struct {
		g, target versionGroup
		seq       int64
	}
	work := make(chan job, o.Workers*4)
	var wg sync.WaitGroup
	for i := 0; i < o.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				ok := replayKey(ctx, src, dst, bucket, j.g.key, j.g.vs, j.target.vs, o, report)
				wm.complete(j.seq, ok)
			}
		}()
	}
	var err error
loop:
	for s.ok {
		g := s.cur
		for t.ok && t.cur.key < g.key {
			t.next()
		}
		var tg versionGroup
		if t.ok && t.cur.key == g.key {
			tg = t.cur
			t.next()
		}
		select {
		case work <- job{g, tg, wm.add(g.key)}:
		case <-ctx.Done():
			err = ctx.Err()
			break loop
		}
		s.next()
		if cp.due() {
			if mark, _ := wm.get(); mark != "" {
				cp.update(bucket, sh.id, shardState{After: mark}, false)
			}
		}
	}
	if err == nil && s.err != nil {
		err = fmt.Errorf("list source versions: %w", s.err)
	}
	if err == nil {
		for t.ok {
			t.next()
		}
		if t.err != nil && !(o.DryRun && client.IsCode(t.err, "NoSuchBucket")) {
			err = fmt.Errorf("list target versions: %w", t.err)
		}
	}
	close(work)
	wg.Wait()
	mark, stuck := wm.get()
	if err == nil && !stuck {
		return true, cp.update(bucket, sh.id, shardState{Done: true}, true)
	}
	if mark != "" {
		cp.update(bucket, sh.id, shardState{After: mark}, true)
	}
	return false, err
}

// checkpointMode identifies the kind of run a checkpoint belongs to.
func checkpointMode(o RunOptions) string {
	var b strings.Builder
	b.WriteString("versions=" + o.Versions)
	if o.Remove {
		b.WriteString(",remove")
	}
	if o.Parallel > 1 {
		b.WriteString(",by-prefix")
	}
	if len(o.Buckets) > 0 {
		b.WriteString(",buckets=" + strings.Join(o.Buckets, ","))
	}
	return b.String()
}
