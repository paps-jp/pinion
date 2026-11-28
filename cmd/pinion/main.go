// SPDX-License-Identifier: MIT OR Apache-2.0

// Command pinion is an S3 compatible object storage server and client.
package main

import (
	"os"

	"github.com/paps-jp/pinion/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], cli.Env{Stdout: os.Stdout, Stderr: os.Stderr, Stdin: os.Stdin}))
}
