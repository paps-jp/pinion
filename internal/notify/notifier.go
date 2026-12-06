// SPDX-License-Identifier: MIT OR Apache-2.0

package notify

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/storage"
)

// Target is a notification destination: a webhook (Endpoint), a Kafka
// topic, a NATS subject, an Elasticsearch/OpenSearch index, a Redis key, an
// MQTT topic, an AMQP exchange or a PostgreSQL table.
type Target struct {
	ID            string               `json:"id"`
	Type          string               `json:"type,omitempty"` // webhook (default), kafka, nats, elasticsearch, redis, mqtt, amqp, postgresql
	Endpoint      string               `json:"endpoint,omitempty"`
	AuthToken     string               `json:"-"`
	Kafka         *KafkaTarget         `json:"kafka,omitempty"`
	NATS          *NATSTarget          `json:"nats,omitempty"`
	Elasticsearch *ElasticsearchTarget `json:"elasticsearch,omitempty"`
	Redis         *RedisTarget         `json:"redis,omitempty"`
	MQTT          *MQTTTarget          `json:"mqtt,omitempty"`
	AMQP          *AMQPTarget          `json:"amqp,omitempty"`
	Postgres      *PostgresTarget      `json:"postgresql,omitempty"`
	// Deliver sends the S3 event JSON to an event-target/v1 plugin.
	Deliver func(ctx context.Context, payload []byte) error `json:"-"`
	// Subscribe, when set, makes the target internal: it receives every
	// event of the buckets it returns true for, whatever their notification
	// configuration says, and bucket configurations cannot name it.
	Subscribe func(bucket string) bool `json:"-"`
	// NoDeadLetter keeps retrying the head of the queue (backoff up to a
	// minute) instead of moving it to the dead-letter queue: for targets
	// that fail only while their destination is down, never because of
	// one event.
	NoDeadLetter bool `json:"-"`
}

func (t Target) kind() string {
	switch t.Type {
	case TypeKafka, TypeNATS, TypePlugin, TypeElasticsearch, TypeRedis, TypeMQTT, TypeAMQP, TypePostgres:
		return t.Type
	}
	return TypeWebhook
}

// describe returns the destination for status output.
func (t Target) describe() string {
	switch t.kind() {
	case TypeKafka:
		return "kafka://" + strings.Join(t.Kafka.Brokers, ",") + "/" + t.Kafka.Topic
	case TypeNATS:
		return "nats://" + t.NATS.Address + "/" + t.NATS.Subject
	case TypePlugin:
		return "plugin:" + t.ID
	case TypeElasticsearch:
		return redact(t.Elasticsearch.URL) + "/" + t.Elasticsearch.Index + " (" + orNamespace(t.Elasticsearch.Format) + ")"
	case TypeRedis:
		return "redis://" + t.Redis.Address + "/" + t.Redis.Key + " (" + orNamespace(t.Redis.Format) + ")"
	case TypeMQTT:
		return t.MQTT.Broker + "/" + t.MQTT.Topic
	case TypeAMQP:
		return redact(t.AMQP.URL) + " exchange=" + t.AMQP.Exchange + " key=" + t.AMQP.RoutingKey
	case TypePostgres:
		return "postgresql table " + t.Postgres.Table + " (" + orNamespace(t.Postgres.Format) + ")"
	}
	return t.Endpoint
}

// ARN returns the ARN of the target.
func (t Target) ARN() string { return ARNFor(t.ID, t.kind()) }

// TargetStatus reports the delivery state of a target.
type TargetStatus struct {
	ID          string    `json:"id"`
	ARN         string    `json:"arn"`
	Endpoint    string    `json:"endpoint"`
	Queued      int       `json:"queued"`
	DeadLetter  int       `json:"deadLetter"`
	Delivered   int64     `json:"delivered"`
	Failures    int64     `json:"failures"`
	LastError   string    `json:"lastError,omitempty"`
	LastSuccess time.Time `json:"lastSuccess,omitempty"`
}

