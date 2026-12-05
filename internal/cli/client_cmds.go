// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

func (a *App) remoteTargets(args []string) ([]target, error) {
	if len(args) == 0 {
		return nil, usagef("missing ALIAS/BUCKET argument")
	}
	var ts []target
	for _, arg := range args {
		t, err := a.parseTarget(arg, true)
		if err != nil {
			return nil, err
		}
		ts = append(ts, t)
	}
	return ts, nil
}

func runMB(a *App, args []string) error {
	fl := newFlags()
	ignore := fl.Bool("ignore-existing", "p")
	trash := fl.String("trash", "")
	lock := fl.String("lock", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	var lc client.LockConfig
	if *lock != "" {
		if lc, err = parseLockSpec(*lock); err != nil {
			return usagef("--lock: %v", err)
		}
	}
	ts, err := a.remoteTargets(pos)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Bucket == "" || t.Key != "" {
			return usagef("expected ALIAS/BUCKET, got %q", t)
		}
		var err error
		if *lock != "" {
			err = t.c.MakeBucketWithLock(a.Ctx, t.Bucket)
		} else {
			err = t.c.MakeBucket(a.Ctx, t.Bucket)
		}
		if err != nil && *ignore && client.IsCode(err, "BucketAlreadyOwnedByYou") {
			err = nil
		}
		if err != nil {
			return err
		}
		txt := fmt.Sprintf("Bucket created successfully `%s`.", t)
		if *lock != "" {
			if err := t.c.PutLockConfig(a.Ctx, t.Bucket, lc); err != nil {
				return err
			}
			txt += fmt.Sprintf(" Object Lock: %s.", describeLock(lc))
		}
		days := 0
		if *trash != "" {
			if days, err = parseDays(*trash); err != nil {
				return usagef("--trash: %v", err)
			}
			if err := a.setTrash(t, days); err != nil {
				return err
			}
			txt += fmt.Sprintf(" Trash enabled (%d days).", days)
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String(), "trashDays": days, "lock": describeLock(lc)}, txt)
	}
	return nil
}

// listAll returns every key under prefix.
func listAll(a *App, t target, prefix string) ([]client.Object, error) {
	var objs []client.Object
	err := t.c.List(a.Ctx, t.Bucket, prefix, "", func(p client.ListPage) error {
		objs = append(objs, p.Objects...)
		return nil
	})
	return objs, err
}

func (a *App) removeKeys(t target, keys []string, dryRun bool) error {
	if dryRun {
		for _, k := range keys {
			a.emit(map[string]any{"status": "dry-run", "action": "delete", "key": t.Alias + "/" + t.Bucket + "/" + k},
				fmt.Sprintf("Would remove `%s/%s/%s`.", t.Alias, t.Bucket, k))
		}
		return nil
	}
	failed, err := t.c.DeleteMany(a.Ctx, t.Bucket, keys)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if e, ok := failed[k]; ok {
			a.reportError(fmt.Errorf("remove %s/%s: %w", t.Bucket, k, e))
			continue
		}
		a.emit(map[string]any{"status": "ok", "removed": t.Alias + "/" + t.Bucket + "/" + k},
			fmt.Sprintf("Removed `%s/%s/%s`.", t.Alias, t.Bucket, k))
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d objects could not be removed", len(failed))
	}
	return nil
}

func runRB(a *App, args []string) error {
	fl := newFlags()
	force := fl.Bool("force")
	dryRun := fl.Bool("dry-run")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	ts, err := a.remoteTargets(pos)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Bucket == "" || t.Key != "" {
			return usagef("expected ALIAS/BUCKET, got %q", t)
		}
		if *force {
			objs, err := listAll(a, t, "")
			if err != nil {
				return err
			}
			keys := make([]string, len(objs))
			for i, o := range objs {
				keys[i] = o.Key
			}
			if len(keys) > 0 {
				if err := a.removeKeys(t, keys, *dryRun); err != nil {
					return err
				}
			}
		}
		if *dryRun {
			a.emit(map[string]any{"status": "dry-run", "action": "remove-bucket", "bucket": t.String()}, fmt.Sprintf("Would remove bucket `%s`.", t))
			continue
		}
		if err := t.c.RemoveBucket(a.Ctx, t.Bucket); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String()}, fmt.Sprintf("Removed bucket `%s` successfully.", t))
	}
	return nil
}

