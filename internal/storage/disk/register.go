// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"fmt"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

func init() {
	ext.RegisterBackend("disk", func(set topology.Set, opts ext.BackendOptions) (storage.SetBackend, error) {
		if len(set.Drives) != 1 {
			return nil, fmt.Errorf("the disk backend stores a set on exactly one drive; got %d drives "+
				"(erasure coding across drives is planned for P2)", len(set.Drives))
		}
		return Open(set.Drives[0].Endpoint, set.Drives[0], opts.DeploymentID, Options{Fsync: opts.Fsync, InlineMax: opts.InlineMax, NoMetaLog: opts.NoMetaLog, Pack: opts.Pack})
	})
}
