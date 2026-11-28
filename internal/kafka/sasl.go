// SPDX-License-Identifier: MIT OR Apache-2.0

package kafka

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
)

// authenticate runs SaslHandshake v1 and SaslAuthenticate v1 on a new
// connection (RFC 4616 PLAIN, RFC 5802 / RFC 7677 SCRAM).
func (p *Producer) authenticate(ctx context.Context, c *conn) error {
	var e enc
	e.str(p.cfg.Mechanism)
	resp, err := p.roundTrip(ctx, c, apiSaslHandshake, 1, e.b)
	if err != nil {
		return err
	}
	d := &dec{b: resp}
	if code := d.i16(); code != 0 {
		var mechs []string
		for i, n := 0, d.arr(); i < n; i++ {
			mechs = append(mechs, d.str())
		}
		return fmt.Errorf("%w (broker offers %v)", &Error{Code: code, Op: "SASL handshake"}, mechs)
	}
	send := func(b []byte) ([]byte, error) {
		var e enc
		e.bytes(b)
		resp, err := p.roundTrip(ctx, c, apiSaslAuthenticate, 1, e.b)
		if err != nil {
			return nil, err
		}
		d := &dec{b: resp}
		code := d.i16()
		msg := d.str()
		out := d.bytes()
		if code != 0 {
			return nil, fmt.Errorf("%w: %s", &Error{Code: code, Op: "SASL authenticate"}, msg)
		}
		return out, d.err
	}
	switch p.cfg.Mechanism {
	case "PLAIN":
		_, err := send([]byte("\x00" + p.cfg.Username + "\x00" + p.cfg.Password))
		return err
	case "SCRAM-SHA-256":
		return scram(sha256.New, p.cfg.Username, p.cfg.Password, send)
	case "SCRAM-SHA-512":
		return scram(sha512.New, p.cfg.Username, p.cfg.Password, send)
	}
	return fmt.Errorf("kafka: unsupported SASL mechanism %q", p.cfg.Mechanism)
}

func scramEscape(s string) string {
	return strings.NewReplacer("=", "=3D", ",", "=2C").Replace(s)
}

func hmacSum(h func() hash.Hash, key, msg []byte) []byte {
	m := hmac.New(h, key)
	m.Write(msg)
	return m.Sum(nil)
}

// scramNonce returns the client nonce (replaced in tests).
var scramNonce = func() string {
	var nb [18]byte
	rand.Read(nb[:])
	return base64.RawStdEncoding.EncodeToString(nb[:])
}

// scram performs a SCRAM exchange through send.
func scram(h func() hash.Hash, user, pass string, send func([]byte) ([]byte, error)) error {
	nonce := scramNonce()
	first := "n=" + scramEscape(user) + ",r=" + nonce
	srv, err := send([]byte("n,," + first))
	if err != nil {
		return err
	}
	attrs := map[string]string{}
	for _, f := range strings.Split(string(srv), ",") {
		if k, v, ok := strings.Cut(f, "="); ok {
			attrs[k] = v
		}
	}
	rnonce, salt64, iters := attrs["r"], attrs["s"], attrs["i"]
	if !strings.HasPrefix(rnonce, nonce) || salt64 == "" || iters == "" {
		return errors.New("kafka: malformed SCRAM server message")
	}
	salt, err := base64.StdEncoding.DecodeString(salt64)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(iters)
	if err != nil || n < 1 {
		return errors.New("kafka: invalid SCRAM iteration count")
	}
	salted, err := pbkdf2.Key(h, pass, salt, n, h().Size())
	if err != nil {
		return err
	}
	clientKey := hmacSum(h, salted, []byte("Client Key"))
	sk := h()
	sk.Write(clientKey)
	stored := sk.Sum(nil)
	final := "c=biws,r=" + rnonce
	auth := first + "," + string(srv) + "," + final
	sig := hmacSum(h, stored, []byte(auth))
	proof := make([]byte, len(clientKey))
	for i := range proof {
		proof[i] = clientKey[i] ^ sig[i]
	}
	resp, err := send([]byte(final + ",p=" + base64.StdEncoding.EncodeToString(proof)))
	if err != nil {
		return err
	}
	serverKey := hmacSum(h, salted, []byte("Server Key"))
	want := "v=" + base64.StdEncoding.EncodeToString(hmacSum(h, serverKey, []byte(auth)))
	if !hmac.Equal(resp, []byte(want)) {
		return errors.New("kafka: the broker's SCRAM signature is invalid")
	}
	return nil
}
