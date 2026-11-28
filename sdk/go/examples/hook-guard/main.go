// SPDX-License-Identifier: MIT OR Apache-2.0

// Command hook-guard is a hook/v1 plugin: it denies blocked file
// extensions and objects above a size limit (both from the manifest's
// config).
package main

import (
	"path"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/sdk/go/plugin"
)

func init() {
	plugin.SetInfo("hook-guard", "1.0.0")
	plugin.HandleWrite(func(r *plugin.WriteRequest) *plugin.WriteResponse {
		ext := strings.ToLower(path.Ext(r.Key))
		for _, blocked := range strings.Split(r.Config["blocked_extensions"], ",") {
			if b := strings.TrimSpace(strings.ToLower(blocked)); b != "" && ext == b {
				return plugin.Deny(ext + " files are not allowed in " + r.Bucket)
			}
		}
		if max, err := strconv.ParseInt(r.Config["max_size"], 10, 64); err == nil && r.Size > max {
			return plugin.Deny("objects larger than " + r.Config["max_size"] + " bytes are not allowed")
		}
		return plugin.Allow()
	})
}

func main() { plugin.Main() }
