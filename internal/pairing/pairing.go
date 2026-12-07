// SPDX-License-Identifier: MIT OR Apache-2.0

// Package pairing sets up a backup between two Pinion servers with a code
// instead of keys.
//
// The server that receives the backups shows a receiving code: 16 random
// characters (80 bits), valid for 15 minutes and once. An administrator
// enters it on the server that sends. Every message between the two is
// encrypted and authenticated with keys derived from the code (HKDF-SHA256,
// AES-256-GCM), so the credentials the receiver creates cannot be read or
// forged on the way, even over plain HTTP, and a recorded exchange does not
// reveal the code. The receiver also states the fingerprint of its TLS
// certificate in these messages: the sender pins it, so a self-signed
// certificate needs no CA setup and a man in the middle is noticed.
//
// On a LAN the sender finds the receiver from the code alone: it asks on
// the network (UDP multicast and broadcast) who holds the code's ID, and the
// receiver answers with its address.
package pairing

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Paths of the pairing endpoints on the receiver's S3 port. Hello and Accept
// are not signed (the code authenticates them); Buckets and Link are signed
// with the credentials of the backup link.
const (
	Prefix      = "/pinion/pair/v1/backup/"
	PathHello   = Prefix + "hello"
	PathAccept  = Prefix + "accept"
	PathBuckets = Prefix + "buckets"
	PathLink    = Prefix + "link"
)

// TTL is how long a receiving code is valid; MaxFailures wrong attempts
// (messages that do not open with the code) discard it.
const (
	TTL         = 15 * time.Minute
	MaxFailures = 5
)

// Errors of the receiver.
var (
	ErrNoCode  = errors.New("no receiving code is active on this server, or it expired: show a new one")
	ErrBadCode = errors.New("the code does not match the receiving code of this server")
	ErrReplay  = errors.New("this message was received already")
)

// crockford is Crockford's base32 alphabet: no I, L, O or U.
var crockford = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// CodeLen is the length of a code without separators.
const CodeLen = 16

// NewCode returns a random code (normalized: 16 characters, no separators).
func NewCode() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return crockford.EncodeToString(b[:])
}

// Format groups a code by four characters: K7QM-2XRD-9FPA-HT3W.
func Format(code string) string {
	var parts []string
	for i := 0; i < len(code); i += 4 {
		parts = append(parts, code[i:min(i+4, len(code))])
	}
	return strings.Join(parts, "-")
}

// Normalize reads a code as typed: separators, spaces and case are ignored,
// and the letters O, I and L are read as the digits they look like.
func Normalize(s string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch {
		case r == '-' || r == ' ' || r == '\t':
			continue
		case r == 'O':
			r = '0'
		case r == 'I' || r == 'L':
			r = '1'
		}
		b.WriteRune(r)
	}
	code := b.String()
	if len(code) != CodeLen {
		return "", false
	}
	if _, err := crockford.DecodeString(code); err != nil {
		return "", false
	}
	return code, true
}

// Parse reads what an administrator entered: the code, optionally with the
// receiver's address (http://host:port, host:port or an IP), in any order.
func Parse(input string) (address, code string, err error) {
	var rest []string
	for _, f := range strings.Fields(input) {
		switch {
		case strings.ContainsAny(f, ".:/[]"): // a code has none of these
			if address != "" {
				return "", "", errors.New("enter one address")
			}
			address = f
		default:
			rest = append(rest, f)
		}
	}
	c, ok := Normalize(strings.Join(rest, ""))
	if !ok {
		return "", "", errors.New("the receiving code has 16 letters and digits, like K7QM-2XRD-9FPA-HT3W")
	}
	return address, c, nil
}

// Keys are derived from a code.
type Keys struct {
	// ID names the code on the network without revealing it.
	ID  string
	enc []byte
}

const salt = "pinion backup pairing v1"

// Derive returns the keys of a normalized code.
func Derive(code string) Keys {
	id, _ := hkdf.Key(sha256.New, []byte(code), []byte(salt), "id", 8)
	enc, _ := hkdf.Key(sha256.New, []byte(code), []byte(salt), "enc", 32)
	return Keys{ID: hex.EncodeToString(id), enc: enc}
}

func (k Keys) aead() cipher.AEAD {
	block, _ := aes.NewCipher(k.enc)
	gcm, _ := cipher.NewGCM(block)
	return gcm
}

// Envelope is a message on the wire.
type Envelope struct {
	ID  string `json:"id"`
	Box string `json:"box"`
}

// Seal encrypts v for the purpose ad (bound to the message, so a message
// cannot be replayed as another kind).
func (k Keys) Seal(v any, ad string) (Envelope, error) {
	pt, err := json.Marshal(v)
	if err != nil {
		return Envelope{}, err
	}
	gcm := k.aead()
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return Envelope{ID: k.ID, Box: base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, pt, []byte(ad)))}, nil
}

