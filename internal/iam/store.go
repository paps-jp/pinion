// SPDX-License-Identifier: MIT OR Apache-2.0

package iam

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
)

// Status values.
const (
	StatusEnabled  = "enabled"
	StatusDisabled = "disabled"
)

// Errors returned by the store.
var (
	ErrNotFound      = errors.New("not found")
	ErrExists        = errors.New("already exists")
	ErrInvalid       = errors.New("invalid")
	ErrPolicyInUse   = errors.New("policy is attached")
	ErrBuiltinPolicy = errors.New("built-in policies cannot be changed")
	ErrDecrypt       = errors.New("IAM data cannot be decrypted with the current root password; " +
		"start once with PINION_ROOT_PASSWORD_OLD set to the previous root password to re-encrypt it")
)

// User is an IAM user. Its name is its access key (as in MinIO).
type User struct {
	AccessKey string    `json:"accessKey"`
	SecretKey string    `json:"secretKey,omitempty"`
	Status    string    `json:"status"`
	Policies  []string  `json:"policies"`
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
}

// Group is a set of users sharing policies.
type Group struct {
	Name     string    `json:"name"`
	Members  []string  `json:"members"`
	Policies []string  `json:"policies"`
	Status   string    `json:"status"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
}

// ServiceAccount is a long- or short-lived key pair owned by a parent user
// (or root). An optional inline policy further restricts the parent's rights.
type ServiceAccount struct {
	AccessKey   string          `json:"accessKey"`
	SecretKey   string          `json:"secretKey,omitempty"`
	Parent      string          `json:"parent"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Policy      json.RawMessage `json:"policy,omitempty"`
	Expiration  *time.Time      `json:"expiration,omitempty"`
	Status      string          `json:"status"`
	Created     time.Time       `json:"created"`
}

// NamedPolicy is a stored policy document.
type NamedPolicy struct {
	Name     string          `json:"name"`
	Document json.RawMessage `json:"document"`
	Builtin  bool            `json:"builtin,omitempty"`
	Created  time.Time       `json:"created,omitempty"`
	Updated  time.Time       `json:"updated,omitempty"`
}

// State is the persisted IAM data.
type State struct {
	V               int                        `json:"v"`
	Users           map[string]*User           `json:"users"`
	Groups          map[string]*Group          `json:"groups"`
	Policies        map[string]*NamedPolicy    `json:"policies"`
	ServiceAccounts map[string]*ServiceAccount `json:"serviceAccounts"`
	// Rev increases on every save; with mirrored copies the highest wins.
	Rev int64 `json:"rev,omitempty"`
}

func emptyState() State {
	return State{V: 1, Users: map[string]*User{}, Groups: map[string]*Group{},
		Policies: map[string]*NamedPolicy{}, ServiceAccounts: map[string]*ServiceAccount{}}
}

// Store holds IAM data, persisted encrypted under the root secret.
type Store struct {
	mu      sync.RWMutex
	path    string
	mirrors []string
	onSave  func(sealed []byte, rev int64)
	rootAK  string
	rootSK  string
	st      State
	parsed  map[string]*Policy
	now     func() time.Time
}

var _ auth.CredentialProvider = (*Store)(nil)

// Options configures Open.
type Options struct {
	Path string // file to persist to; empty keeps state in memory
	// Mirrors are extra copies (one per drive of an erasure pool). Every
	// save writes all copies; Open uses the newest readable one.
	Mirrors []string
	// OnSave receives the sealed state after every change (multi-node
	// deployments forward it to the other nodes). It must not block.
	OnSave        func(sealed []byte, rev int64)
	RootAccessKey string
	RootSecretKey string
	OldRootSecret string // previous root secret, to re-encrypt after a change
	Now           func() time.Time
}

