// SPDX-License-Identifier: MIT OR Apache-2.0

package pairing

import (
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// A backup can also be set up without a code: the sending server asks the
// receiving one (a request), both agree on keys with X25519, and both show
// a six-digit number derived from the agreement. The receiver's
// administrator compares the numbers and approves the request; a server in
// the middle would agree on other keys with each side, so the numbers
// would differ. Once approved, the sender's hello and accept go on as with
// a code, sealed with the agreed keys.

// PathRequest is where a sender asks to send its backups (not signed).
const PathRequest = Prefix + "request"

// RequestTTL is how long a request waits for approval.
const RequestTTL = 10 * time.Minute

// RequestStart opens a request.
type RequestStart struct {
	// Pub is the sender's X25519 public key (base64url).
	Pub        string `json:"pub"`
	Name       string `json:"name"`
	Version    string `json:"version,omitempty"`
	Deployment string `json:"deployment,omitempty"`
}

// RequestReply is the receiver's side of the agreement.
type RequestReply struct {
	// Req names the request on the receiver.
	Req     string `json:"req"`
	Pub     string `json:"pub"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	// Deployment identifies the receiver (its servers share it).
	Deployment string `json:"deployment,omitempty"`
	FP         string `json:"fp,omitempty"`
}

// Remote error codes of a request, in RemoteError.Code.
const (
	CodePending  = "Pending"  // the receiver's administrator has not answered yet
	CodeDeclined = "Declined" // the request was declined
)

// NewKey returns a key pair for one request.
func NewKey() (*ecdh.PrivateKey, error) { return ecdh.X25519().GenerateKey(rand.Reader) }

// PubOf returns the public key to send.
func PubOf(k *ecdh.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())
}

// Agree derives the keys and the number to compare from this side's key
// and the other side's public key. senderPub, receiverPub and fp (the
// receiver's certificate) are bound to the result, so each side shows a
// different number if any of them was changed on the way.
func Agree(priv *ecdh.PrivateKey, peerPub, senderPub, receiverPub, fp string) (Keys, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(peerPub)
	if err != nil {
		return Keys{}, "", errors.New("malformed public key")
	}
	pub, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return Keys{}, "", errors.New("malformed public key")
	}
	secret, err := priv.ECDH(pub)
	if err != nil {
		return Keys{}, "", err
	}
	transcript := sha256.Sum256([]byte("pinion backup request v1|" + senderPub + "|" + receiverPub + "|" + fp))
	id, _ := hkdf.Key(sha256.New, secret, transcript[:], "id", 8)
	enc, _ := hkdf.Key(sha256.New, secret, transcript[:], "enc", 32)
	n, _ := hkdf.Key(sha256.New, secret, transcript[:], "number", 4)
	num := binary.BigEndian.Uint32(n) % 1_000_000
	return Keys{ID: hex.EncodeToString(id), enc: enc}, fmt.Sprintf("%03d %03d", num/1000, num%1000), nil
}

// Export returns the secret part of the keys, to keep them (sealed) until
// a request is approved; KeysOf reads it back.
func (k Keys) Export() string { return base64.RawURLEncoding.EncodeToString(k.enc) }

// KeysOf returns the keys with id and an exported secret.
func KeysOf(id, secret string) (Keys, error) {
	enc, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(enc) != 32 {
		return Keys{}, errors.New("malformed key")
	}
	return Keys{ID: id, enc: enc}, nil
}

// OpenHelloWith and OpenAcceptWith decrypt requests sealed with keys
// agreed in a request (not a code).
func OpenHelloWith(k Keys, e Envelope) (HelloRequest, error) {
	var req HelloRequest
	err := k.Open(e, adHello, &req)
	return req, err
}

// OpenAcceptWith decrypts an accept request sealed with keys agreed in a
// request.
func OpenAcceptWith(k Keys, e Envelope) (AcceptRequest, error) {
	var req AcceptRequest
	err := k.Open(e, adAccept, &req)
	return req, err
}

// Pending is a request the receiver answered, waiting for approval.
type Pending struct {
	// Peer is the receiver; its Hello holds the name and version it gave.
	Peer Peer
	Req  string
	Keys Keys
	// Number is what both sides show: "482 913".
	Number     string
	Deployment string
}

// Request asks the server at address to receive backups from this one.
// The receiver's administrator still has to approve: Hello with the keys
// answers CodePending until then.
func Request(ctx context.Context, address string, start RequestStart) (Pending, error) {
	urls, err := candidates(address)
	if err != nil {
		return Pending{}, err
	}
	var first error
	for _, base := range urls {
		p, err := request(ctx, base, start)
		if err == nil {
			return p, nil
		}
		var re *RemoteError
		if errors.As(err, &re) || errors.Is(err, ErrCertificate) {
			return Pending{}, err
		}
		if first == nil {
			first = err
		}
	}
	return Pending{}, fmt.Errorf("no server answers at %s: %w", address, first)
}

func request(ctx context.Context, base string, start RequestStart) (Pending, error) {
	priv, err := NewKey()
	if err != nil {
		return Pending{}, err
	}
	start.Pub = PubOf(priv)
	var s seen
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: probeTLS(&s)}}
	var rep RequestReply
	if err := postJSON(ctx, hc, base+PathRequest, start, &rep); err != nil {
		return Pending{}, err
	}
	if rep.Req == "" || rep.Pub == "" {
		return Pending{}, errors.New("the server does not take backup requests (is it Pinion, of a version that does?)")
	}
	k, num, err := Agree(priv, rep.Pub, start.Pub, rep.Pub, rep.FP)
	if err != nil {
		return Pending{}, err
	}
	p := Peer{URL: base, Hello: HelloReply{Name: rep.Name, Version: rep.Version, FP: rep.FP}}
	if strings.HasPrefix(base, "https://") {
		s.mu.Lock()
		fp, verified := s.fp, s.verified
		s.mu.Unlock()
		switch {
		case verified:
		case rep.FP != "" && rep.FP == fp:
			p.Pin = fp
		default:
			return Pending{}, ErrCertificate
		}
	}
	return Pending{Peer: p, Req: rep.Req, Keys: k, Number: num, Deployment: rep.Deployment}, nil
}