// Open decrypts an envelope sealed for ad into v.
func (k Keys) Open(e Envelope, ad string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(e.Box)
	gcm := k.aead()
	if err != nil || e.ID != k.ID || len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return ErrBadCode
	}
	pt, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(ad))
	if err != nil {
		return ErrBadCode
	}
	if err := json.Unmarshal(pt, v); err != nil {
		return fmt.Errorf("malformed pairing message: %w", err)
	}
	return nil
}

// Purposes of the messages (the additional data of each seal). A reply is
// bound to the nonce of its request.
const (
	adHello  = "hello"
	adAccept = "accept"
)

func replyAD(kind, nonce string) string { return kind + "-reply:" + nonce }

// NewNonce returns a random request nonce.
func NewNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// HelloRequest asks the receiver who it is (the code is not used up).
type HelloRequest struct {
	Nonce string `json:"nonce"`
}

// HelloReply describes the receiver.
type HelloReply struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// FP is the SHA-256 (hex) of the receiver's TLS certificate ("" over
	// HTTP).
	FP string `json:"fp,omitempty"`
	// Deployment identifies the receiver (its servers share it).
	Deployment string `json:"deployment,omitempty"`
}

// AcceptRequest asks the receiver to take backups of these buckets.
type AcceptRequest struct {
	Nonce string `json:"nonce"`
	// Source names the sending server (its host name).
	Source string `json:"source"`
	// Deployment identifies the sender.
	Deployment string   `json:"deployment,omitempty"`
	Buckets    []string `json:"buckets"`
	// Deletes: deletions are sent too (delete markers).
	Deletes bool `json:"deletes,omitempty"`
}

// AcceptReply holds what the sender needs: the credentials of the link and
// where each bucket goes.
type AcceptReply struct {
	Link      string `json:"link"`
	Name      string `json:"name"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
	Region    string `json:"region"`
	FP        string `json:"fp,omitempty"`
	// Buckets maps each source bucket to its bucket on the receiver.
	Buckets map[string]string `json:"buckets"`
}

// ---------------------------------------------------------------- receiver

// Codes holds the receiving code of a server: one at a time.
type Codes struct {
	mu  sync.Mutex
	cur *active
	// Now is the clock (tests).
	Now func() time.Time
}

type active struct {
	code     string
	keys     Keys
	expires  time.Time
	failures int
	nonces   map[string]bool
}

func (c *Codes) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// New replaces the receiving code with a new one.
func (c *Codes) New() (code string, expires time.Time) {
	code = NewCode()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = &active{code: code, keys: Derive(code), expires: c.now().Add(TTL), nonces: map[string]bool{}}
	return code, c.cur.expires
}

// Current returns the active code.
func (c *Codes) Current() (code string, keys Keys, expires time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a := c.activeLocked(); a != nil {
		return a.code, a.keys, a.expires, true
	}
	return "", Keys{}, time.Time{}, false
}

// Cancel discards the active code.
func (c *Codes) Cancel() {
	c.mu.Lock()
	c.cur = nil
	c.mu.Unlock()
}

func (c *Codes) activeLocked() *active {
	if c.cur != nil && !c.now().Before(c.cur.expires) {
		c.cur = nil
	}
	return c.cur
}

// open decrypts a request with the active code. A message that does not
// open counts as a wrong attempt; MaxFailures of them discard the code. A
// nonce is accepted once.
func (c *Codes) open(e Envelope, ad string, v any, nonce func() string) (Keys, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.activeLocked()
	if a == nil {
		return Keys{}, ErrNoCode
	}
	if err := a.keys.Open(e, ad, v); err != nil {
		if errors.Is(err, ErrBadCode) {
			if a.failures++; a.failures >= MaxFailures {
				c.cur = nil
			}
		}
		return Keys{}, err
	}
	n := nonce()
	if n == "" || a.nonces[n] {
		return Keys{}, ErrReplay
	}
	a.nonces[n] = true
	return a.keys, nil
}

// OpenHello decrypts a hello request.
func (c *Codes) OpenHello(e Envelope) (HelloRequest, Keys, error) {
	var req HelloRequest
	k, err := c.open(e, adHello, &req, func() string { return req.Nonce })
	return req, k, err
}

// OpenAccept decrypts an accept request. The caller uses the code up with
// Consume once the link exists.
func (c *Codes) OpenAccept(e Envelope) (AcceptRequest, Keys, error) {
	var req AcceptRequest
	k, err := c.open(e, adAccept, &req, func() string { return req.Nonce })
	return req, k, err
}

// Consume discards the code if it is still the one with keys k.
func (c *Codes) Consume(k Keys) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur != nil && c.cur.keys.ID == k.ID {
		c.cur = nil
	}
}

// SealHelloReply and SealAcceptReply encrypt the replies to a request.
func SealHelloReply(k Keys, req HelloRequest, rep HelloReply) (Envelope, error) {
	return k.Seal(rep, replyAD(adHello, req.Nonce))
}

// SealAcceptReply encrypts the reply to an accept request.
func SealAcceptReply(k Keys, req AcceptRequest, rep AcceptReply) (Envelope, error) {
	return k.Seal(rep, replyAD(adAccept, req.Nonce))
}
