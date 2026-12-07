// SPDX-License-Identifier: MIT OR Apache-2.0

package pairing

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/discover"
)

// DefaultPort is the S3 port assumed when an address has none.
const DefaultPort = "9000"

// ErrCertificate reports a receiver whose certificate is not the one it
// states.
var ErrCertificate = errors.New("the server's certificate is not the one it states: something between the servers may be answering in its place")

// Peer is a receiver that answered a hello.
type Peer struct {
	// URL is the base URL that answered (scheme://host:port).
	URL   string
	Hello HelloReply
	// Pin is the certificate fingerprint to trust: "" over HTTP or when a
	// CA the system trusts vouches for the certificate.
	Pin string
}

// candidates returns the base URLs to try for an address: the scheme given,
// or HTTPS then HTTP.
func candidates(address string) ([]string, error) {
	a := strings.TrimSpace(address)
	scheme := ""
	if s, rest, ok := strings.Cut(a, "://"); ok {
		scheme, a = strings.ToLower(s), rest
	}
	a, _, _ = strings.Cut(a, "/")
	if a == "" {
		return nil, fmt.Errorf("%q is not an address", address)
	}
	if _, _, err := net.SplitHostPort(a); err != nil {
		a = net.JoinHostPort(strings.Trim(a, "[]"), DefaultPort)
	}
	switch scheme {
	case "http", "https":
		return []string{scheme + "://" + a}, nil
	case "":
		return []string{"https://" + a, "http://" + a}, nil
	}
	return nil, fmt.Errorf("%q: use http:// or https://", address)
}

// seen records the certificate a connection presented.
type seen struct {
	mu       sync.Mutex
	fp       string
	verified bool
}

// probeTLS accepts any certificate and records it, and whether the system
// roots vouch for it.
func probeTLS(s *seen) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // the reply states the fingerprint, checked by Hello
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no certificate")
			}
			leaf := cs.PeerCertificates[0]
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			_, err := leaf.Verify(x509.VerifyOptions{DNSName: cs.ServerName, Intermediates: inter})
			s.mu.Lock()
			s.fp, s.verified = discover.Fingerprint(leaf.Raw), err == nil
			s.mu.Unlock()
			return nil
		},
	}
}

func post(ctx context.Context, hc *http.Client, u string, env Envelope) (Envelope, error) {
	var out Envelope
	err := postJSON(ctx, hc, u, env, &out)
	return out, err
}

const notPinion = "the server does not take backups by code (is it Pinion, of a version that does?)"

func postJSON(ctx context.Context, hc *http.Client, u string, in, out any) error {
	raw, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return &RemoteError{Status: resp.StatusCode, Code: e.Code, Message: e.Error}
		}
		return &RemoteError{Status: resp.StatusCode, Message: notPinion}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New(notPinion)
	}
	return nil
}

// RemoteError is a refusal of the receiver.
type RemoteError struct {
	Status int
	// Code is the receiver's error code, when it gave one (CodePending,
	// CodeDeclined).
	Code    string
	Message string
}

func (e *RemoteError) Error() string { return e.Message }

// Hello asks the receiver at address who it is, with the code's keys.
func Hello(ctx context.Context, address string, k Keys) (Peer, error) {
	urls, err := candidates(address)
	if err != nil {
		return Peer{}, err
	}
	var first error
	for _, base := range urls {
		p, err := hello(ctx, base, k)
		if err == nil {
			return p, nil
		}
		var re *RemoteError
		if errors.As(err, &re) || errors.Is(err, ErrCertificate) || errors.Is(err, ErrBadCode) {
			return Peer{}, err // it answered: no other scheme to try
		}
		if first == nil {
			first = err
		}
	}
	return Peer{}, fmt.Errorf("no server answers at %s: %w", address, first)
}

func hello(ctx context.Context, base string, k Keys) (Peer, error) {
	var s seen
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: probeTLS(&s)}}
	req := HelloRequest{Nonce: NewNonce()}
	env, err := k.Seal(req, adHello)
	if err != nil {
		return Peer{}, err
	}
	out, err := post(ctx, hc, base+PathHello, env)
	if err != nil {
		return Peer{}, err
	}
	var rep HelloReply
	if err := k.Open(out, replyAD(adHello, req.Nonce), &rep); err != nil {
		return Peer{}, err
	}
	p := Peer{URL: base, Hello: rep}
	if strings.HasPrefix(base, "https://") {
		s.mu.Lock()
		fp, verified := s.fp, s.verified
		s.mu.Unlock()
		switch {
		case verified:
		case rep.FP != "" && rep.FP == fp:
			p.Pin = fp
		default:
			return Peer{}, ErrCertificate
		}
	}
	return p, nil
}

// HTTPClient returns a client for the peer: pinned to its certificate when
// it has a pin.
func (p Peer) HTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{}
	if p.Pin != "" {
		tr.TLSClientConfig = client.PinnedTLS(p.Pin)
	}
	return &http.Client{Timeout: timeout, Transport: tr}
}

// Accept asks the receiver to take the backups the request names.
func Accept(ctx context.Context, p Peer, k Keys, req AcceptRequest) (AcceptReply, error) {
	if req.Nonce == "" {
		req.Nonce = NewNonce()
	}
	env, err := k.Seal(req, adAccept)
	if err != nil {
		return AcceptReply{}, err
	}
	out, err := post(ctx, p.HTTPClient(2*time.Minute), p.URL+PathAccept, env)
	if err != nil {
		return AcceptReply{}, err
	}
	var rep AcceptReply
	if err := k.Open(out, replyAD(adAccept, req.Nonce), &rep); err != nil {
		return AcceptReply{}, err
	}
	if rep.Link == "" || rep.AccessKey == "" || rep.SecretKey == "" {
		return AcceptReply{}, errors.New("the server answered without credentials")
	}
	return rep, nil
}

// HostOf returns the host of a base URL.
func HostOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	return u.Host
}
