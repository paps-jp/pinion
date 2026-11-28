// SPDX-License-Identifier: MIT OR Apache-2.0

// Package kafka is a minimal Apache Kafka producer written from the Kafka
// protocol guide (standard library only). It sends records with acks=all to
// the partition leader, supports TLS and SASL (PLAIN, SCRAM-SHA-256,
// SCRAM-SHA-512) and uses request versions that every Kafka 2.1+ broker,
// including Kafka 4, accepts: ApiVersions v0, Metadata v4, Produce v7 with
// RecordBatch v2.
package kafka

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

// API keys.
const (
	apiProduce          = 0
	apiMetadata         = 3
	apiSaslHandshake    = 17
	apiApiVersions      = 18
	apiSaslAuthenticate = 36
)

// Config configures a Producer.
type Config struct {
	Brokers []string // host:port
	TLS     *tls.Config
	// SASL mechanism: "", PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512.
	Mechanism string
	Username  string
	Password  string
	ClientID  string
	Timeout   time.Duration
}

// Producer sends records to topics.
type Producer struct {
	cfg   Config
	mu    sync.Mutex
	conns map[int32]*conn // by broker node ID
	boot  *conn
	meta  map[string]*topicMeta
	nodes map[int32]string
	corr  int32
}

type topicMeta struct {
	partitions []int32
	leaders    map[int32]int32
	fetched    time.Time
}

// Error is a Kafka error code.
type Error struct {
	Code int16
	Op   string
}

func (e *Error) Error() string {
	return fmt.Sprintf("kafka %s: error code %d (%s)", e.Op, e.Code, errorName(e.Code))
}

func errorName(c int16) string {
	switch c {
	case 3:
		return "UNKNOWN_TOPIC_OR_PARTITION"
	case 6:
		return "NOT_LEADER_OR_FOLLOWER"
	case 7:
		return "REQUEST_TIMED_OUT"
	case 19:
		return "NOT_ENOUGH_REPLICAS"
	case 20:
		return "NOT_ENOUGH_REPLICAS_AFTER_APPEND"
	case 29:
		return "TOPIC_AUTHORIZATION_FAILED"
	case 33:
		return "UNSUPPORTED_SASL_MECHANISM"
	case 34:
		return "ILLEGAL_SASL_STATE"
	case 35:
		return "UNSUPPORTED_VERSION"
	case 58:
		return "SASL_AUTHENTICATION_FAILED"
	}
	return "see the Kafka protocol guide"
}

// New returns a producer; connections are opened lazily.
func New(cfg Config) (*Producer, error) {
	if len(cfg.Brokers) == 0 {
		return nil, errors.New("kafka: no brokers configured")
	}
	if cfg.ClientID == "" {
		cfg.ClientID = "pinion"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	switch cfg.Mechanism {
	case "", "PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512":
	default:
		return nil, fmt.Errorf("kafka: unsupported SASL mechanism %q", cfg.Mechanism)
	}
	return &Producer{cfg: cfg, conns: map[int32]*conn{}, meta: map[string]*topicMeta{}, nodes: map[int32]string{}}, nil
}

// Close closes all connections.
func (p *Producer) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.close()
	}
	if p.boot != nil {
		p.boot.close()
	}
	p.conns, p.boot = map[int32]*conn{}, nil
	return nil
}

// ---------------------------------------------------------------- encoding

type enc struct{ b []byte }

func (e *enc) i8(v int8)   { e.b = append(e.b, byte(v)) }
func (e *enc) i16(v int16) { e.b = binary.BigEndian.AppendUint16(e.b, uint16(v)) }
func (e *enc) i32(v int32) { e.b = binary.BigEndian.AppendUint32(e.b, uint32(v)) }
func (e *enc) i64(v int64) { e.b = binary.BigEndian.AppendUint64(e.b, uint64(v)) }
func (e *enc) str(s string) {
	e.i16(int16(len(s)))
	e.b = append(e.b, s...)
}
func (e *enc) nullStr() { e.i16(-1) }
func (e *enc) bytes(b []byte) {
	e.i32(int32(len(b)))
	e.b = append(e.b, b...)
}
func (e *enc) varint(v int64) { e.b = binary.AppendVarint(e.b, v) }

type dec struct {
	b   []byte
	err error
}

func (d *dec) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || len(d.b) < n {
		d.err = io.ErrUnexpectedEOF
		return nil
	}
	v := d.b[:n]
	d.b = d.b[n:]
	return v
}
func (d *dec) i8() int8 {
	if b := d.take(1); b != nil {
		return int8(b[0])
	}
	return 0
}
func (d *dec) i16() int16 {
	if b := d.take(2); b != nil {
		return int16(binary.BigEndian.Uint16(b))
	}
	return 0
}
func (d *dec) i32() int32 {
	if b := d.take(4); b != nil {
		return int32(binary.BigEndian.Uint32(b))
	}
	return 0
}
func (d *dec) i64() int64 {
	if b := d.take(8); b != nil {
		return int64(binary.BigEndian.Uint64(b))
	}
	return 0
}
func (d *dec) str() string {
	n := d.i16()
	if n < 0 {
		return ""
	}
	return string(d.take(int(n)))
}
func (d *dec) bytes() []byte {
	n := d.i32()
	if n < 0 {
		return nil
	}
	return d.take(int(n))
}
func (d *dec) arr() int {
	n := d.i32()
	if n < 0 {
		return 0
	}
	return int(n)
}

