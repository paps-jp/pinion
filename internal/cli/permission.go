// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// explainPermission adds the likely cause and the fix to a startup error
// caused by a file the server may not open. The usual case is data written
// by a server that ran as root (a binary started by root, or a container
// started with --user 0) and then served by the official image, which runs
// as the non-root user 65532.
func explainPermission(err error) error {
	var pe *fs.PathError
	if !errors.Is(err, fs.ErrPermission) || !errors.As(err, &pe) {
		return err
	}
	uid := os.Getuid()
	if uid < 0 { // Windows: no user IDs
		return fmt.Errorf("%w\n\nPinion may not open %s. Give the user that runs the server access to the data directory.", err, pe.Path)
	}
	owner := ""
	if o, ok := fileOwner(pe.Path); ok {
		owner = fmt.Sprintf(", which belongs to user %d", o)
	}
	return fmt.Errorf("%w\n\nPinion runs as user %d and may not open %s%s.\n"+
		"Data written by a server that ran as another user (often root, user 0) cannot be opened by the official image, which runs as user 65532. Either:\n"+
		"  - run the server as the owner of the data, for example docker run --user 0:0 ..., or\n"+
		"  - give the data to the server's user, for example chown -R %d:%d DATA_DIRECTORY (with the server stopped).",
		err, uid, pe.Path, owner, uid, os.Getgid())
}
