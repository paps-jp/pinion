// SPDX-License-Identifier: MIT OR Apache-2.0

// Package nats is a minimal NATS publisher written from the NATS client
// protocol documentation (standard library only): INFO/CONNECT, PING/PONG,
// PUB, TLS (also when the server requires it), user/password and token
// authentication, and JetStream publish acknowledgements.
package nats

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config configures a Publisher.
type Config struct {
	Address  string // host:port (default port 4222)
	Username string
	Password string
	Token    string
	TLS      *tls.Config // nil: TLS only when the server requires it
	// JetStream waits for the stream's acknowledgement of every message.
	JetStream bool
	Timeout   time.Duration
	Name      string
}

// Publisher publishes messages. It reconnects on the next Publish after a
// failure.
type Publisher struct {
	cfg Config
	mu  sync.Mutex
	c   net.Conn
	r   *bufio.Reader
	sid int
}

// New returns a publisher; the connection is opened lazily.
func New(cfg Config) (*Publisher, error) {
	if cfg.Address == "" {
		return nil, errors.New("nats: no server address")
	}
	if _, _, err := net.SplitHostPort(cfg.Address); err != nil {
		cfg.Address = net.JoinHostPort(cfg.Address, "4222")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.Name == "" {
		cfg.Name = "pinion"
	}
	return &Publisher{cfg: cfg}, nil
}

type serverInfo struct {
	TLSRequired  bool `json:"tls_required"`
	AuthRequired bool `json:"auth_required"`
	Headers      bool `json:"headers"`
	MaxPayload   int  `json:"max_payload"`
}

func (p *Publisher) readLine() (string, error) {
	line, err := p.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// connect opens the connection and authenticates (caller holds mu).
func (p *Publisher) connect(ctx context.Context) error {
	d := &net.Dialer{Timeout: p.cfg.Timeout}
	c, err := d.DialContext(ctx, "tcp", p.cfg.Address)
	if err != nil {
		return err
	}
	c.SetDeadline(time.Now().Add(p.cfg.Timeout))
	p.c, p.r = c, bufio.NewReader(c)
	line, err := p.readLine()
	if err != nil || !strings.HasPrefix(line, "INFO ") {
		c.Close()
		return fmt.Errorf("nats: expected INFO from the server: %q %v", line, err)
	}
	var info serverInfo
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "INFO ")), &info); err != nil {
		c.Close()
		return fmt.Errorf("nats: malformed INFO: %w", err)
	}
	if info.TLSRequired || p.cfg.TLS != nil {
		cfg := p.cfg.TLS
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		cfg = cfg.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName, _, _ = net.SplitHostPort(p.cfg.Address)
		}
		tc := tls.Client(c, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			c.Close()
			return fmt.Errorf("nats: TLS: %w", err)
		}
		p.c, p.r = tc, bufio.NewReader(tc)
	}
	opts := map[string]any{"verbose": false, "pedantic": false, "tls_required": info.TLSRequired || p.cfg.TLS != nil,
		"name": p.cfg.Name, "lang": "go", "version": "pinion", "protocol": 1}
	if info.Headers {
		// Lets the server answer "503 no responders" when no JetStream
		// stream captures a subject, instead of a timeout.
		opts["headers"], opts["no_responders"] = true, true
	}
	if p.cfg.Username != "" {
		opts["user"], opts["pass"] = p.cfg.Username, p.cfg.Password
	}
	if p.cfg.Token != "" {
		opts["auth_token"] = p.cfg.Token
	}
	raw, _ := json.Marshal(opts)
	if _, err := io.WriteString(p.c, "CONNECT "+string(raw)+"\r\nPING\r\n"); err != nil {
		p.close()
		return err
	}
	for {
		line, err := p.readLine()
		if err != nil {
			p.close()
			return err
		}
		switch {
		case line == "PONG":
			p.c.SetDeadline(time.Time{})
			return nil
		case strings.HasPrefix(line, "-ERR"):
			p.close()
			return fmt.Errorf("nats: server refused the connection: %s", strings.TrimSpace(strings.TrimPrefix(line, "-ERR")))
		case line == "PING":
			io.WriteString(p.c, "PONG\r\n")
		}
	}
}

