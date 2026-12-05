// SPDX-License-Identifier: MIT OR Apache-2.0

// Package discover lets a cluster find new servers on its network and add
// them without copying a token around.
//
// A new server that runs `pinion join` without a token waits to be added: it
// serves a small HTTPS pairing endpoint with a self-signed certificate and
// announces itself on the LAN (UDP multicast and broadcast). The nodes of a
// cluster listen to these announcements and list the servers in the
// Console. To add one, an administrator enters the 6-digit code the new
// server shows: the code is derived from the fingerprint of the new
// server's certificate, so a node that reaches another machine (an
// impostor, or a man in the middle) sees a code that does not match. The
// node then delivers a join token over TLS pinned to that fingerprint, with
// an HMAC keyed by the code, and the new server joins as with `pinion join
// TOKEN`.
package discover

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Group and Port are where the announcements go (UDP).
const (
	Group = "239.255.80.73"
	Port  = 9078
)

// Paths of the pairing endpoint a waiting server serves.
const (
	PathHello = "/pinion/pair/v1/hello"
	PathAdopt = "/pinion/pair/v1/adopt"
)

// Beacon is what a waiting server tells about itself.
type Beacon struct {
	V  int    `json:"v"`  // 1
	ID string `json:"id"` // stable per server (its key)
	// URL is where its pairing endpoint (and later the node) answers:
	// https://IP:PORT.
	URL string `json:"url"`
	// FP is the SHA-256 of its certificate (hex).
	FP      string   `json:"fp"`
	Name    string   `json:"name"`             // host name
	Drives  []string `json:"drives,omitempty"` // drive paths it offers
	Version string   `json:"version"`
}

// Encode returns the beacon as sent on the network.
func (b Beacon) Encode() []byte {
	raw, _ := json.Marshal(struct {
		P string `json:"pinion"`
		Beacon
	}{"pair", b})
	return raw
}

// Decode parses an announcement; it reports false for anything else.
func Decode(raw []byte) (Beacon, bool) {
	var m struct {
		P string `json:"pinion"`
		Beacon
	}
	if json.Unmarshal(raw, &m) != nil || m.P != "pair" || m.V != 1 || m.ID == "" || m.FP == "" ||
		!strings.HasPrefix(m.URL, "https://") {
		return Beacon{}, false
	}
	return m.Beacon, true
}

// Code is the 6-digit code of the server with certificate fingerprint fp.
func Code(fp string) string {
	s := sha256.Sum256([]byte("pinion pairing code\x00" + strings.ToLower(fp)))
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(s[:8])%1000000)
}

// FormatCode writes a code as two groups of three digits ("482 913").
func FormatCode(c string) string {
	if len(c) != 6 {
		return c
	}
	return c[:3] + " " + c[3:]
}

// NormalizeCode keeps the digits of a code typed by a person.
func NormalizeCode(c string) string {
	var b strings.Builder
	for _, r := range c {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Adopt is the request that adds a waiting server: a join token, and an HMAC
// of it keyed by the server's code.
type Adopt struct {
	Token string `json:"token"`
	MAC   string `json:"mac"`
}

// NewAdopt signs token with code.
func NewAdopt(token, code string) Adopt {
	return Adopt{Token: token, MAC: mac(token, code)}
}

// Verify checks the HMAC of an adopt request against the server's code.
func (a Adopt) Verify(code string) error {
	if a.Token == "" || !hmac.Equal([]byte(a.MAC), []byte(mac(a.Token, code))) {
		return ErrBadCode
	}
	return nil
}

func mac(token, code string) string {
	h := hmac.New(sha256.New, []byte("pinion pairing\x00"+code))
	h.Write([]byte(token))
	return hex.EncodeToString(h.Sum(nil))
}

// ErrBadCode reports a code that does not match the server.
var ErrBadCode = errors.New("the code does not match this server")
