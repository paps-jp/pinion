// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"os/exec"
	"runtime"
	"sync"
	"syscall"
)

// On Linux a plugin process gets SIGKILL when the server dies
// (PR_SET_PDEATHSIG). The signal follows the thread that started the
// child, not the process, so plugins are started from one thread that is
// locked for the life of the process.

var (
	starterOnce sync.Once
	starts      chan func()
)

// startProcess starts a plugin process that ends with this one.
func startProcess(cmd *exec.Cmd) error {
	starterOnce.Do(func() {
		starts = make(chan func())
		go func() {
			runtime.LockOSThread() // never unlocked: the thread lives as long as the process
			for f := range starts {
				f()
			}
		}()
	})
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	done := make(chan error, 1)
	starts <- func() { done <- cmd.Start() }
	return <-done
}