// Options configures a Notifier.
type Options struct {
	Dir         string // e.g. <drive>/.pinion.sys/events
	Targets     []Target
	Layer       *storage.ClusterLayer
	Region      string
	Log         *slog.Logger
	MaxAttempts int           // before moving to the dead-letter queue (default 8)
	Retention   time.Duration // event log kept for replay (default 24h)
	HTTP        *http.Client
	// BackoffBase is the first retry delay (default 1s, doubled up to 1m).
	BackoffBase time.Duration
}

// Notifier implements ext.EventSink for bucket notifications.
type Notifier struct {
	o       Options
	mu      sync.RWMutex // guards targets and runCtx
	targets map[string]*worker
	runCtx  context.Context // set by Start; targets added later start at once
	seq     atomic.Uint64

	cacheMu sync.Mutex
	cache   map[string]*Configuration // raw config -> parsed
}

type worker struct {
	t        Target
	snd      sender
	n        *Notifier
	dir      string
	wake     chan struct{}
	mu       sync.Mutex
	attempts map[string]int
	st       TargetStatus
	logMu    sync.Mutex
}

// New creates a notifier and its queue directories.
func New(o Options) (*Notifier, error) {
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 8
	}
	if o.Retention <= 0 {
		o.Retention = 24 * time.Hour
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	if o.BackoffBase <= 0 {
		o.BackoffBase = time.Second
	}
	n := &Notifier{o: o, targets: map[string]*worker{}, cache: map[string]*Configuration{}}
	for _, t := range o.Targets {
		if _, dup := n.targets[t.ID]; dup {
			return nil, fmt.Errorf("notify target ID %q is used twice (IDs must be unique across webhook, Kafka and NATS)", t.ID)
		}
		w, err := n.newWorker(t)
		if err != nil {
			return nil, err
		}
		n.targets[t.ID] = w
	}
	return n, nil
}