func (p *Publisher) close() {
	if p.c != nil {
		p.c.Close()
		p.c, p.r = nil, nil
	}
}

// Close closes the connection.
func (p *Publisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.close()
	return nil
}

func validSubject(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\r\n")
}

// Publish sends one message and, for JetStream, waits for the stream's
// acknowledgement; otherwise a PING/PONG round trip confirms the server
// processed it.
func (p *Publisher) Publish(ctx context.Context, subject string, data []byte) error {
	if !validSubject(subject) {
		return fmt.Errorf("nats: invalid subject %q", subject)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.c == nil {
		if err := p.connect(ctx); err != nil {
			return err
		}
	}
	err := p.publish(ctx, subject, data)
	if err != nil {
		p.close()
	}
	return err
}

func (p *Publisher) publish(ctx context.Context, subject string, data []byte) error {
	deadline := time.Now().Add(p.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	p.c.SetDeadline(deadline)
	defer p.c.SetDeadline(time.Time{})
	if !p.cfg.JetStream {
		msg := "PUB " + subject + " " + strconv.Itoa(len(data)) + "\r\n" + string(data) + "\r\nPING\r\n"
		if _, err := io.WriteString(p.c, msg); err != nil {
			return err
		}
		for {
			line, err := p.readLine()
			if err != nil {
				return err
			}
			switch {
			case line == "PONG":
				return nil
			case line == "PING":
				io.WriteString(p.c, "PONG\r\n")
			case strings.HasPrefix(line, "-ERR"):
				return fmt.Errorf("nats: %s", strings.TrimSpace(strings.TrimPrefix(line, "-ERR")))
			}
		}
	}
	// JetStream: publish with a reply inbox and wait for the PubAck.
	var b [8]byte
	rand.Read(b[:])
	inbox := "_INBOX.pinion." + hex.EncodeToString(b[:])
	p.sid++
	sid := strconv.Itoa(p.sid)
	msg := "SUB " + inbox + " " + sid + "\r\nUNSUB " + sid + " 1\r\nPUB " + subject + " " + inbox + " " +
		strconv.Itoa(len(data)) + "\r\n" + string(data) + "\r\n"
	if _, err := io.WriteString(p.c, msg); err != nil {
		return err
	}
	for {
		line, err := p.readLine()
		if err != nil {
			return err
		}
		switch {
		case line == "PING":
			io.WriteString(p.c, "PONG\r\n")
		case strings.HasPrefix(line, "-ERR"):
			return fmt.Errorf("nats: %s", strings.TrimSpace(strings.TrimPrefix(line, "-ERR")))
		case strings.HasPrefix(line, "MSG "), strings.HasPrefix(line, "HMSG "):
			f := strings.Fields(line)
			n, err := strconv.Atoi(f[len(f)-1])
			if err != nil {
				return fmt.Errorf("nats: malformed MSG %q", line)
			}
			hdrLen := 0
			if f[0] == "HMSG" {
				hdrLen, _ = strconv.Atoi(f[len(f)-2])
			}
			body := make([]byte, n+2)
			if _, err := io.ReadFull(p.r, body); err != nil {
				return err
			}
			if f[1] != inbox {
				continue
			}
			payload := body[hdrLen:n]
			if hdrLen > 0 && strings.Contains(string(body[:hdrLen]), "503") {
				return errors.New("nats: no JetStream stream captures this subject (503 no responders)")
			}
			var ack struct {
				Stream string `json:"stream"`
				Seq    uint64 `json:"seq"`
				Error  *struct {
					Code        int    `json:"code"`
					Description string `json:"description"`
				} `json:"error"`
			}
			if err := json.Unmarshal(payload, &ack); err != nil {
				return fmt.Errorf("nats: unexpected JetStream reply %q", payload)
			}
			if ack.Error != nil {
				return fmt.Errorf("nats: JetStream refused the message: %s", ack.Error.Description)
			}
			return nil
		}
	}
}
