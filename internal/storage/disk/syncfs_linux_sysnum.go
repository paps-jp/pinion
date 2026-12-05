// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build linux && !amd64 && !386

package disk

import "syscall"

const sysSyncfs = syscall.SYS_SYNCFS
