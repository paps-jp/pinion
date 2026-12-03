// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/server"
)

// BenchmarkReplicationDrain measures how fast a backlog of queued versions
// is replicated to a destination that answers at once: the cost is the
// replicator's own (queue, connections, status updates). Run it with
// -benchtime 1x; the result is in versions/s.
func BenchmarkReplicationDrain(b *testing.B) {
	for _, bc := range []struct{ workers, backlog int }{{4, 4000}, {16, 4000}, {4, 16000}, {16, 16000}} {
		b.Run(fmt.Sprintf("workers=%d/backlog=%d", bc.workers, bc.backlog), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				ctx, cancel := context.WithCancel(context.Background())
				d := &slowDest{gate: make(chan struct{})}
				c, _, adm, _ := replPairTB(b, ctx, d, server.Config{ReplicationWorkers: bc.workers})
				var wg sync.WaitGroup
				for w := 0; w < 16; w++ {
					wg.Add(1)
					go func(w int) {
						defer wg.Done()
						for k := w; k < bc.backlog; k += 16 {
							if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String(fmt.Sprintf("face/%07d.jpg", k)),
								Body: strings.NewReader("a small object")}); err != nil {
								b.Error(err)
								return
							}
						}
					}(w)
				}
				wg.Wait()
				b.StartTimer()
				start := time.Now()
				close(d.gate)
				var out replStatus
				for {
					if err := adm.Admin(ctx, "GET", "/replication/status", nil, nil, &out); err != nil {
						b.Fatal(err)
					}
					if out.Targets[0].Queued == 0 && out.Targets[0].Completed >= int64(bc.backlog) {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				b.ReportMetric(float64(bc.backlog)/time.Since(start).Seconds(), "versions/s")
				b.ReportMetric(out.Targets[0].AvgOpenMs, "open-ms")
				b.ReportMetric(out.Targets[0].AvgSendMs, "send-ms")
				b.ReportMetric(out.Targets[0].AvgMarkMs, "mark-ms")
				b.StopTimer()
				cancel()
			}
		})
	}
}