func (n *Notifier) newWorker(t Target) (*worker, error) {
	switch t.kind() {
	case TypeWebhook:
		if _, err := url.ParseRequestURI(t.Endpoint); err != nil {
			return nil, fmt.Errorf("notify target %s: invalid endpoint %q", t.ID, t.Endpoint)
		}
	case TypeKafka:
		if t.Kafka == nil || len(t.Kafka.Brokers) == 0 || t.Kafka.Topic == "" {
			return nil, fmt.Errorf("notify target %s: Kafka needs brokers and a topic", t.ID)
		}
	case TypeNATS:
		if t.NATS == nil || t.NATS.Address == "" || t.NATS.Subject == "" {
			return nil, fmt.Errorf("notify target %s: NATS needs an address and a subject", t.ID)
		}
	case TypePlugin:
		if t.Deliver == nil {
			return nil, fmt.Errorf("notify target %s: no plugin", t.ID)
		}
	case TypeElasticsearch, TypeRedis, TypeMQTT, TypeAMQP, TypePostgres:
		if t.Elasticsearch == nil && t.Redis == nil && t.MQTT == nil && t.AMQP == nil && t.Postgres == nil {
			return nil, fmt.Errorf("notify target %s: no %s settings", t.ID, t.Type)
		}
		if t.Type == TypeRedis && (t.Redis == nil || t.Redis.Address == "") || t.Type == TypeMQTT && (t.MQTT == nil || t.MQTT.Broker == "") ||
			t.Type == TypeAMQP && (t.AMQP == nil || t.AMQP.URL == "") || t.Type == TypePostgres && (t.Postgres == nil || t.Postgres.ConnectionString == "") ||
			t.Type == TypeElasticsearch && (t.Elasticsearch == nil || t.Elasticsearch.URL == "") {
			return nil, fmt.Errorf("notify target %s: %s needs its address (URL, ADDRESS, BROKER or CONNECTION_STRING)", t.ID, t.Type)
		}
	}
	snd, err := newSender(t, n.o.HTTP)
	if err != nil {
		return nil, fmt.Errorf("notify target %s: %w", t.ID, err)
	}
	w := &worker{t: t, snd: snd, n: n, dir: filepath.Join(n.o.Dir, t.ID), wake: make(chan struct{}, 1), attempts: map[string]int{},
		st: TargetStatus{ID: t.ID, ARN: t.ARN(), Endpoint: t.describe()}}
	for _, d := range []string{"queue", "dlq", "log"} {
		if err := os.MkdirAll(filepath.Join(w.dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// AddTarget adds a target to the notifier, running or not (an
// event-target/v1 plugin loaded after the start). A target with the same ID
// and type is kept as it is.
func (n *Notifier) AddTarget(t Target) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if old, ok := n.targets[t.ID]; ok {
		if old.t.kind() == t.kind() {
			return nil
		}
		return fmt.Errorf("notify target ID %q is already used by a %s target", t.ID, old.t.kind())
	}
	w, err := n.newWorker(t)
	if err != nil {
		return err
	}
	n.targets[t.ID] = w
	if n.runCtx != nil {
		go w.run(n.runCtx)
	}
	return nil
}

// target returns the worker of a target ID.
func (n *Notifier) target(id string) (*worker, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	w, ok := n.targets[id]
	return w, ok
}

// workers returns every worker.
func (n *Notifier) workers() []*worker {
	n.mu.RLock()
	defer n.mu.RUnlock()
	ws := make([]*worker, 0, len(n.targets))
	for _, w := range n.targets {
		ws = append(ws, w)
	}
	return ws
}

// Known returns the configured target IDs.
func (n *Notifier) Known() map[string]bool {
	out := map[string]bool{}
	if n == nil {
		return out
	}
	n.mu.RLock()
	defer n.mu.RUnlock()
	for id, w := range n.targets {
		if w.t.Subscribe == nil {
			out[id] = true
		}
	}
	return out
}

// Start runs the delivery workers until ctx is done.
func (n *Notifier) Start(ctx context.Context) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.runCtx = ctx
	for _, w := range n.targets {
		go w.run(ctx)
	}
}

// ---------------------------------------------------------------- events

// Record is one S3 event record.
type Record struct {
	EventVersion      string            `json:"eventVersion"`
	EventSource       string            `json:"eventSource"`
	AwsRegion         string            `json:"awsRegion"`
	EventTime         string            `json:"eventTime"`
	EventName         string            `json:"eventName"`
	UserIdentity      map[string]string `json:"userIdentity"`
	RequestParameters map[string]string `json:"requestParameters"`
	ResponseElements  map[string]string `json:"responseElements"`
	S3                struct {
		SchemaVersion   string `json:"s3SchemaVersion"`
		ConfigurationID string `json:"configurationId"`
		Bucket          struct {
			Name          string            `json:"name"`
			OwnerIdentity map[string]string `json:"ownerIdentity"`
			ARN           string            `json:"arn"`
		} `json:"bucket"`
		Object struct {
			Key       string `json:"key"`
			Size      int64  `json:"size,omitempty"`
			ETag      string `json:"eTag,omitempty"`
			VersionID string `json:"versionId,omitempty"`
			Sequencer string `json:"sequencer"`
		} `json:"object"`
	} `json:"s3"`
}

// Message is the webhook payload: S3 records plus the MinIO-style
// top-level EventName and Key fields many consumers rely on.
type Message struct {
	EventName string   `json:"EventName"`
	Key       string   `json:"Key"`
	Records   []Record `json:"Records"`
}

func (n *Notifier) config(raw []byte) *Configuration {
	n.cacheMu.Lock()
	defer n.cacheMu.Unlock()
	if c, ok := n.cache[string(raw)]; ok {
		return c
	}
	c, err := Parse(raw, n.Known())
	if err != nil {
		return nil
	}
	n.cache[string(raw)] = c
	return c
}

// Emit implements ext.EventSink.
func (n *Notifier) Emit(ctx context.Context, e ext.Event) {
	if n == nil {
		return
	}
	n.mu.RLock()
	none := len(n.targets) == 0
	var subs []*worker
	for _, w := range n.targets {
		if w.t.Subscribe != nil {
			subs = append(subs, w)
		}
	}
	n.mu.RUnlock()
	if none {
		return
	}
	for _, w := range subs {
		if !w.t.Subscribe(e.Bucket) {
			continue
		}
		if err := w.enqueue(n.message(e, "")); err != nil {
			n.o.Log.Error("enqueue event", "target", w.t.ID, "err", err)
		}
	}
	cfg, err := n.o.Layer.GetBucketConfig(ctx, e.Bucket)
	if err != nil || len(cfg.Notification) == 0 {
		return
	}
	c := n.config(cfg.Notification)
	if c == nil {
		return
	}
	for _, m := range c.Match(e.Name, e.Key) {
		w, ok := n.target(m[1])
		if !ok || w.t.Subscribe != nil {
			continue
		}
		msg := n.message(e, m[0])
		if err := w.enqueue(msg); err != nil {
			n.o.Log.Error("enqueue event", "target", w.t.ID, "err", err)
		}
	}
}

func (n *Notifier) message(e ext.Event, configID string) Message {
	var r Record
	r.EventVersion, r.EventSource, r.AwsRegion = "2.1", "pinion:s3", n.o.Region
	r.EventTime = e.Time.UTC().Format("2006-01-02T15:04:05.000Z")
	r.EventName = strings.TrimPrefix(e.Name, "s3:")
	r.UserIdentity = map[string]string{"principalId": e.AccessKey}
	r.RequestParameters = map[string]string{"sourceIPAddress": e.SourceIP}
	r.ResponseElements = map[string]string{"x-amz-request-id": e.RequestID}
	r.S3.SchemaVersion, r.S3.ConfigurationID = "1.0", configID
	r.S3.Bucket.Name, r.S3.Bucket.ARN = e.Bucket, "arn:aws:s3:::"+e.Bucket
	r.S3.Bucket.OwnerIdentity = map[string]string{"principalId": "pinion"}
	r.S3.Object.Key = strings.ReplaceAll(url.QueryEscape(e.Key), "%2F", "/") // S3 style: "/" kept, space as "+"
	r.S3.Object.Size, r.S3.Object.ETag, r.S3.Object.VersionID = e.Size, e.ETag, e.VersionID
	r.S3.Object.Sequencer = fmt.Sprintf("%016X", uint64(e.Time.UnixNano())+n.seq.Add(1))
	return Message{EventName: e.Name, Key: e.Bucket + "/" + e.Key, Records: []Record{r}}
}

// ---------------------------------------------------------------- queue

func (w *worker) enqueue(m Message) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%08d.json", time.Now().UnixNano(), w.n.seq.Add(1))
	tmp := filepath.Join(w.dir, "queue", "."+name)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(w.dir, "queue", name)); err != nil {
		return err
	}
	w.appendLog(raw)
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return nil
}

