// SPDX-License-Identifier: MIT OR Apache-2.0

package notify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/amqp"
	"github.com/paps-jp/pinion/internal/mqtt"
	"github.com/paps-jp/pinion/internal/pgwire"
	"github.com/paps-jp/pinion/internal/redis"
)

// Target types of the stores (MinIO's ARN types).
const (
	TypeElasticsearch = "elasticsearch"
	TypeRedis         = "redis"
	TypeMQTT          = "mqtt"
	TypeAMQP          = "amqp"
	TypePostgres      = "postgresql"
)

// Formats of the elasticsearch, redis and postgresql targets.
const (
	// FormatNamespace keeps one entry per object (bucket/key): created and
	// tagged objects are upserted, removed ones deleted.
	FormatNamespace = "namespace"
	// FormatAccess appends every event with its time.
	FormatAccess = "access"
)

// ElasticsearchTarget indexes events into Elasticsearch or OpenSearch.
type ElasticsearchTarget struct {
	URL      string `json:"url"` // http(s)://host:9200
	Index    string `json:"index"`
	Format   string `json:"format"`
	Username string `json:"username,omitempty"`
	Password string `json:"-"`
}

// RedisTarget writes events to a Redis hash (namespace) or list (access).
type RedisTarget struct {
	Address  string `json:"address"`
	Key      string `json:"key"`
	Format   string `json:"format"`
	Username string `json:"username,omitempty"`
	Password string `json:"-"`
	TLS      bool   `json:"tls,omitempty"`
}

// MQTTTarget publishes events to an MQTT topic.
type MQTTTarget struct {
	Broker    string        `json:"broker"`
	Topic     string        `json:"topic"`
	QoS       byte          `json:"qos"`
	Username  string        `json:"username,omitempty"`
	Password  string        `json:"-"`
	KeepAlive time.Duration `json:"keepAlive,omitempty"`
}

// AMQPTarget publishes events to an AMQP 0-9-1 exchange (RabbitMQ).
type AMQPTarget struct {
	URL               string `json:"-"` // may hold the password
	Exchange          string `json:"exchange,omitempty"`
	ExchangeType      string `json:"exchangeType,omitempty"`
	RoutingKey        string `json:"routingKey,omitempty"`
	Mandatory         bool   `json:"mandatory,omitempty"`
	Durable           bool   `json:"durable,omitempty"`
	NoWait            bool   `json:"noWait,omitempty"`
	Internal          bool   `json:"internal,omitempty"`
	AutoDeleted       bool   `json:"autoDeleted,omitempty"`
	DeliveryMode      uint8  `json:"deliveryMode,omitempty"`
	PublisherConfirms bool   `json:"publisherConfirms,omitempty"`
}

// PostgresTarget writes events to a PostgreSQL table, created when missing:
// (key VARCHAR PRIMARY KEY, value JSONB) for namespace, (event_time
// TIMESTAMPTZ, event_data JSONB) for access.
type PostgresTarget struct {
	ConnectionString string `json:"-"` // may hold the password
	Table            string `json:"table"`
	Format           string `json:"format"`
}

// redact removes the password of a URL for status output.
func redact(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.User == nil {
		return u
	}
	if _, ok := p.User.Password(); ok {
		p.User = url.UserPassword(p.User.Username(), "xxxxx")
	}
	return p.String()
}

func checkFormat(f string) (string, error) {
	switch strings.ToLower(f) {
	case "", FormatNamespace:
		return FormatNamespace, nil
	case FormatAccess:
		return FormatAccess, nil
	}
	return "", fmt.Errorf("format must be namespace or access, not %q", f)
}

// removal reports whether an event removes the object (namespace format).
func removal(event string) bool {
	return strings.HasPrefix(event, "s3:ObjectRemoved:") || strings.HasPrefix(event, "s3:LifecycleExpiration:")
}

// eventTime returns the time of the first record of a message.
func eventTime(m *Message) time.Time {
	if len(m.Records) > 0 {
		if t, err := time.Parse("2006-01-02T15:04:05.000Z", m.Records[0].EventTime); err == nil {
			return t
		}
	}
	return time.Now().UTC()
}

