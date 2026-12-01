// SPDX-License-Identifier: MIT OR Apache-2.0

package pgwire

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// SCRAM-SHA-256 without channel binding (RFC 5802, RFC 7677), adapted from
// internal/kafka/sasl.go to the step-wise SASL messages of PostgreSQL.

// scramNonce returns the client nonce (replaced in tests).
var scramNonce = func() string {
	var nb [18]byte
	rand.Read(nb[:])
	return base64.RawStdEncoding.EncodeToString(nb[:])
}

type scramClient struct {
	pass      string
	nonce     string
	first     string // client-first-message-bare
	serverSig []byte // expected ServerSignature
	verified  bool
}

func scramEscape(s string) string {
	return strings.NewReplacer("=", "=3D", ",", "=2C").Replace(s)
}

func hmacSum(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

// newSCRAM starts an exchange. PostgreSQL ignores the SCRAM user name (the
// startup user counts), so callers pass "".
func newSCRAM(user, pass string) *scramClient {
	s := &scramClient{pass: pass, nonce: scramNonce()}
	s.first = "n=" + scramEscape(user) + ",r=" + s.nonce
	return s
}

// clientFirst returns the client-first-message ("n,," = no channel binding).
func (s *scramClient) clientFirst() []byte { return []byte("n,," + s.first) }

// clientFinal answers the server-first-message.
func (s *scramClient) clientFinal(srv []byte) ([]byte, error) {
	attrs := map[string]string{}
	for _, f := range strings.Split(string(srv), ",") {
		if k, v, ok := strings.Cut(f, "="); ok {
			attrs[k] = v
		}
	}
	if e := attrs["e"]; e != "" {
		return nil, errors.New("postgres: SCRAM error from server: " + e)
	}
	if _, ok := attrs["m"]; ok {
		return nil, errors.New("postgres: SCRAM server requires an unsupported extension")
	}
	rnonce, salt64, iters := attrs["r"], attrs["s"], attrs["i"]
	if !strings.HasPrefix(rnonce, s.nonce) || len(rnonce) == len(s.nonce) || salt64 == "" || iters == "" {
		return nil, errors.New("postgres: malformed SCRAM server-first message")
	}
	salt, err := base64.StdEncoding.DecodeString(salt64)
	if err != nil {
		return nil, errors.New("postgres: malformed SCRAM salt")
	}
	n, err := strconv.Atoi(iters)
	if err != nil || n < 1 {
		return nil, errors.New("postgres: invalid SCRAM iteration count")
	}
	salted, err := pbkdf2.Key(sha256.New, s.pass, salt, n, sha256.Size)
	if err != nil {
		return nil, err
	}
	clientKey := hmacSum(salted, []byte("Client Key"))
	stored := sha256.Sum256(clientKey)
	final := "c=biws,r=" + rnonce
	auth := s.first + "," + string(srv) + "," + final
	sig := hmacSum(stored[:], []byte(auth))
	proof := make([]byte, len(clientKey))
	for i := range proof {
		proof[i] = clientKey[i] ^ sig[i]
	}
	s.serverSig = hmacSum(hmacSum(salted, []byte("Server Key")), []byte(auth))
	return []byte(final + ",p=" + base64.StdEncoding.EncodeToString(proof)), nil
}

// verify checks the server-final-message.
func (s *scramClient) verify(srv []byte) error {
	msg := string(srv)
	if e, ok := strings.CutPrefix(msg, "e="); ok {
		return errors.New("postgres: SCRAM error from server: " + e)
	}
	if s.serverSig == nil {
		return errors.New("postgres: SCRAM server-final message arrived out of order")
	}
	v, _, _ := strings.Cut(msg, ",")
	want := "v=" + base64.StdEncoding.EncodeToString(s.serverSig)
	if !hmac.Equal([]byte(v), []byte(want)) {
		return errors.New("postgres: the server's SCRAM signature is invalid (wrong server or man in the middle)")
	}
	s.verified = true
	return nil
}
