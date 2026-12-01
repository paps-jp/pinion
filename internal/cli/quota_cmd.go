// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/paps-jp/pinion/internal/search"
)

const quotaUsage = "quota set ALIAS/BUCKET --size SIZE | quota info|clear ALIAS/BUCKET"

type quotaJSON struct {
	Bucket  string `json:"bucket"`
	Size    int64  `json:"size"`
	Used    int64  `json:"used"`
	Objects int64  `json:"objects"`
}

// runQuota sets, shows and removes the hard quota of a bucket: writes that
// would take the bucket above it are refused with BucketQuotaExceeded.
func runQuota(a *App, args []string) error {
	fl := newFlags()
	size := fl.String("size", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("expected `pinion %s`", quotaUsage)
	}
	t, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	if t.Bucket == "" || t.Key != "" {
		return usagef("expected ALIAS/BUCKET, got %q", t)
	}
	path := "/buckets/" + url.PathEscape(t.Bucket) + "/quota"
	var q quotaJSON
	switch pos[0] {
	case "set":
		if *size == "" {
			return usagef("--size is required (for example --size 500GiB)")
		}
		n, err := search.ParseSize(*size)
		if err != nil || n < 1 {
			return usagef("--size: %q is not a size above 0 (for example 500GiB or 2TB)", *size)
		}
		if err := t.c.Admin(a.Ctx, http.MethodPut, path, nil, map[string]int64{"size": int64(n)}, &q); err != nil {
			return err
		}
	case "info":
		if err := t.c.Admin(a.Ctx, http.MethodGet, path, nil, nil, &q); err != nil {
			return err
		}
	case "clear", "rm":
		if err := t.c.Admin(a.Ctx, http.MethodDelete, path, nil, nil, &q); err != nil {
			return err
		}
	default:
		return usagef("unknown quota subcommand %q", pos[0])
	}
	text := fmt.Sprintf("`%s`: no quota (%s in %d objects)", t, search.FormatSize(q.Used), q.Objects)
	if q.Size > 0 {
		text = fmt.Sprintf("`%s`: quota %s, %s used (%.1f%%) in %d objects", t, search.FormatSize(q.Size),
			search.FormatSize(q.Used), 100*float64(q.Used)/float64(q.Size), q.Objects)
	}
	a.emit(q, text)
	return nil
}
