// SPDX-License-Identifier: MIT OR Apache-2.0

package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/paps-jp/pinion/internal/kafka"
	"github.com/paps-jp/pinion/internal/nats"
)

// Target types.
const (
	TypeWebhook = "webhook"
	TypeKafka   = "kafka"
	TypeNATS    = "nats"
	TypePlugin  = "plugin"
)

// KafkaTarget configures a Kafka destination.
type KafkaTarget struct {
	Brokers       []string `json:"brokers"`
	Topic         string   `json:"topic"`
	SASLMechanism string   `json:"saslMechanism,omitempty"` // PLAIN, SCRAM-SHA-256, SCRAM-SHA-512
	Username      string   `json:"username,omitempty"`
	Password      string   `json:"-"`
	TLS           bool     `json:"tls,omitempty"`
	TLSSkipVerify bool     `json:"tlsSkipVerify,omitempty"`
}

// NATSTarget configures a NATS destination.
type NATSTarget struct {
	Address       string `json:"address"`
	Subject       string `json:"subject"`
	Username      string `json:"username,omitempty"`
	Password      string `json:"-"`
	Token         string `json:"-"`
	TLS           bool   `json:"tls,omitempty"`
	TLSSkipVerify bool   `json:"tlsSkipVerify,omitempty"`
	JetStream     bool   `json:"jetStream,omitempty"`
}

// sender delivers one serialized event.
type sender interface {
	send(ctx context.Context, payload []byte, key string) error
	close()
}

func tlsConfig(on, skip bool) *tls.Config {
	if !on {
		return nil
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: skip} //nolint:gosec // opt-in
}

// newSender creates the sender of a target.
func newSender(t Target, hc *http.Client) (sender, error) {
	switch t.kind() {
	case TypeKafka:
		k := t.Kafka
		mech := strings.ToUpper(k.SASLMechanism)
		p, err := kafka.New(kafka.Config{Brokers: k.Brokers, TLS: tlsConfig(k.TLS, k.TLSSkipVerify),
			Mechanism: mech, Username: k.Username, Password: k.Password})
		if err != nil {
			return nil, err
		}
		return &kafkaSender{p: p, topic: k.Topic}, nil
	case TypeNATS:
		n := t.NATS
		p, err := nats.New(nats.Config{Address: n.Address, Username: n.Username, Password: n.Password, Token: n.Token,
			TLS: tlsConfig(n.TLS, n.TLSSkipVerify), JetStream: n.JetStream})
		if err != nil {
			return nil, err
		}
		return &natsSender{p: p, subject: n.Subject}, nil
	case TypePlugin:
		return pluginSender{t.Deliver}, nil
	case TypeElasticsearch:
		return newESSender(*t.Elasticsearch, hc)
	case TypeRedis:
		return newRedisSender(*t.Redis)
	case TypeMQTT:
		return newMQTTSender(*t.MQTT)
	case TypeAMQP:
		return newAMQPSender(*t.AMQP)
	case TypePostgres:
		return newPGSender(*t.Postgres)
	}
	return &webhookSender{t: t, hc: hc}, nil
}

func orNamespace(f string) string {
	if f == "" {
		return FormatNamespace
	}
	return strings.ToLower(f)
}

type pluginSender struct {
	deliver func(ctx context.Context, payload []byte) error
}

func (p pluginSender) send(ctx context.Context, payload []byte, _ string) error {
	return p.deliver(ctx, payload)
}
func (pluginSender) close() {}

type webhookSender struct {
	t  Target
	hc *http.Client
}

func (w *webhookSender) send(ctx context.Context, payload []byte, _ string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.t.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Pinion-Notify/1")
	if w.t.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+w.t.AuthToken)
	}
	resp, err := w.hc.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func (w *webhookSender) close() {}

type kafkaSender struct {
	mu    sync.Mutex
	p     *kafka.Producer
	topic string
}

func (k *kafkaSender) send(ctx context.Context, payload []byte, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.p.Send(ctx, k.topic, kafka.Record{Key: []byte(key), Value: payload,
		Headers: map[string]string{"content-type": "application/json", "producer": "pinion"}})
}

func (k *kafkaSender) close() { k.p.Close() }

type natsSender struct {
	p       *nats.Publisher
	subject string
}

func (n *natsSender) send(ctx context.Context, payload []byte, _ string) error {
	return n.p.Publish(ctx, n.subject, payload)
}

func (n *natsSender) close() { n.p.Close() }