func decodeMessage(payload []byte) (*Message, error) {
	var m Message
	if err := json.Unmarshal(payload, &m); err != nil {
		return nil, fmt.Errorf("event: %w", err)
	}
	return &m, nil
}

// ---------------------------------------------------------------- elasticsearch

type esSender struct {
	t  ElasticsearchTarget
	hc *http.Client
}

func newESSender(t ElasticsearchTarget, hc *http.Client) (sender, error) {
	u, err := url.Parse(t.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("elasticsearch: URL must be http(s)://host:port, not %q", redact(t.URL))
	}
	if t.Index == "" || strings.ContainsAny(t.Index, `/\*?"<>| ,#`) || t.Index != strings.ToLower(t.Index) {
		return nil, fmt.Errorf("elasticsearch: index %q must be a lowercase name without / \\ * ? \" < > | , # or spaces", t.Index)
	}
	f, err := checkFormat(t.Format)
	if err != nil {
		return nil, fmt.Errorf("elasticsearch: %w", err)
	}
	t.Format = f
	t.URL = strings.TrimSuffix(t.URL, "/")
	return &esSender{t: t, hc: hc}, nil
}

// docID is the document ID of an object: bucket/key, or its SHA-256 when
// longer than Elasticsearch's 512-byte limit.
func docID(key string) string {
	if len(key) > 512 {
		s := sha256.Sum256([]byte(key))
		return hex.EncodeToString(s[:])
	}
	return key
}