// ---------------------------------------------------------------- connection

type conn struct {
	c  net.Conn
	r  *bufio.Reader
	mu sync.Mutex
}

func (c *conn) close() { c.c.Close() }

func (p *Producer) nextCorr() int32 {
	p.corr++
	return p.corr
}

// roundTrip sends one request and returns the response body.
func (p *Producer) roundTrip(ctx context.Context, c *conn, api, version int16, body []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p.mu.Lock()
	corr := p.nextCorr()
	p.mu.Unlock()
	var h enc
	h.i16(api)
	h.i16(version)
	h.i32(corr)
	h.str(p.cfg.ClientID)
	msg := append(h.b, body...)
	frame := binary.BigEndian.AppendUint32(nil, uint32(len(msg)))
	frame = append(frame, msg...)
	deadline := time.Now().Add(p.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	c.c.SetDeadline(deadline)
	if _, err := c.c.Write(frame); err != nil {
		return nil, err
	}
	var size [4]byte
	if _, err := io.ReadFull(c.r, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > 64<<20 {
		return nil, fmt.Errorf("kafka: response of %d bytes is too large", n)
	}
	resp := make([]byte, n)
	if _, err := io.ReadFull(c.r, resp); err != nil {
		return nil, err
	}
	if len(resp) < 4 || int32(binary.BigEndian.Uint32(resp)) != corr {
		return nil, errors.New("kafka: correlation id mismatch")
	}
	return resp[4:], nil
}

func (p *Producer) dial(ctx context.Context, addr string) (*conn, error) {
	d := &net.Dialer{Timeout: p.cfg.Timeout}
	var nc net.Conn
	var err error
	if p.cfg.TLS != nil {
		cfg := p.cfg.TLS.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName, _, _ = net.SplitHostPort(addr)
		}
		nc, err = (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", addr)
	} else {
		nc, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	c := &conn{c: nc, r: bufio.NewReader(nc)}
	if p.cfg.Mechanism != "" {
		if err := p.authenticate(ctx, c); err != nil {
			nc.Close()
			return nil, err
		}
	}
	return c, nil
}

// ---------------------------------------------------------------- metadata

func (p *Producer) bootstrap(ctx context.Context) (*conn, error) {
	p.mu.Lock()
	c := p.boot
	p.mu.Unlock()
	if c != nil {
		return c, nil
	}
	var last error
	for _, b := range p.cfg.Brokers {
		c, err := p.dial(ctx, b)
		if err != nil {
			last = err
			continue
		}
		p.mu.Lock()
		p.boot = c
		p.mu.Unlock()
		return c, nil
	}
	return nil, fmt.Errorf("kafka: no broker reachable: %w", last)
}

func (p *Producer) metadata(ctx context.Context, topic string, refresh bool) (*topicMeta, error) {
	p.mu.Lock()
	m := p.meta[topic]
	p.mu.Unlock()
	if m != nil && !refresh && time.Since(m.fetched) < 5*time.Minute {
		return m, nil
	}
	c, err := p.bootstrap(ctx)
	if err != nil {
		return nil, err
	}
	var e enc
	e.i32(1)
	e.str(topic)
	e.i8(1) // allow_auto_topic_creation
	resp, err := p.roundTrip(ctx, c, apiMetadata, 4, e.b)
	if err != nil {
		p.mu.Lock()
		if p.boot == c {
			p.boot = nil
		}
		p.mu.Unlock()
		c.close()
		return nil, err
	}
	d := &dec{b: resp}
	d.i32() // throttle
	nodes := map[int32]string{}
	for i, n := 0, d.arr(); i < n; i++ {
		id := d.i32()
		host := d.str()
		port := d.i32()
		d.str() // rack (nullable)
		nodes[id] = net.JoinHostPort(host, strconv.Itoa(int(port)))
	}
	d.str() // cluster id
	d.i32() // controller
	m = &topicMeta{leaders: map[int32]int32{}, fetched: time.Now()}
	for i, n := 0, d.arr(); i < n; i++ {
		code := d.i16()
		name := d.str()
		d.i8() // is_internal
		for j, np := 0, d.arr(); j < np; j++ {
			d.i16() // partition error
			idx := d.i32()
			leader := d.i32()
			for k, nr := 0, d.arr(); k < nr; k++ {
				d.i32()
			}
			for k, ni := 0, d.arr(); k < ni; k++ {
				d.i32()
			}
			if name == topic {
				m.partitions = append(m.partitions, idx)
				m.leaders[idx] = leader
			}
		}
		if name == topic && code != 0 {
			return nil, &Error{Code: code, Op: "metadata " + topic}
		}
	}
	if d.err != nil {
		return nil, fmt.Errorf("kafka: malformed metadata response: %w", d.err)
	}
	if len(m.partitions) == 0 {
		return nil, &Error{Code: 3, Op: "metadata " + topic}
	}
	p.mu.Lock()
	for id, addr := range nodes {
		p.nodes[id] = addr
	}
	p.meta[topic] = m
	p.mu.Unlock()
	return m, nil
}

func (p *Producer) leaderConn(ctx context.Context, node int32) (*conn, error) {
	p.mu.Lock()
	c, ok := p.conns[node]
	addr := p.nodes[node]
	p.mu.Unlock()
	if ok {
		return c, nil
	}
	if addr == "" {
		return nil, fmt.Errorf("kafka: unknown broker %d", node)
	}
	c, err := p.dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.conns[node] = c
	p.mu.Unlock()
	return c, nil
}

// ---------------------------------------------------------------- produce

// Record is one message.
type Record struct {
	Key     []byte
	Value   []byte
	Headers map[string]string
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// recordBatch encodes records as a RecordBatch v2 (magic 2).
func recordBatch(rs []Record, now time.Time) []byte {
	ts := now.UnixMilli()
	var recs []byte
	for i, r := range rs {
		var body enc
		body.i8(0)     // attributes
		body.varint(0) // timestamp delta
		body.varint(int64(i))
		if r.Key == nil {
			body.varint(-1)
		} else {
			body.varint(int64(len(r.Key)))
			body.b = append(body.b, r.Key...)
		}
		body.varint(int64(len(r.Value)))
		body.b = append(body.b, r.Value...)
		body.varint(int64(len(r.Headers)))
		for k, v := range r.Headers {
			body.varint(int64(len(k)))
			body.b = append(body.b, k...)
			body.varint(int64(len(v)))
			body.b = append(body.b, v...)
		}
		recs = binary.AppendVarint(recs, int64(len(body.b)))
		recs = append(recs, body.b...)
	}
	// Fields covered by the CRC (from attributes to the end).
	var tail enc
	tail.i16(0) // attributes: no compression, CreateTime
	tail.i32(int32(len(rs) - 1))
	tail.i64(ts)
	tail.i64(ts)
	tail.i64(-1) // producer id
	tail.i16(-1) // producer epoch
	tail.i32(-1) // base sequence
	tail.i32(int32(len(rs)))
	tail.b = append(tail.b, recs...)
	var b enc
	b.i64(0)                              // base offset
	b.i32(int32(4 + 1 + 4 + len(tail.b))) // batch length: from partition leader epoch on
	b.i32(-1)                             // partition leader epoch
	b.i8(2)                               // magic
	b.i32(int32(crc32.Checksum(tail.b, castagnoli)))
	b.b = append(b.b, tail.b...)
	return b.b
}

// Partition picks the partition of a key (FNV-1a hash) among n.
func Partition(key []byte, n int) int {
	if n <= 1 {
		return 0
	}
	h := fnv.New32a()
	h.Write(key)
	return int(h.Sum32() % uint32(n))
}

// Send writes records with the same key to one partition of topic and waits
// for all in-sync replicas (acks=all).
func (p *Producer) Send(ctx context.Context, topic string, rs ...Record) error {
	if len(rs) == 0 {
		return nil
	}
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		m, err := p.metadata(ctx, topic, attempt > 0)
		if err != nil {
			last = err
			var ke *Error
			if errors.As(err, &ke) && ke.Code == 3 {
				// An auto-created topic needs a moment to get a leader.
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
				}
			}
			continue
		}
		part := m.partitions[Partition(rs[0].Key, len(m.partitions))]
		c, err := p.leaderConn(ctx, m.leaders[part])
		if err != nil {
			last = err
			p.dropConn(m.leaders[part])
			continue
		}
		var e enc
		e.nullStr() // transactional id
		e.i16(-1)   // acks = all
		e.i32(int32(p.cfg.Timeout / time.Millisecond))
		e.i32(1)
		e.str(topic)
		e.i32(1)
		e.i32(part)
		e.bytes(recordBatch(rs, time.Now()))
		resp, err := p.roundTrip(ctx, c, apiProduce, 7, e.b)
		if err != nil {
			last = err
			p.dropConn(m.leaders[part])
			continue
		}
		d := &dec{b: resp}
		code := int16(0)
		for i, n := 0, d.arr(); i < n; i++ {
			d.str()
			for j, np := 0, d.arr(); j < np; j++ {
				d.i32() // index
				if c := d.i16(); c != 0 {
					code = c
				}
				d.i64() // base offset
				d.i64() // log append time
				d.i64() // log start offset
			}
		}
		if d.err != nil {
			return fmt.Errorf("kafka: malformed produce response: %w", d.err)
		}
		if code == 0 {
			return nil
		}
		last = &Error{Code: code, Op: "produce " + topic}
		if code != 6 && code != 7 { // retry only leadership changes and timeouts
			return last
		}
	}
	return last
}

func (p *Producer) dropConn(node int32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.conns[node]; ok {
		c.close()
		delete(p.conns, node)
	}
}