func runLS(a *App, args []string) error {
	fl := newFlags()
	recursive := fl.Bool("recursive", "r")
	versions := fl.Bool("versions")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	ts, err := a.remoteTargets(pos)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if *versions {
			if t.Bucket == "" {
				return usagef("--versions needs ALIAS/BUCKET[/PREFIX]")
			}
			if err := a.listVersions(t); err != nil {
				return err
			}
			continue
		}
		if t.Bucket == "" {
			bs, err := t.c.ListBuckets(a.Ctx)
			if err != nil {
				return err
			}
			for _, b := range bs {
				a.emit(map[string]any{"type": "bucket", "name": b.Name, "created": b.CreationDate},
					fmt.Sprintf("[%s] %9s %s/", fmtTime(b.CreationDate), "0B", b.Name))
			}
			continue
		}
		delim := "/"
		if *recursive {
			delim = ""
		}
		prefix := t.Key
		err := t.c.List(a.Ctx, t.Bucket, prefix, delim, func(p client.ListPage) error {
			for _, pr := range p.Prefixes {
				a.emit(map[string]any{"type": "prefix", "key": pr},
					fmt.Sprintf("[%s] %9s %s", strings.Repeat(" ", 23), "PRE", strings.TrimPrefix(pr, dirPrefix(prefix))))
			}
			for _, o := range p.Objects {
				name := o.Key
				if !*recursive {
					name = strings.TrimPrefix(o.Key, dirPrefix(prefix))
				}
				a.emit(map[string]any{"type": "object", "key": o.Key, "size": o.Size, "etag": o.ETag, "lastModified": o.LastModified},
					fmt.Sprintf("[%s] %9s %s", fmtTime(o.LastModified), humanSize(o.Size), name))
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// dirPrefix returns the part of prefix up to and including the last '/'.
func dirPrefix(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return ""
}

func runRM(a *App, args []string) error {
	fl := newFlags()
	recursive := fl.Bool("recursive", "r")
	force := fl.Bool("force")
	dryRun := fl.Bool("dry-run")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	ts, err := a.remoteTargets(pos)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Bucket == "" {
			return usagef("expected ALIAS/BUCKET/KEY, got %q", t)
		}
		if !*recursive {
			if t.Key == "" {
				return usagef("refusing to remove a whole bucket without --recursive --force")
			}
			if err := a.removeKeys(t, []string{t.Key}, *dryRun); err != nil {
				return err
			}
			continue
		}
		if !*force && !*dryRun {
			return usagef("--recursive requires --force (or use --dry-run to preview)")
		}
		objs, err := listAll(a, t, t.Key)
		if err != nil {
			return err
		}
		keys := make([]string, len(objs))
		for i, o := range objs {
			keys[i] = o.Key
		}
		if len(keys) == 0 {
			continue
		}
		if err := a.removeKeys(t, keys, *dryRun); err != nil {
			return err
		}
	}
	return nil
}

func runCat(a *App, args []string) error {
	ts, err := a.remoteTargets(args)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Key == "" {
			return usagef("expected ALIAS/BUCKET/KEY, got %q", t)
		}
		rc, _, err := t.c.Get(a.Ctx, t.Bucket, t.Key)
		if err != nil {
			return err
		}
		_, err = io.Copy(a.Stdout, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func runStat(a *App, args []string) error {
	ts, err := a.remoteTargets(args)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.Key == "" {
			return usagef("expected ALIAS/BUCKET/KEY, got %q", t)
		}
		oi, err := t.c.Stat(a.Ctx, t.Bucket, t.Key)
		if err != nil {
			return err
		}
		txt := fmt.Sprintf("Name      : %s\nDate      : %s\nSize      : %s (%d bytes)\nETag      : %s\nType      : %s",
			t, oi.LastModified.Local().Format("2006-01-02 15:04:05 MST"), humanSize(oi.Size), oi.Size, oi.ETag, oi.ContentType)
		for k, v := range oi.Metadata {
			txt += fmt.Sprintf("\nMetadata  : %s=%s", k, v)
		}
		a.emit(oi, txt)
	}
	return nil
}

// ---------------------------------------------------------------- cp

func runCP(a *App, args []string) error {
	fl := newFlags()
	recursive := fl.Bool("recursive", "r")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("cp needs SOURCE... TARGET")
	}
	dst, err := a.parseTarget(pos[len(pos)-1], false)
	if err != nil {
		return err
	}
	multi := len(pos) > 2 || *recursive
	for _, s := range pos[:len(pos)-1] {
		src, err := a.parseTarget(s, false)
		if err != nil {
			return err
		}
		switch {
		case !src.remote() && !dst.remote():
			return usagef("both %q and %q are local paths; one side must be ALIAS/BUCKET[/KEY]", s, dst)
		case !src.remote():
			err = a.upload(src.Local, dst, *recursive, multi)
		case !dst.remote():
			err = a.download(src, dst.Local, *recursive, multi)
		default:
			err = a.copyRemote(src, dst, *recursive, multi)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// destKey computes the object key for a file named base uploaded to dst.
func destKey(dst target, base string, asDir bool) string {
	if dst.Key == "" {
		return base
	}
	if asDir || strings.HasSuffix(dst.Key, "/") {
		return strings.TrimSuffix(dst.Key, "/") + "/" + base
	}
	return dst.Key
}

func (a *App) reportCopy(src, dst string, size int64, start time.Time) {
	a.emit(map[string]any{"status": "ok", "source": src, "target": dst, "size": size, "durationMs": time.Since(start).Milliseconds()},
		fmt.Sprintf("`%s` -> `%s` (%s)", src, dst, humanSize(size)))
}

func (a *App) uploadFile(p string, dst target, key string) error {
	start := time.Now()
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if _, err := dst.c.Put(a.Ctx, dst.Bucket, key, f, st.Size(), mime.TypeByExtension(filepath.Ext(p))); err != nil {
		return fmt.Errorf("upload %s: %w", p, err)
	}
	a.reportCopy(p, dst.Alias+"/"+dst.Bucket+"/"+key, st.Size(), start)
	return nil
}

func (a *App) upload(local string, dst target, recursive, multi bool) error {
	if dst.Bucket == "" {
		return usagef("target %q must include a bucket", dst)
	}
	st, err := os.Stat(local)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return a.uploadFile(local, dst, destKey(dst, filepath.Base(local), multi))
	}
	if !recursive {
		return usagef("%q is a directory; use --recursive", local)
	}
	base := filepath.Clean(local)
	prefix := dst.Key
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		return a.uploadFile(p, dst, prefix+filepath.ToSlash(rel))
	})
}

func safeLocalPath(root, key string) (string, error) {
	p := filepath.Join(root, filepath.FromSlash(key))
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("object key %q would be written outside %s; skipped", key, root)
	}
	return p, nil
}

func (a *App) downloadObject(src target, key, localPath string) error {
	start := time.Now()
	rc, oi, err := src.c.Get(a.Ctx, src.Bucket, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return err
	}
	tmp := localPath + ".pinion-" + topology.NewID()[:8]
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, rc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && oi.Size >= 0 && n != oi.Size {
		err = fmt.Errorf("download of %s was truncated (%d of %d bytes)", key, n, oi.Size)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(localPath)
	}
	if err := os.Rename(tmp, localPath); err != nil {
		os.Remove(tmp)
		return err
	}
	a.reportCopy(src.Alias+"/"+src.Bucket+"/"+key, localPath, n, start)
	return nil
}

func (a *App) download(src target, local string, recursive, multi bool) error {
	if src.Bucket == "" {
		return usagef("source %q must include a bucket", src)
	}
	isDir := strings.HasSuffix(local, "/") || strings.HasSuffix(local, `\`)
	if st, err := os.Stat(local); err == nil && st.IsDir() {
		isDir = true
	}
	if !recursive {
		if src.Key == "" {
			return usagef("source %q must include an object key (or use --recursive)", src)
		}
		p := local
		if isDir || multi {
			p = filepath.Join(local, path.Base(src.Key))
		}
		return a.downloadObject(src, src.Key, p)
	}
	objs, err := listAll(a, src, src.Key)
	if err != nil {
		return err
	}
	base := dirPrefix(src.Key)
	for _, o := range objs {
		p, err := safeLocalPath(local, strings.TrimPrefix(o.Key, base))
		if err != nil {
			a.reportError(err)
			continue
		}
		if err := a.downloadObject(src, o.Key, p); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) copyOne(src target, key string, dst target, dstKey string) error {
	start := time.Now()
	sameServer := src.Alias == dst.Alias
	if sameServer {
		oi, err := src.c.Stat(a.Ctx, src.Bucket, key)
		if err != nil {
			return err
		}
		if oi.Size <= client.MultipartThreshold {
			if err := dst.c.Copy(a.Ctx, src.Bucket, key, dst.Bucket, dstKey); err != nil {
				return err
			}
			a.reportCopy(src.Alias+"/"+src.Bucket+"/"+key, dst.Alias+"/"+dst.Bucket+"/"+dstKey, oi.Size, start)
			return nil
		}
	}
	rc, oi, err := src.c.Get(a.Ctx, src.Bucket, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	if oi.Size < 0 {
		return errors.New("source size is unknown")
	}
	if _, err := dst.c.Put(a.Ctx, dst.Bucket, dstKey, rc, oi.Size, oi.ContentType); err != nil {
		return err
	}
	a.reportCopy(src.Alias+"/"+src.Bucket+"/"+key, dst.Alias+"/"+dst.Bucket+"/"+dstKey, oi.Size, start)
	return nil
}

func (a *App) copyRemote(src, dst target, recursive, multi bool) error {
	if src.Bucket == "" || dst.Bucket == "" {
		return usagef("both source and target must include a bucket")
	}
	if !recursive {
		if src.Key == "" {
			return usagef("source %q must include an object key (or use --recursive)", src)
		}
		return a.copyOne(src, src.Key, dst, destKey(dst, path.Base(src.Key), multi))
	}
	objs, err := listAll(a, src, src.Key)
	if err != nil {
		return err
	}
	base := dirPrefix(src.Key)
	prefix := dst.Key
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for _, o := range objs {
		if err := a.copyOne(src, o.Key, dst, prefix+strings.TrimPrefix(o.Key, base)); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------- wait / version

func runWait(a *App, args []string) error {
	fl := newFlags()
	timeout := fl.String("timeout", "60s")
	interval := fl.String("interval", "250ms")
	fl.Bool("ready") // accepted for readability: `pinion wait --ready URL`
	caFile := fl.String("ca", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("wait needs exactly one URL or ALIAS")
	}
	to, err := time.ParseDuration(*timeout)
	if err != nil {
		return usagef("invalid --timeout: %v", err)
	}
	iv, err := time.ParseDuration(*interval)
	if err != nil {
		return usagef("invalid --interval: %v", err)
	}
	endpoint := pos[0]
	ca, insecure := *caFile, a.Insecure
	if !strings.Contains(endpoint, "://") {
		al, ok, err := a.lookupAlias(strings.TrimSuffix(endpoint, "/"))
		if err != nil {
			return err
		}
		if !ok {
			return usagef("%q is neither a URL nor a known alias", endpoint)
		}
		endpoint = al.URL
		if ca == "" {
			ca = al.CAFile
		}
		insecure = insecure || al.Insecure
	}
	c, err := client.New(endpoint, "", "", "")
	if err != nil {
		return usagef("%v", err)
	}
	if err := c.SetTLS(ca, insecure); err != nil {
		return err
	}
	start := time.Now()
	deadline := start.Add(to)
	var last error
	for {
		if last = c.Ready(a.Ctx); last == nil {
			a.emit(map[string]any{"status": "ready", "endpoint": endpoint, "waitedMs": time.Since(start).Milliseconds()},
				fmt.Sprintf("%s is ready (waited %s)", endpoint, time.Since(start).Round(time.Millisecond)))
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not become ready within %s: %v", endpoint, to, last)
		}
		select {
		case <-a.Ctx.Done():
			return a.Ctx.Err()
		case <-time.After(iv):
		}
	}
}

func runVersion(a *App, args []string) error {
	if len(args) > 0 {
		return runBucketVersioning(a, args)
	}
	a.emit(map[string]any{"version": version.Version, "commit": version.Commit, "go": runtime.Version(),
		"os": runtime.GOOS, "arch": runtime.GOARCH, "formatVersion": topology.FormatVersion},
		fmt.Sprintf("pinion %s (commit %s, %s, %s/%s, on-disk format v%d)", version.Version, version.Commit,
			runtime.Version(), runtime.GOOS, runtime.GOARCH, topology.FormatVersion))
	return nil
}

// runBucketVersioning implements `pinion version enable|suspend|info ALIAS/BUCKET`
// (same shape as mc).
func runBucketVersioning(a *App, args []string) error {
	if len(args) != 2 {
		return usagef("expected `pinion version enable|suspend|info ALIAS/BUCKET`")
	}
	t, err := a.parseTarget(args[1], true)
	if err != nil {
		return err
	}
	if t.Bucket == "" || t.Key != "" {
		return usagef("expected ALIAS/BUCKET, got %q", t)
	}
	switch args[0] {
	case "enable", "suspend":
		status := "Enabled"
		if args[0] == "suspend" {
			status = "Suspended"
		}
		if err := t.c.SetVersioning(a.Ctx, t.Bucket, status); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String(), "versioning": status}, fmt.Sprintf("Versioning of `%s` is now %s.", t, status))
	case "info":
		st, err := t.c.Versioning(a.Ctx, t.Bucket)
		if err != nil {
			return err
		}
		if st == "" {
			st = "Unversioned"
		}
		a.emit(map[string]any{"bucket": t.String(), "versioning": st}, fmt.Sprintf("`%s` versioning: %s", t, st))
	default:
		return usagef("unknown version subcommand %q (enable, suspend, info)", args[0])
	}
	return nil
}

func (a *App) listVersions(t target) error {
	return t.c.ListVersions(a.Ctx, t.Bucket, t.Key, func(v client.Version) error {
		kind := "PUT"
		if v.DeleteMarker {
			kind = "DEL"
		}
		latest := ""
		if v.IsLatest {
			latest = " (latest)"
		}
		a.emit(map[string]any{"type": "version", "key": v.Key, "versionId": v.VersionID, "isLatest": v.IsLatest,
			"deleteMarker": v.DeleteMarker, "size": v.Size, "etag": v.ETag, "lastModified": v.LastModified},
			fmt.Sprintf("[%s] %9s %s %s %s%s", fmtTime(v.LastModified), humanSize(v.Size), kind, v.VersionID, v.Key, latest))
		return nil
	})
}
