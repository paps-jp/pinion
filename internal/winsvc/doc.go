// SPDX-License-Identifier: MIT OR Apache-2.0

// Package winsvc runs Pinion as a Windows service: it registers, starts,
// stops and removes services through the service control manager, and
// answers the manager while the server runs. It calls advapi32 directly
// (standard library only). On other systems the package is empty.
package winsvc
