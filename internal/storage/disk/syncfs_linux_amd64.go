// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

// The syscall package has no SYS_SYNCFS on amd64.
const sysSyncfs = 306