func (e *esSender) send(ctx context.Context, payload []byte, key string) error {
	m, err := decodeMessage(payload)
	if err != nil {
		return err
	}
	base := e.t.URL + "/" + url.PathEscape(e.t.Index)
	var method, u string
	var body []byte
	switch {
	case e.t.Format == FormatAccess:
		var doc map[string]any
		if err := json.Unmarshal(payload, &doc); err != nil {
			return err
		}
		doc["event_time"] = eventTime(m).Format(time.RFC3339Nano)
		body, _ = json.Marshal(doc)
		method, u = http.MethodPost, base+"/_doc"
	case removal(m.EventName):
		method, u = http.MethodDelete, base+"/_doc/"+url.PathEscape(docID(key))
	default:
		method, u, body = http.MethodPut, base+"/_doc/"+url.PathEscape(docID(key)), payload
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "Pinion-Notify/1")
	if e.t.Username != "" {
		req.SetBasicAuth(e.t.Username, e.t.Password)
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if method == http.MethodDelete && resp.StatusCode == http.StatusNotFound {
		return nil // already gone
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("elasticsearch: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	return nil
}

func (e *esSender) close() {}

// ---------------------------------------------------------------- redis

type redisSender struct {
	t RedisTarget
	c *redis.Client
}

func newRedisSender(t RedisTarget) (sender, error) {
	if t.Key == "" {
		return nil, errors.New("redis: a key is required")
	}
	f, err := checkFormat(t.Format)
	if err != nil {
		return nil, fmt.Errorf("redis: %w", err)
	}
	t.Format = f
	cfg := redis.Config{Address: t.Address, Username: t.Username, Password: t.Password}
	if t.TLS {
		cfg.TLS = tlsConfig(true, false)
	}
	c, err := redis.New(cfg)
	if err != nil {
		return nil, err
	}
	return &redisSender{t: t, c: c}, nil
}

func (r *redisSender) send(ctx context.Context, payload []byte, key string) error {
	m, err := decodeMessage(payload)
	if err != nil {
		return err
	}
	switch {
	case r.t.Format == FormatAccess:
		entry, _ := json.Marshal([]any{eventTime(m).Format(time.RFC3339Nano), json.RawMessage(payload)})
		_, err = r.c.Do(ctx, "RPUSH", r.t.Key, string(entry))
	case removal(m.EventName):
		_, err = r.c.Do(ctx, "HDEL", r.t.Key, key)
	default:
		_, err = r.c.Do(ctx, "HSET", r.t.Key, key, string(payload))
	}
	return err
}

func (r *redisSender) close() { r.c.Close() }

// ---------------------------------------------------------------- mqtt

type mqttSender struct {
	p     *mqtt.Publisher
	topic string
}

func newMQTTSender(t MQTTTarget) (sender, error) {
	if t.Topic == "" {
		return nil, errors.New("mqtt: a topic is required")
	}
	p, err := mqtt.New(mqtt.Config{Broker: t.Broker, Username: t.Username, Password: t.Password, QoS: t.QoS, KeepAlive: t.KeepAlive})
	if err != nil {
		return nil, err
	}
	return &mqttSender{p: p, topic: t.Topic}, nil
}

func (m *mqttSender) send(ctx context.Context, payload []byte, _ string) error {
	return m.p.Publish(ctx, m.topic, payload)
}

func (m *mqttSender) close() { m.p.Close() }

// ---------------------------------------------------------------- amqp

type amqpSender struct {
	p          *amqp.Publisher
	routingKey string
}

func newAMQPSender(t AMQPTarget) (sender, error) {
	p, err := amqp.New(amqp.Config{URL: t.URL, Exchange: t.Exchange, ExchangeType: t.ExchangeType,
		Durable: t.Durable, AutoDeleted: t.AutoDeleted, Internal: t.Internal, NoWait: t.NoWait,
		Mandatory: t.Mandatory, DeliveryMode: t.DeliveryMode, PublisherConfirms: t.PublisherConfirms})
	if err != nil {
		return nil, err
	}
	return &amqpSender{p: p, routingKey: t.RoutingKey}, nil
}

func (a *amqpSender) send(ctx context.Context, payload []byte, _ string) error {
	return a.p.Publish(ctx, a.routingKey, "application/json", payload)
}

func (a *amqpSender) close() { a.p.Close() }

// ---------------------------------------------------------------- postgresql

var reTable = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}(\.[A-Za-z_][A-Za-z0-9_]{0,62})?$`)

type pgSender struct {
	t     PostgresTarget
	cfg   pgwire.Config
	table string // quoted identifier

	mu   sync.Mutex
	conn *pgwire.Conn
}

func newPGSender(t PostgresTarget) (sender, error) {
	cfg, err := pgwire.ParseConfig(t.ConnectionString)
	if err != nil {
		return nil, err
	}
	if !reTable.MatchString(t.Table) {
		return nil, fmt.Errorf("postgresql: table %q must be a name of letters, digits and _ (optionally schema.table)", t.Table)
	}
	f, err := checkFormat(t.Format)
	if err != nil {
		return nil, fmt.Errorf("postgresql: %w", err)
	}
	t.Format = f
	parts := strings.Split(t.Table, ".")
	for i, p := range parts {
		parts[i] = `"` + p + `"`
	}
	return &pgSender{t: t, cfg: cfg, table: strings.Join(parts, ".")}, nil
}

// connLocked connects and creates the table when needed.
func (p *pgSender) connLocked(ctx context.Context) (*pgwire.Conn, error) {
	if p.conn != nil {
		return p.conn, nil
	}
	c, err := pgwire.Connect(ctx, p.cfg)
	if err != nil {
		return nil, err
	}
	ddl := "CREATE TABLE IF NOT EXISTS " + p.table + " (key VARCHAR PRIMARY KEY, value JSONB)"
	if p.t.Format == FormatAccess {
		ddl = "CREATE TABLE IF NOT EXISTS " + p.table + " (event_time TIMESTAMP WITH TIME ZONE NOT NULL, event_data JSONB)"
	}
	if _, err := c.Exec(ctx, ddl); err != nil {
		c.Close()
		return nil, err
	}
	p.conn = c
	return c, nil
}

func (p *pgSender) send(ctx context.Context, payload []byte, key string) error {
	m, err := decodeMessage(payload)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c, err := p.connLocked(ctx)
	if err != nil {
		return err
	}
	switch {
	case p.t.Format == FormatAccess:
		_, err = c.Exec(ctx, "INSERT INTO "+p.table+" (event_time, event_data) VALUES ($1, $2)", eventTime(m), string(payload))
	case removal(m.EventName):
		_, err = c.Exec(ctx, "DELETE FROM "+p.table+" WHERE key = $1", key)
	default:
		_, err = c.Exec(ctx, "INSERT INTO "+p.table+" (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value", key, string(payload))
	}
	if errors.Is(err, pgwire.ErrBroken) {
		p.conn.Close()
		p.conn = nil
	}
	return err
}

func (p *pgSender) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		p.conn.Close()
		p.conn = nil
	}
}