// Open loads (or creates) the store.
func Open(o Options) (*Store, error) {
	s := &Store{path: o.Path, mirrors: o.Mirrors, onSave: o.OnSave, rootAK: o.RootAccessKey, rootSK: o.RootSecretKey, st: emptyState(), now: o.Now}
	if s.now == nil {
		s.now = time.Now
	}
	if o.Path != "" {
		found, reencrypt := false, false
		var firstErr error
		for _, p := range append([]string{o.Path}, o.Mirrors...) {
			raw, err := os.ReadFile(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			st, err := decrypt(raw, o.RootSecretKey)
			old := false
			if errors.Is(err, ErrDecrypt) && o.OldRootSecret != "" {
				st, err = decrypt(raw, o.OldRootSecret)
				old = err == nil
			}
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if !found || st.Rev > s.st.Rev {
				s.st, reencrypt = st, old
			}
			found = true
		}
		if !found && firstErr != nil {
			return nil, firstErr
		}
		if found && (reencrypt || len(o.Mirrors) > 0) {
			// Re-encrypt after a root password change, and bring stale
			// mirrors (e.g. a replaced drive) up to date.
			if err := s.saveLocked(); err != nil {
				return nil, err
			}
		}
	}
	if err := s.reparseLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// ---------------------------------------------------------------- encryption

type sealed struct {
	V          int    `json:"v"`
	KDF        string `json:"kdf"`
	Alg        string `json:"alg"`
	Salt       []byte `json:"salt"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

const sealInfo = "pinion-iam-v1"

func deriveKey(secret string, salt []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(secret), salt, sealInfo, 32)
}

// Seal encrypts plaintext with a key derived from secret (AES-256-GCM).
func Seal(plaintext []byte, secret string) ([]byte, error) {
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	key, err := deriveKey(secret, salt)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	ct := gcm.Seal(nil, nonce, plaintext, []byte(sealInfo))
	return json.Marshal(sealed{V: 1, KDF: "hkdf-sha256", Alg: "aes-256-gcm", Salt: salt, Nonce: nonce, Ciphertext: ct})
}

// Open decrypts data produced by Seal.
func OpenSealed(raw []byte, secret string) ([]byte, error) {
	var s sealed
	if err := json.Unmarshal(raw, &s); err != nil || s.V != 1 {
		return nil, fmt.Errorf("unrecognized encrypted file format")
	}
	key, err := deriveKey(secret, s.Salt)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, s.Nonce, s.Ciphertext, []byte(sealInfo))
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}

func decrypt(raw []byte, secret string) (State, error) {
	pt, err := OpenSealed(raw, secret)
	if err != nil {
		return State{}, err
	}
	st := emptyState()
	if err := json.Unmarshal(pt, &st); err != nil {
		return State{}, fmt.Errorf("corrupt IAM data: %w", err)
	}
	if st.V > 1 {
		return State{}, fmt.Errorf("IAM data version %d is newer than this build supports", st.V)
	}
	fill(&st)
	return st, nil
}

func fill(st *State) {
	if st.Users == nil {
		st.Users = map[string]*User{}
	}
	if st.Groups == nil {
		st.Groups = map[string]*Group{}
	}
	if st.Policies == nil {
		st.Policies = map[string]*NamedPolicy{}
	}
	if st.ServiceAccounts == nil {
		st.ServiceAccounts = map[string]*ServiceAccount{}
	}
}

func (s *Store) saveLocked() error {
	if err := s.reparseLocked(); err != nil {
		return err
	}
	if s.path == "" {
		return nil
	}
	s.st.Rev++
	pt, err := json.Marshal(s.st)
	if err != nil {
		return err
	}
	ct, err := Seal(pt, s.rootSK)
	if err != nil {
		return err
	}
	if s.onSave != nil {
		s.onSave(ct, s.st.Rev)
	}
	return s.persistLocked(ct)
}

// persistLocked writes the sealed state to every copy.
func (s *Store) persistLocked(ct []byte) error {
	var firstErr error
	ok := 0
	for _, p := range append([]string{s.path}, s.mirrors...) {
		if err := writeSealed(p, ct); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		ok++
	}
	if ok == 0 || len(s.mirrors) == 0 && firstErr != nil {
		return firstErr
	}
	return nil
}

// Sealed returns the current state encrypted under the root secret, as
// stored on disk, and its revision.
func (s *Store) Sealed() ([]byte, int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pt, err := json.Marshal(s.st)
	if err != nil {
		return nil, 0, err
	}
	ct, err := Seal(pt, s.rootSK)
	return ct, s.st.Rev, err
}

// ImportSealed replaces the state with a sealed state from another node when
// its revision is newer, or always with force (the committed state of the
// cluster's replicated log wins over local changes). It reports whether the
// state was replaced.
func (s *Store) ImportSealed(sealed []byte, force bool) (bool, error) {
	st, err := decrypt(sealed, s.rootSK)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !force && st.Rev <= s.st.Rev {
		return false, nil
	}
	st.Rev = max(st.Rev, s.st.Rev)
	old := s.st
	s.st = st
	if err := s.reparseLocked(); err != nil {
		s.st = old
		return false, err
	}
	if s.path != "" {
		if err := s.persistLocked(sealed); err != nil {
			return true, err
		}
	}
	return true, nil
}

func writeSealed(path string, ct []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, ct, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) reparseLocked() error {
	parsed := map[string]*Policy{}
	for name, raw := range builtinPolicies {
		parsed[name] = MustParse(raw)
	}
	for name, p := range s.st.Policies {
		pp, err := Parse(p.Document)
		if err != nil {
			return fmt.Errorf("stored policy %q: %w", name, err)
		}
		parsed[name] = pp
	}
	s.parsed = parsed
	return nil
}

// ---------------------------------------------------------------- credentials

// Lookup implements auth.CredentialProvider.
func (s *Store) Lookup(ak string) (auth.Credentials, bool) {
	if c, ok := s.stsLookup(ak); ok {
		return c, true
	}
	if ak == s.rootAK {
		return auth.Credentials{AccessKey: ak, SecretKey: s.rootSK}, true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u, ok := s.st.Users[ak]; ok && u.Status == StatusEnabled {
		return auth.Credentials{AccessKey: ak, SecretKey: u.SecretKey}, true
	}
	if sa, ok := s.st.ServiceAccounts[ak]; ok && s.serviceAccountUsableLocked(sa) {
		return auth.Credentials{AccessKey: ak, SecretKey: sa.SecretKey}, true
	}
	return auth.Credentials{}, false
}

func (s *Store) serviceAccountUsableLocked(sa *ServiceAccount) bool {
	if sa.Status != StatusEnabled {
		return false
	}
	if sa.Expiration != nil && !s.now().Before(*sa.Expiration) {
		return false
	}
	if sa.Parent == s.rootAK {
		return true
	}
	p, ok := s.st.Users[sa.Parent]
	return ok && p.Status == StatusEnabled
}

// Identity describes an authenticated principal.
type Identity struct {
	AccessKey string
	Root      bool
	// Username is the user name (for service accounts: the parent's).
	Username string
	Groups   []string
	policies []*Policy
	// sessions restrict a service account or an STS session; every one of
	// them must allow a request (none = the parent's rights).
	sessions []*Policy
	// unrestricted is set for root and for service accounts of root.
	unrestricted bool
}

// Anonymous is the identity of unsigned requests.
var Anonymous = Identity{AccessKey: "*", Username: "*"}

// Identity resolves an access key returned by the signature verifier.
func (s *Store) Identity(ak string) (Identity, bool) {
	if ak == s.rootAK {
		return Identity{AccessKey: ak, Root: true, Username: ak, unrestricted: true}, true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u, ok := s.st.Users[ak]; ok && u.Status == StatusEnabled {
		return s.userIdentityLocked(u), true
	}
	if sa, ok := s.st.ServiceAccounts[ak]; ok && s.serviceAccountUsableLocked(sa) {
		var id Identity
		if sa.Parent == s.rootAK {
			id = Identity{Username: sa.Parent, unrestricted: true}
		} else {
			id = s.userIdentityLocked(s.st.Users[sa.Parent])
		}
		id.AccessKey = ak
		if len(sa.Policy) > 0 {
			if p, err := Parse(sa.Policy); err == nil {
				id.sessions = append(id.sessions, p)
			}
		}
		return id, true
	}
	return Identity{}, false
}

func (s *Store) userIdentityLocked(u *User) Identity {
	id := Identity{AccessKey: u.AccessKey, Username: u.AccessKey}
	seen := map[string]bool{}
	add := func(names []string) {
		for _, n := range names {
			if p := s.parsed[n]; p != nil && !seen[n] {
				seen[n] = true
				id.policies = append(id.policies, p)
			}
		}
	}
	add(u.Policies)
	for _, g := range s.sortedGroupsLocked() {
		if g.Status != StatusEnabled || !contains(g.Members, u.AccessKey) {
			continue
		}
		id.Groups = append(id.Groups, g.Name)
		add(g.Policies)
	}
	return id
}

// Authorize evaluates the identity's own policies. Bucket policies are
// evaluated by the caller and combined with this decision.
func (s *Store) Authorize(id Identity, req Request) Decision {
	if id.Root {
		return Allow
	}
	req.Vars = map[string]string{"aws:username": id.Username, "aws:userid": id.Username}
	base := Allow
	if !id.unrestricted {
		base = Evaluate(req, id.policies...)
	}
	if len(id.sessions) == 0 || base == Deny {
		return base
	}
	for _, p := range id.sessions {
		switch Evaluate(req, p) {
		case Deny:
			return Deny
		case NoMatch:
			return NoMatch
		}
	}
	return base
}

// ---------------------------------------------------------------- validation

var (
	accessKeyRe  = regexp.MustCompile(`^[A-Za-z0-9=,.@_+-]{3,128}$`)
	policyNameRe = regexp.MustCompile(`^[A-Za-z0-9_.+=,@-]{1,128}$`)
)

func validateCredentials(ak, sk string) error {
	if !accessKeyRe.MatchString(ak) {
		return fmt.Errorf("%w: access keys are 3-128 characters of letters, digits and =,.@_+-", ErrInvalid)
	}
	if len(sk) < 8 || len(sk) > 256 {
		return fmt.Errorf("%w: secret keys are 8-256 characters", ErrInvalid)
	}
	return nil
}

func (s *Store) checkPoliciesLocked(names []string) error {
	for _, n := range names {
		if s.parsed[n] == nil {
			return fmt.Errorf("%w: policy %q does not exist", ErrNotFound, n)
		}
	}
	return nil
}

func (s *Store) keyInUseLocked(ak string) bool {
	if ak == s.rootAK {
		return true
	}
	_, u := s.st.Users[ak]
	_, sa := s.st.ServiceAccounts[ak]
	return u || sa
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func dedupe(ss []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range ss {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// RandomSecret returns a random secret key.
func RandomSecret() string { return randomString(40) }

// RandomAccessKey returns a random access key.
func RandomAccessKey() string { return randomString(20) }

func randomString(n int) string {
	const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	r := make([]byte, n)
	if _, err := rand.Read(r); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = chars[int(r[i])%len(chars)]
	}
	return string(b)
}

// ---------------------------------------------------------------- users

func redactUser(u *User) User {
	c := *u
	c.SecretKey = ""
	c.Policies = append([]string{}, u.Policies...)
	return c
}

// ListUsers returns users without secrets, sorted by access key.
func (s *Store) ListUsers() []User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]User, 0, len(s.st.Users))
	for _, u := range s.st.Users {
		out = append(out, redactUser(u))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccessKey < out[j].AccessKey })
	return out
}

// GetUser returns a user without its secret.
func (s *Store) GetUser(ak string) (User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.st.Users[ak]
	if !ok {
		return User{}, fmt.Errorf("%w: user %q", ErrNotFound, ak)
	}
	return redactUser(u), nil
}

// AddUser creates a user. An empty secret is generated; the created user
// (with its secret) is returned once.
func (s *Store) AddUser(ak, sk string, policies []string) (User, error) {
	if sk == "" {
		sk = RandomSecret()
	}
	if err := validateCredentials(ak, sk); err != nil {
		return User{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keyInUseLocked(ak) {
		return User{}, fmt.Errorf("%w: access key %q", ErrExists, ak)
	}
	policies = dedupe(policies)
	if err := s.checkPoliciesLocked(policies); err != nil {
		return User{}, err
	}
	now := s.now().UTC()
	u := &User{AccessKey: ak, SecretKey: sk, Status: StatusEnabled, Policies: policies, Created: now, Updated: now}
	s.st.Users[ak] = u
	if err := s.saveLocked(); err != nil {
		delete(s.st.Users, ak)
		return User{}, err
	}
	return *u, nil
}

// UserUpdate holds optional changes.
type UserUpdate struct {
	Status    *string
	SecretKey *string
	Policies  *[]string
}

// UpdateUser applies changes to a user.
func (s *Store) UpdateUser(ak string, up UserUpdate) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.st.Users[ak]
	if !ok {
		return User{}, fmt.Errorf("%w: user %q", ErrNotFound, ak)
	}
	c := *u
	if up.Status != nil {
		if *up.Status != StatusEnabled && *up.Status != StatusDisabled {
			return User{}, fmt.Errorf("%w: status must be enabled or disabled", ErrInvalid)
		}
		c.Status = *up.Status
	}
	if up.SecretKey != nil {
		if err := validateCredentials(ak, *up.SecretKey); err != nil {
			return User{}, err
		}
		c.SecretKey = *up.SecretKey
	}
	if up.Policies != nil {
		ps := dedupe(*up.Policies)
		if err := s.checkPoliciesLocked(ps); err != nil {
			return User{}, err
		}
		c.Policies = ps
	}
	c.Updated = s.now().UTC()
	old := *u
	*u = c
	if err := s.saveLocked(); err != nil {
		*u = old
		return User{}, err
	}
	return redactUser(u), nil
}

// RemoveUser deletes a user, its group memberships and its service accounts.
func (s *Store) RemoveUser(ak string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Users[ak]; !ok {
		return fmt.Errorf("%w: user %q", ErrNotFound, ak)
	}
	delete(s.st.Users, ak)
	for _, g := range s.st.Groups {
		g.Members = remove(g.Members, ak)
	}
	for k, sa := range s.st.ServiceAccounts {
		if sa.Parent == ak {
			delete(s.st.ServiceAccounts, k)
		}
	}
	return s.saveLocked()
}

func remove(ss []string, s string) []string {
	out := ss[:0]
	for _, x := range ss {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// ---------------------------------------------------------------- groups

func (s *Store) sortedGroupsLocked() []*Group {
	out := make([]*Group, 0, len(s.st.Groups))
	for _, g := range s.st.Groups {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func copyGroup(g *Group) Group {
	c := *g
	c.Members = append([]string{}, g.Members...)
	c.Policies = append([]string{}, g.Policies...)
	return c
}

// ListGroups returns all groups.
func (s *Store) ListGroups() []Group {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Group
	for _, g := range s.sortedGroupsLocked() {
		out = append(out, copyGroup(g))
	}
	return out
}

// GetGroup returns a group.
func (s *Store) GetGroup(name string) (Group, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	g, ok := s.st.Groups[name]
	if !ok {
		return Group{}, fmt.Errorf("%w: group %q", ErrNotFound, name)
	}
	return copyGroup(g), nil
}

// GroupUpdate holds optional group changes.
type GroupUpdate struct {
	Status   *string
	Members  *[]string
	Policies *[]string
}

// PutGroup creates a group or applies changes to an existing one.
func (s *Store) PutGroup(name string, up GroupUpdate, create bool) (Group, error) {
	if !policyNameRe.MatchString(name) {
		return Group{}, fmt.Errorf("%w: group names are 1-128 characters of letters, digits and _.+=,@-", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.st.Groups[name]
	switch {
	case create && ok:
		return Group{}, fmt.Errorf("%w: group %q", ErrExists, name)
	case !create && !ok:
		return Group{}, fmt.Errorf("%w: group %q", ErrNotFound, name)
	}
	now := s.now().UTC()
	var c Group
	if ok {
		c = copyGroup(g)
	} else {
		c = Group{Name: name, Status: StatusEnabled, Members: []string{}, Policies: []string{}, Created: now}
	}
	if up.Status != nil {
		if *up.Status != StatusEnabled && *up.Status != StatusDisabled {
			return Group{}, fmt.Errorf("%w: status must be enabled or disabled", ErrInvalid)
		}
		c.Status = *up.Status
	}
	if up.Members != nil {
		ms := dedupe(*up.Members)
		for _, m := range ms {
			if _, ok := s.st.Users[m]; !ok {
				return Group{}, fmt.Errorf("%w: user %q", ErrNotFound, m)
			}
		}
		c.Members = ms
	}
	if up.Policies != nil {
		ps := dedupe(*up.Policies)
		if err := s.checkPoliciesLocked(ps); err != nil {
			return Group{}, err
		}
		c.Policies = ps
	}
	c.Updated = now
	s.st.Groups[name] = &c
	if err := s.saveLocked(); err != nil {
		if ok {
			s.st.Groups[name] = g
		} else {
			delete(s.st.Groups, name)
		}
		return Group{}, err
	}
	return copyGroup(&c), nil
}

// RemoveGroup deletes a group.
func (s *Store) RemoveGroup(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Groups[name]; !ok {
		return fmt.Errorf("%w: group %q", ErrNotFound, name)
	}
	delete(s.st.Groups, name)
	return s.saveLocked()
}

// ---------------------------------------------------------------- policies

// ListPolicies returns built-in and stored policies.
func (s *Store) ListPolicies() []NamedPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []NamedPolicy
	for _, n := range BuiltinNames() {
		out = append(out, NamedPolicy{Name: n, Document: json.RawMessage(builtinPolicies[n]), Builtin: true})
	}
	var names []string
	for n := range s.st.Policies {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, *s.st.Policies[n])
	}
	return out
}

// GetPolicy returns a policy by name.
func (s *Store) GetPolicy(name string) (NamedPolicy, error) {
	if raw, ok := builtinPolicies[name]; ok {
		return NamedPolicy{Name: name, Document: json.RawMessage(raw), Builtin: true}, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.st.Policies[name]
	if !ok {
		return NamedPolicy{}, fmt.Errorf("%w: policy %q", ErrNotFound, name)
	}
	return *p, nil
}

// PutPolicy creates or replaces a policy.
func (s *Store) PutPolicy(name string, doc []byte) (NamedPolicy, error) {
	if !policyNameRe.MatchString(name) {
		return NamedPolicy{}, fmt.Errorf("%w: policy names are 1-128 characters of letters, digits and _.+=,@-", ErrInvalid)
	}
	if _, ok := builtinPolicies[name]; ok {
		return NamedPolicy{}, ErrBuiltinPolicy
	}
	if _, err := Parse(doc); err != nil {
		return NamedPolicy{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	p, ok := s.st.Policies[name]
	old := p
	if !ok {
		p = &NamedPolicy{Name: name, Created: now}
	} else {
		c := *p
		p = &c
	}
	p.Document, p.Updated = json.RawMessage(doc), now
	s.st.Policies[name] = p
	if err := s.saveLocked(); err != nil {
		if old != nil {
			s.st.Policies[name] = old
		} else {
			delete(s.st.Policies, name)
		}
		return NamedPolicy{}, err
	}
	return *p, nil
}

// RemovePolicy deletes a stored policy that is not attached anywhere.
func (s *Store) RemovePolicy(name string) error {
	if _, ok := builtinPolicies[name]; ok {
		return ErrBuiltinPolicy
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.Policies[name]; !ok {
		return fmt.Errorf("%w: policy %q", ErrNotFound, name)
	}
	for _, u := range s.st.Users {
		if contains(u.Policies, name) {
			return fmt.Errorf("%w: policy %q is attached to user %q", ErrPolicyInUse, name, u.AccessKey)
		}
	}
	for _, g := range s.st.Groups {
		if contains(g.Policies, name) {
			return fmt.Errorf("%w: policy %q is attached to group %q", ErrPolicyInUse, name, g.Name)
		}
	}
	delete(s.st.Policies, name)
	return s.saveLocked()
}

// ---------------------------------------------------------------- service accounts

func redactSA(sa *ServiceAccount) ServiceAccount {
	c := *sa
	c.SecretKey = ""
	return c
}

// ListServiceAccounts lists service accounts, optionally of one parent.
func (s *Store) ListServiceAccounts(parent string) []ServiceAccount {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ServiceAccount
	for _, sa := range s.st.ServiceAccounts {
		if parent == "" || sa.Parent == parent {
			out = append(out, redactSA(sa))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccessKey < out[j].AccessKey })
	return out
}

// GetServiceAccount returns a service account without its secret.
func (s *Store) GetServiceAccount(ak string) (ServiceAccount, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sa, ok := s.st.ServiceAccounts[ak]
	if !ok {
		return ServiceAccount{}, fmt.Errorf("%w: service account %q", ErrNotFound, ak)
	}
	return redactSA(sa), nil
}

// AddServiceAccount creates a service account; keys are generated when
// empty. The returned value contains the secret (shown once).
func (s *Store) AddServiceAccount(sa ServiceAccount) (ServiceAccount, error) {
	if sa.AccessKey == "" {
		sa.AccessKey = RandomAccessKey()
	}
	if sa.SecretKey == "" {
		sa.SecretKey = RandomSecret()
	}
	if err := validateCredentials(sa.AccessKey, sa.SecretKey); err != nil {
		return ServiceAccount{}, err
	}
	if len(sa.Policy) > 0 {
		if _, err := Parse(sa.Policy); err != nil {
			return ServiceAccount{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	if sa.Expiration != nil && !sa.Expiration.After(s.now()) {
		return ServiceAccount{}, fmt.Errorf("%w: the expiration must be in the future", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sa.Parent == "" {
		sa.Parent = s.rootAK
	}
	if sa.Parent != s.rootAK {
		if _, ok := s.st.Users[sa.Parent]; !ok {
			return ServiceAccount{}, fmt.Errorf("%w: parent user %q", ErrNotFound, sa.Parent)
		}
	}
	if s.keyInUseLocked(sa.AccessKey) {
		return ServiceAccount{}, fmt.Errorf("%w: access key %q", ErrExists, sa.AccessKey)
	}
	sa.Status, sa.Created = StatusEnabled, s.now().UTC()
	c := sa
	s.st.ServiceAccounts[sa.AccessKey] = &c
	if err := s.saveLocked(); err != nil {
		delete(s.st.ServiceAccounts, sa.AccessKey)
		return ServiceAccount{}, err
	}
	return sa, nil
}

// SetServiceAccountStatus enables or disables a service account.
func (s *Store) SetServiceAccountStatus(ak, status string) (ServiceAccount, error) {
	if status != StatusEnabled && status != StatusDisabled {
		return ServiceAccount{}, fmt.Errorf("%w: status must be enabled or disabled", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sa, ok := s.st.ServiceAccounts[ak]
	if !ok {
		return ServiceAccount{}, fmt.Errorf("%w: service account %q", ErrNotFound, ak)
	}
	old := sa.Status
	sa.Status = status
	if err := s.saveLocked(); err != nil {
		sa.Status = old
		return ServiceAccount{}, err
	}
	return redactSA(sa), nil
}

// RemoveServiceAccount deletes a service account.
func (s *Store) RemoveServiceAccount(ak string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.st.ServiceAccounts[ak]; !ok {
		return fmt.Errorf("%w: service account %q", ErrNotFound, ak)
	}
	delete(s.st.ServiceAccounts, ak)
	return s.saveLocked()
}

// ---------------------------------------------------------------- backup

// Export returns the full state (with secrets) as JSON.
func (s *Store) Export() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return json.Marshal(s.st)
}

// Import replaces the full state.
func (s *Store) Import(raw []byte) error {
	st := emptyState()
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	fill(&st)
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.st
	st.Rev = old.Rev // keep counting up so other nodes accept the restore
	s.st = st
	if err := s.saveLocked(); err != nil {
		s.st = old
		_ = s.reparseLocked()
		return err
	}
	return nil
}

// RootAccessKey returns the root access key.
func (s *Store) RootAccessKey() string { return s.rootAK }
