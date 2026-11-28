// SPDX-License-Identifier: MIT OR Apache-2.0

package kafka

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestRealBroker runs against a real Kafka when PINION_KAFKA_E2E is set to a
// bootstrap address (e.g. docker run -p 9092:9092 apache/kafka).
func TestRealBroker(t *testing.T) {
	addr := os.Getenv("PINION_KAFKA_E2E")
	if addr == "" {
		t.Skip("set PINION_KAFKA_E2E=host:port to test against a real broker")
	}
	p, err := New(Config{Brokers: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	topic := os.Getenv("PINION_KAFKA_E2E_TOPIC")
	if topic == "" {
		topic = "pinion-e2e"
	}
	for i := 0; i < 3; i++ {
		err = p.Send(ctx, topic, Record{Key: []byte("bucket/key"), Value: []byte(`{"n":` + string(rune('0'+i)) + `}`),
			Headers: map[string]string{"source": "pinion"}})
		if err == nil {
			continue
		}
		// The topic is auto-created on first use; give the leader a moment.
		time.Sleep(time.Second)
		if err = p.Send(ctx, topic, Record{Key: []byte("bucket/key"), Value: []byte(`{"n":` + string(rune('0'+i)) + `}`)}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
}
