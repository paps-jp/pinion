// SPDX-License-Identifier: MIT OR Apache-2.0

package mqtt

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRealBroker runs against a real MQTT broker when PINION_MQTT_E2E is set
// to host:port, e.g. docker run -p 1883:1883 eclipse-mosquitto:2 mosquitto -c
// /mosquitto-no-auth.conf. PINION_MQTT_E2E_USER and PINION_MQTT_E2E_PASSWORD
// set credentials. A subscriber checks that every message arrives.
func TestRealBroker(t *testing.T) {
	addr := os.Getenv("PINION_MQTT_E2E")
	if addr == "" {
		t.Skip("set PINION_MQTT_E2E=host:port to test against a real broker")
	}
	user, pass := os.Getenv("PINION_MQTT_E2E_USER"), os.Getenv("PINION_MQTT_E2E_PASSWORD")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var b [6]byte
	rand.Read(b[:])
	topic := "pinion/e2e/" + hex.EncodeToString(b[:])
	got := subscribe(t, addr, user, pass, topic)

	big := bytes.Repeat([]byte("0123456789abcdef"), 20000/16+1) // over 16 KiB
	for _, qos := range []byte{0, 1} {
		p, err := New(Config{Broker: "tcp://" + addr, Username: user, Password: pass, QoS: qos})
		if err != nil {
			t.Fatal(err)
		}
		for _, payload := range [][]byte{[]byte(`{"EventName":"s3:ObjectCreated:Put"}`), big} {
			if err := p.Publish(ctx, topic, payload); err != nil {
				t.Fatalf("QoS %d: %v", qos, err)
			}
			select {
			case m := <-got:
				if !bytes.Equal(m, payload) {
					t.Fatalf("QoS %d: received %d bytes, sent %d", qos, len(m), len(payload))
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("QoS %d: the subscriber received nothing", qos)
			}
		}
		p.Close()
	}

	if user == "" {
		return
	}
	p, _ := New(Config{Broker: "tcp://" + addr, Username: user, Password: pass + "-wrong"})
	if err := p.Publish(ctx, topic, nil); err == nil || !strings.Contains(err.Error(), "refused the connection") {
		t.Fatalf("wrong password: %v", err)
	}
}

// subscribe connects a raw MQTT subscriber at QoS 1 and returns the payloads
// it receives.
func subscribe(t *testing.T, addr, user, pass, topic string) <-chan []byte {
	sp, err := New(Config{Broker: addr, Username: user, Password: pass, ClientID: "pinion-e2e-sub"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(c)
	c.Write(sp.connectPacket())
	if h, body, err := readPacket(r, 16); err != nil || h != pktConnack || body[1] != 0 {
		t.Fatalf("subscriber CONNACK %#x % x %v", h, body, err)
	}
	v := binary.BigEndian.AppendUint16(nil, 1)
	v = appendString(v, topic)
	v = append(v, 1)
	c.Write(append(appendLength([]byte{0x82}, len(v)), v...)) // SUBSCRIBE
	if h, body, err := readPacket(r, 16); err != nil || h != 0x90 || len(body) != 3 || body[2] == 0x80 {
		t.Fatalf("SUBACK %#x % x %v", h, body, err)
	}
	c.SetDeadline(time.Time{})
	got := make(chan []byte, 10)
	go func() {
		for {
			h, body, err := readPacket(r, 1<<20)
			if err != nil {
				return
			}
			if h>>4 != 3 {
				continue
			}
			qos := (h >> 1) & 3
			n := int(binary.BigEndian.Uint16(body))
			body = body[2+n:]
			if qos > 0 {
				c.Write([]byte{pktPuback, 2, body[0], body[1]})
				body = body[2:]
			}
			got <- body
		}
	}()
	return got
}
