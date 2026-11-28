// SPDX-License-Identifier: MIT OR Apache-2.0

package pinion_test

import (
	"context"
	"fmt"
	"log"

	"github.com/testcontainers/testcontainers-go"

	pinion "github.com/paps-jp/pinion/testcontainers/go"
)

// Start Pinion with a bucket and point an S3 client at it.
func ExampleRun() {
	ctx := context.Background()
	ctr, err := pinion.Run(ctx, pinion.DefaultImage, pinion.WithBuckets("artifacts"))
	defer func() {
		if err := testcontainers.TerminateContainer(ctr); err != nil {
			log.Printf("terminate: %v", err)
		}
	}()
	if err != nil {
		log.Printf("run: %v", err)
		return
	}
	endpoint, err := ctr.S3URL(ctx)
	if err != nil {
		log.Printf("endpoint: %v", err)
		return
	}
	// e.g. AWS_ENDPOINT_URL=endpoint, or minio.New(ctr.ConnectionString(ctx), ...)
	fmt.Println(endpoint != "", ctr.Username)
}
