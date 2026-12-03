// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"os"
	"runtime"
	"sync"
)

// syncDirs makes the entries of directories durable (renames and new files
// in them). Windows cannot sync a directory; its meta log is off.
func syncDirs(dirs ...string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	for _, d := range dirs {
		f, err := os.Open(d)
		if err != nil {
			return err
		}
		err = f.Sync()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// groupSync shares one file system sync among concurrent writers. A writer
// makes its changes (no fsync), then calls Wait: it returns once a sync
// that started after the changes has finished. While one sync runs, the
// writers that arrive meanwhile wait for it and then share the next one,
// so N concurrent writers cost far fewer than N syncs.
type groupSync struct {
	sync func() error

	mu  sync.Mutex
	req uint64 // Wait calls so far (mu)

	syncMu sync.Mutex
	synced uint64 // requests covered by a finished sync (syncMu)
}

func newGroupSync(sync func() error) *groupSync { return &groupSync{sync: sync} }

// Wait returns once the changes the caller made before calling it are on
// disk.
func (g *groupSync) Wait() error {
	g.mu.Lock()
	g.req++
	n := g.req
	g.mu.Unlock()
	g.syncMu.Lock()
	defer g.syncMu.Unlock()
	if g.synced >= n {
		return nil
	}
	// Every request counted so far made its changes before counting.
	g.mu.Lock()
	upto := g.req
	g.mu.Unlock()
	if err := g.sync(); err != nil {
		return err
	}
	g.synced = upto
	return nil
}
