// SPDX-License-Identifier: MIT OR Apache-2.0

package iam

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/s3err"
)

// Temporary credentials (STS) are stateless: the secret key is derived from
// the access key with a key known only to the servers (derived from the root
// secret), and the session token is an AES-GCM sealed description of the
// session. Every node of a cluster can verify them without shared state;
// changing the root password revokes all of them.

// STSPrefix starts the access key of temporary credentials.
const STSPrefix = "PTS"

// Session describes temporary credentials.
type Session struct {
	V         int       `json:"v"`
	AccessKey string    `json:"ak"`
	Expires   time.Time `json:"exp"`
	// Parent is the access key that called AssumeRole (its rights are
	// checked on every request); empty for web identity sessions.
	Parent string `json:"parent,omitempty"`
	// Policies are named policies granted to a web identity session.
	Policies []string `json:"policies,omitempty"`
	// Policy is an inline session policy that further restricts the session.
	Policy json.RawMessage `json:"policy,omitempty"`
	// Subject and Issuer identify the web identity.
	Subject string `json:"sub,omitempty"`
	Issuer  string `json:"iss,omitempty"`
	Name    string `json:"name,omitempty"`
}

func (s *Store) stsKey(purpose string) []byte {
	k, _ := hkdf.Key(sha256.New, []byte(s.rootSK), nil, "pinion-sts-v1:"+purpose, 32)
	return k
}

func (s *Store) stsSecret(ak string) string {
	m := hmac.New(sha256.New, s.stsKey("secret"))
	m.Write([]byte(ak))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))[:40]
}

// IssueSession creates temporary credentials for sess (AccessKey and
// Expires are filled in).
func (s *Store) IssueSession(sess Session, d time.Duration) (Session, string, string, error) {
	var b [12]byte
	rand.Read(b[:])
	sess.V = 1
	sess.AccessKey = STSPrefix + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:])[:17]
	sess.Expires = s.now().Add(d).UTC().Truncate(time.Second)
	if len(sess.Policy) > 0 {
		if _, err := Parse(sess.Policy); err != nil {
			return Session{}, "", "", fmt.Errorf("%w: session policy: %v", ErrInvalid, err)
		}
	}
	pt, err := json.Marshal(sess)
	if err != nil {
		return Session{}, "", "", err
	}
	block, _ := aes.NewCipher(s.stsKey("token"))
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	token := base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, pt, []byte(sess.AccessKey)))
	return sess, s.stsSecret(sess.AccessKey), token, nil
}

var (
	errBadToken     = s3err.InvalidToken
	errExpiredToken = s3err.ExpiredToken
)

// OpenSession validates a session token for an access key.
func (s *Store) OpenSession(ak, token string) (Session, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	block, _ := aes.NewCipher(s.stsKey("token"))
	gcm, _ := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return Session{}, errBadToken
	}
	pt, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(ak))
	if err != nil {
		return Session{}, errBadToken
	}
	var sess Session
	if err := json.Unmarshal(pt, &sess); err != nil || sess.AccessKey != ak {
		return Session{}, errBadToken
	}
	if !s.now().Before(sess.Expires) {
		return Session{}, errExpiredToken
	}
	return sess, nil
}

// stsLookup returns the credentials of a temporary access key.
func (s *Store) stsLookup(ak string) (auth.Credentials, bool) {
	if !strings.HasPrefix(ak, STSPrefix) || len(ak) != len(STSPrefix)+17 {
		return auth.Credentials{}, false
	}
	return auth.Credentials{AccessKey: ak, SecretKey: s.stsSecret(ak), Session: func(token string) error {
		_, err := s.OpenSession(ak, token)
		return err
	}}, true
}

// ErrSessionParent reports that the user who created a session can no
// longer use it (disabled or removed).
var ErrSessionParent = errors.New("the user who created these temporary credentials is no longer valid")

// SessionIdentity resolves the identity of temporary credentials.
func (s *Store) SessionIdentity(ak, token string) (Identity, error) {
	sess, err := s.OpenSession(ak, token)
	if err != nil {
		return Identity{}, err
	}
	var id Identity
	if sess.Parent != "" {
		parent, ok := s.Identity(sess.Parent)
		if !ok {
			return Identity{}, ErrSessionParent
		}
		id = parent
	} else {
		s.mu.RLock()
		id = Identity{Username: sess.Name}
		for _, n := range sess.Policies {
			if p := s.parsed[n]; p != nil {
				id.policies = append(id.policies, p)
			}
		}
		s.mu.RUnlock()
	}
	id.AccessKey = ak
	id.Root = false // a session never carries root's unconditional rights
	if len(sess.Policy) > 0 {
		if p, err := Parse(sess.Policy); err == nil {
			id.sessions = append(id.sessions, p)
		}
	}
	return id, nil
}

// PolicyExists reports whether a named (or built-in) policy exists.
func (s *Store) PolicyExists(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.parsed[name] != nil
}