// appendLog keeps an hourly event log for replay and prunes old hours.
func (w *worker) appendLog(raw []byte) {
	w.logMu.Lock()
	defer w.logMu.Unlock()
	hour := time.Now().UTC().Format("2006010215")
	f, err := os.OpenFile(filepath.Join(w.dir, "log", hour+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(raw, '\n'))
	f.Close()
	cutoff := time.Now().UTC().Add(-w.n.o.Retention).Format("2006010215")
	ents, _ := os.ReadDir(filepath.Join(w.dir, "log"))
	for _, e := range ents {
		if strings.TrimSuffix(e.Name(), ".jsonl") < cutoff {
			os.Remove(filepath.Join(w.dir, "log", e.Name()))
		}
	}
}

func listJSON(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func (w *worker) run(ctx context.Context) {
	backoff := w.n.o.BackoffBase
	for {
		files := listJSON(filepath.Join(w.dir, "queue"))
		failed := false
		for _, f := range files {
			if ctx.Err() != nil {
				return
			}
			if !w.deliver(ctx, f) {
				failed = true
				break // keep order: retry the head of the queue first
			}
			backoff = w.n.o.BackoffBase
		}
		wait := time.Hour
		if failed {
			wait = backoff
			if backoff *= 2; backoff > time.Minute {
				backoff = time.Minute
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-time.After(wait):
		}
	}
}

// deliver posts one queued event; it returns false on a retryable failure.
func (w *worker) deliver(ctx context.Context, name string) bool {
	path := filepath.Join(w.dir, "queue", name)
	raw, err := os.ReadFile(path)
	if err != nil {
		return true // gone (e.g. moved by RetryDLQ); skip
	}
	var m Message
	_ = json.Unmarshal(raw, &m) // the key (bucket/object) orders Kafka partitions
	key := m.Key
	err = w.snd.send(ctx, raw, key)
	if err == nil {
		os.Remove(path)
		w.mu.Lock()
		delete(w.attempts, name)
		w.st.Delivered++
		w.st.LastSuccess = time.Now().UTC()
		w.mu.Unlock()
		return true
	}
	w.mu.Lock()
	w.attempts[name]++
	n := w.attempts[name]
	w.st.Failures++
	w.st.LastError = err.Error()
	w.mu.Unlock()
	if n >= w.n.o.MaxAttempts && !w.t.NoDeadLetter {
		os.Rename(path, filepath.Join(w.dir, "dlq", name))
		w.mu.Lock()
		delete(w.attempts, name)
		w.mu.Unlock()
		w.n.o.Log.Warn("event moved to the dead-letter queue", "target", w.t.ID, "attempts", n, "err", err)
		return true // continue with the next event
	}
	return false
}

// ---------------------------------------------------------------- admin

// Status returns the state of every target.
func (n *Notifier) Status() []TargetStatus {
	var out []TargetStatus
	if n == nil {
		return out
	}
	for _, w := range n.workers() {
		// The directories first: an event reaches the dead-letter queue
		// after its failures are counted, so the counters read next cover
		// every event listed there.
		dl := len(listJSON(filepath.Join(w.dir, "dlq")))
		q := len(listJSON(filepath.Join(w.dir, "queue")))
		w.mu.Lock()
		st := w.st
		w.mu.Unlock()
		st.Queued, st.DeadLetter = q, dl
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (n *Notifier) pick(id string) ([]*worker, error) {
	if id == "" {
		return n.workers(), nil
	}
	w, ok := n.target(id)
	if !ok {
		return nil, fmt.Errorf("unknown notification target %q", id)
	}
	return []*worker{w}, nil
}

// RetryDLQ moves dead-lettered events back to the queue.
func (n *Notifier) RetryDLQ(id string) (int, error) {
	ws, err := n.pick(id)
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, w := range ws {
		for _, f := range listJSON(filepath.Join(w.dir, "dlq")) {
			if os.Rename(filepath.Join(w.dir, "dlq", f), filepath.Join(w.dir, "queue", f)) == nil {
				moved++
			}
		}
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return moved, nil
}

// Replay re-sends every logged event since the given time.
func (n *Notifier) Replay(id string, since time.Time) (int, error) {
	ws, err := n.pick(id)
	if err != nil {
		return 0, err
	}
	total := 0
	from := since.UTC().Format("2006010215")
	for _, w := range ws {
		ents, _ := os.ReadDir(filepath.Join(w.dir, "log"))
		var hours []string
		for _, e := range ents {
			if h := strings.TrimSuffix(e.Name(), ".jsonl"); h >= from {
				hours = append(hours, e.Name())
			}
		}
		sort.Strings(hours)
		var msgs []Message
		for _, h := range hours {
			f, err := os.Open(filepath.Join(w.dir, "log", h))
			if err != nil {
				continue
			}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 1<<20), 1<<20)
			for sc.Scan() {
				var m Message
				if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.Records) == 0 {
					continue
				}
				if t, err := time.Parse("2006-01-02T15:04:05.000Z", m.Records[0].EventTime); err == nil && !t.Before(since) {
					msgs = append(msgs, m)
				}
			}
			f.Close()
		}
		for _, m := range msgs {
			raw, _ := json.Marshal(m)
			name := fmt.Sprintf("%020d-%08d.json", time.Now().UnixNano(), n.seq.Add(1))
			tmp := filepath.Join(w.dir, "queue", "."+name)
			if os.WriteFile(tmp, raw, 0o600) == nil && os.Rename(tmp, filepath.Join(w.dir, "queue", name)) == nil {
				total++
			}
		}
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return total, nil
}
