// SPDX-License-Identifier: MIT OR Apache-2.0

package kafka

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

// TestSCRAMVector checks the SCRAM-SHA-256 example of RFC 7677 section 3.
func TestSCRAMVector(t *testing.T) {
	old := scramNonce
	scramNonce = func() string { return "rOprNGfwEbeRWgbNEkqO" }
	defer func() { scramNonce = old }()
	step := 0
	err := scram(sha256.New, "user", "pencil", func(b []byte) ([]byte, error) {
		step++
		switch step {
		case 1:
			if string(b) != "n,,n=user,r=rOprNGfwEbeRWgbNEkqO" {
				t.Fatalf("client-first %q", b)
			}
			return []byte("r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096"), nil
		default:
			want := "c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,p=dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ="
			if string(b) != want {
				t.Fatalf("client-final %q", b)
			}
			return []byte("v=6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4="), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

// mockBroker answers Metadata v4 and Produce v7 and records batches.
func mockBroker(t *testing.T) (addr string, batches chan []byte) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	batches = make(chan []byte, 10)
	host, portS, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portS)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					var size [4]byte
					if _, err := io.ReadFull(r, size[:]); err != nil {
						return
					}
					msg := make([]byte, binary.BigEndian.Uint32(size[:]))
					if _, err := io.ReadFull(r, msg); err != nil {
						return
					}
					d := &dec{b: msg}
					api, ver, corr := d.i16(), d.i16(), d.i32()
					d.str() // client id
					var e enc
					e.i32(corr)
					switch {
					case api == apiMetadata && ver == 4:
						e.i32(0)
						e.i32(1)
						e.i32(7)
						e.str(host)
						e.i32(int32(port))
						e.nullStr()
						e.str("cluster")
						e.i32(7)
						e.i32(1)
						e.i16(0)
						e.str("events")
						e.i8(0)
						e.i32(2) // two partitions, both led by node 7
						for p := int32(0); p < 2; p++ {
							e.i16(0)
							e.i32(p)
							e.i32(7)
							e.i32(1)
							e.i32(7)
							e.i32(1)
							e.i32(7)
						}
					case api == apiProduce && ver == 7:
						d.str() // transactional id
						d.i16() // acks
						d.i32() // timeout
						d.arr() // topics
						topic := d.str()
						d.arr()
						part := d.i32()
						batches <- d.bytes()
						e.i32(1)
						e.str(topic)
						e.i32(1)
						e.i32(part)
						e.i16(0)
						e.i64(42)
						e.i64(-1)
						e.i64(0)
						e.i32(0)
					default:
						t.Errorf("unexpected api %d v%d", api, ver)
						return
					}
					frame := binary.BigEndian.AppendUint32(nil, uint32(len(e.b)))
					c.Write(append(frame, e.b...))
				}
			}(c)
		}
	}()
	return ln.Addr().String(), batches
}

func TestProduceRecordBatch(t *testing.T) {
	addr, batches := mockBroker(t)
	p, _ := New(Config{Brokers: []string{addr}})
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Send(ctx, "events", Record{Key: []byte("b/k"), Value: []byte("hello"), Headers: map[string]string{"h": "v"}},
		Record{Key: []byte("b/k"), Value: []byte("world")}); err != nil {
		t.Fatal(err)
	}
	b := <-batches
	d := &dec{b: b}
	if d.i64() != 0 {
		t.Fatal("base offset")
	}
	length := d.i32()
	if int(length) != len(b)-12 {
		t.Fatalf("batch length %d, %d bytes follow", length, len(b)-12)
	}
	d.i32() // leader epoch
	if d.i8() != 2 {
		t.Fatal("magic")
	}
	crc := uint32(d.i32())
	if crc != crc32.Checksum(d.b, crc32.MakeTable(crc32.Castagnoli)) {
		t.Fatal("CRC-32C mismatch")
	}
	d.i16()
	if d.i32() != 1 { // last offset delta
		t.Fatal("last offset delta")
	}
	d.i64()
	d.i64()
	d.i64()
	d.i16()
	d.i32()
	if d.i32() != 2 {
		t.Fatal("record count")
	}
	if Partition([]byte("b/k"), 2) != Partition([]byte("b/k"), 2) {
		t.Fatal("partitioning is not deterministic")
	}
}
