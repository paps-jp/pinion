// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/pairing"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/s3"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/version"
)

// Backups between Pinion servers, set up with a receiving code
// (internal/pairing). The receiving server creates, for each link, a user
// whose policy only lets it write into the link's buckets, and those
// buckets with versioning on. The sending server registers one replication
// target per bucket with that user's keys, turns versioning on, adds a rule
// and starts a resync. Both keep a record of their links, sealed with the
// root secret like the replication targets.

// backupService serves both sides.
type backupService struct {
	in    *Instance
	codes pairing.Codes
	recv  *sealedDoc // []receiveLink
	links *sealedDoc // []sendLink
	reqs  *sealedDoc // []incomingRequest
	// reqMu serializes the changes of the requests.
	reqMu sync.Mutex
	rs    requestState
	// scanAlso lists more addresses Nearby asks (tests).
	scanAlso []*net.UDPAddr
	// mu serializes the changes of links.
	mu sync.Mutex
	// seen holds when each link user last wrote a replica here.
	seen sync.Map // access key -> time.Time
	// responding is set while this server answers on the network for its
	// receiving code.
	responding atomic.Bool
	// pending holds why a bucket of a link is not sent yet ("link/bucket").
	pendMu  sync.Mutex
	pending map[string]string
	// fp is the fingerprint of the S3 port's certificate ("" over HTTP).
	fp string
	// port is the S3 port; pairPort the UDP port answers are given on (-1:
	// none).
	port     string
	pairPort int
}

func newBackupService(in *Instance, cl *cluster, key rootSealer, roots []string) *backupService {
	doc := func(raftKey, file string) *sealedDoc {
		d := &sealedDoc{c: cl, key: key, raftKey: raftKey}
		for _, r := range roots {
			d.paths = append(d.paths, filepath.Join(r, ".pinion.sys", "config", file))
		}
		return d
	}
	b := &backupService{in: in, recv: doc("backup/receive", "backup-receive.json"), links: doc("backup/links", "backup-links.json"),
		reqs: doc("backup/requests", "backup-requests.json"), pending: map[string]string{}, pairPort: in.cfg.PairingPort,
		rs: requestState{declined: map[string]time.Time{}, nonces: map[string]map[string]bool{}, out: map[string]*outgoingRequest{}}}
	if len(in.cfg.TLSCert) > 0 {
		b.fp = discover.Fingerprint(in.cfg.TLSCert)
	}
	if _, p, err := net.SplitHostPort(in.cfg.Address); err == nil {
		b.port = p
	}
	return b
}

func (b *backupService) log() *slog.Logger { return b.in.log() }

func (b *backupService) scheme() string {
	if len(b.in.cfg.TLSCert) > 0 {
		return "https"
	}
	return "http"
}

func hostName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "pinion"
	}
	h, _, _ = strings.Cut(h, ".")
	return h
}

// name is the name this server gives itself: Config.ServerName, else the
// host name.
func (in *Instance) name() string {
	if in.cfg.ServerName != "" {
		return in.cfg.ServerName
	}
	return hostName()
}

func newLinkID() string {
	var r [8]byte
	_, _ = rand.Read(r[:])
	return hex.EncodeToString(r[:])
}

// backupError is an error with a code the Console explains.
type backupError struct {
	code, msg string
	status    int
}

func (e *backupError) Error() string   { return e.msg }
func (e *backupError) Code() string    { return e.code }
func (e *backupError) HTTPStatus() int { return e.status }

func backupErr(status int, code, format string, args ...any) error {
	return &backupError{code: code, msg: fmt.Sprintf(format, args...), status: status}
}

// ---------------------------------------------------------------- storage

// sealedDoc is a JSON document sealed with the root secret: in the cluster
// metadata, or in a file on every drive of a single server.
type sealedDoc struct {
	c       *cluster
	key     rootSealer
	raftKey string
	paths   []string
	mu      sync.Mutex
}

func (d *sealedDoc) load(v any) error {
	var raw []byte
	if d.c != nil {
		r, ok := d.c.meta.get(d.raftKey)
		if !ok {
			return nil
		}
		raw = r
	} else {
		d.mu.Lock()
		for _, p := range d.paths {
			if r, err := os.ReadFile(p); err == nil {
				raw = r
				break
			}
		}
		d.mu.Unlock()
		if raw == nil {
			return nil
		}
	}
	pt, _, err := d.key.open(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(pt, v)
}

func (d *sealedDoc) save(ctx context.Context, v any) error {
	pt, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ct, err := d.key.seal(pt)
	if err != nil {
		return err
	}
	if d.c != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return d.c.setMeta(ctx, d.raftKey, ct)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var errs error
	ok := 0
	for _, p := range d.paths {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		err := os.WriteFile(p+".tmp", ct, 0o600)
		if err == nil {
			err = os.Rename(p+".tmp", p)
		}
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		ok++
	}
	if ok == 0 {
		return errs
	}
	return nil
}

// iamChange runs f, which changes users or policies, and waits until the
// cluster has the change (f runs again when another node's change won).
func (b *backupService) iamChange(ctx context.Context, f func() error) error {
	for attempt := 1; ; attempt++ {
		if err := f(); err != nil {
			return err
		}
		if b.in.iamRepl == nil {
			return nil
		}
		err := b.in.iamRepl.wait(ctx)
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrIAMConflict) && attempt < 5 {
			time.Sleep(time.Duration(attempt*20) * time.Millisecond)
			continue
		}
		return err
	}
}

// ---------------------------------------------------------------- receiving side

// receiveLink is a server that sends its backups here.
type receiveLink struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	From   string `json:"from,omitempty"` // address it paired from
	// Deployment identifies the sender (when it said).
	Deployment string `json:"deployment,omitempty"`
	AccessKey  string `json:"accessKey"`
	// Buckets maps each bucket of the sender to the bucket here.
	Buckets map[string]string `json:"buckets"`
	Deletes bool              `json:"deletes,omitempty"`
	Created time.Time         `json:"created"`
	// Stopped: "here" (receiving was stopped on this server) or "sender";
	// the link's user and policy are gone, the buckets stay.
	Stopped   string    `json:"stopped,omitempty"`
	StoppedAt time.Time `json:"stoppedAt,omitzero"`
}

func (l receiveLink) policy() string { return "pinion-backup-" + l.ID }

func (b *backupService) receiveLinks() ([]receiveLink, error) {
	var ls []receiveLink
	err := b.recv.load(&ls)
	return ls, err
}

// policyDoc lets a link user write into its buckets (and nothing else).
func policyDoc(buckets []string, deletes bool) []byte {
	objActions := []string{"s3:PutObject", "s3:AbortMultipartUpload", "s3:GetObject"}
	if deletes {
		objActions = append(objActions, "s3:DeleteObject")
	}
	var objs, bkts []string
	for _, bk := range buckets {
		objs = append(objs, "arn:aws:s3:::"+bk+"/*")
		bkts = append(bkts, "arn:aws:s3:::"+bk)
	}
	sort.Strings(objs)
	sort.Strings(bkts)
	doc := map[string]any{"Version": "2012-10-17", "Statement": []map[string]any{
		{"Effect": "Allow", "Action": objActions, "Resource": objs},
		{"Effect": "Allow", "Action": []string{"s3:GetBucketVersioning", "s3:GetBucketLocation"}, "Resource": bkts},
	}}
	raw, _ := json.Marshal(doc)
	return raw
}

// cleanName turns a host name into a part of a bucket name.
func cleanName(s string) string {
	var bld strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			bld.WriteRune(r)
			dash = false
		} else if !dash && bld.Len() > 0 {
			bld.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(bld.String(), "-")
	if len(out) > 20 {
		out = strings.Trim(out[:20], "-")
	}
	if out == "" {
		out = "backup"
	}
	return out
}

// receivingBucket creates the bucket a source bucket goes to: the same name
// when it is free, else NAME-SOURCE (then -2, -3 ...), with versioning on.
func (b *backupService) receivingBucket(ctx context.Context, src, source string, taken map[string]bool) (string, error) {
	base := src + "-" + cleanName(source)
	if len(base) > 60 {
		base = strings.TrimRight(base[:60], "-.")
	}
	cands := []string{src, base}
	for i := 2; i < 10; i++ {
		cands = append(cands, fmt.Sprintf("%s-%d", base, i))
	}
	for _, c := range cands {
		if taken[c] || s3.ValidBucketName(c) != nil {
			continue
		}
		err := b.in.Layer.MakeBucket(ctx, c)
		if errors.Is(err, storage.ErrBucketExists) {
			taken[c] = true
			continue
		}
		if err != nil {
			return "", err
		}
		taken[c] = true
		if err := b.in.Layer.UpdateBucketConfig(ctx, c, func(cfg *storage.BucketConfig) error {
			cfg.Versioning = storage.VersioningEnabled
			return nil
		}); err != nil {
			return "", err
		}
		return c, nil
	}
	return "", fmt.Errorf("no free bucket name for %s here", src)
}

func (b *backupService) takenBuckets(ctx context.Context) (map[string]bool, error) {
	bs, err := b.in.Layer.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, bk := range bs {
		taken[bk.Name] = true
	}
	return taken, nil
}

func checkBuckets(buckets []string) error {
	if len(buckets) == 0 || len(buckets) > 1000 {
		return errors.New("choose 1 to 1000 buckets")
	}
	for _, bk := range buckets {
		if err := s3.ValidBucketName(bk); err != nil {
			return fmt.Errorf("bucket %q: %v", bk, err)
		}
	}
	return nil
}

// accept creates a link for the sender: buckets, policy and user. valid
// tells whether the code or the request is still good (another request may
// have used it up meanwhile); used uses it up once the link exists.
func (b *backupService) accept(ctx context.Context, k pairing.Keys, req pairing.AcceptRequest, from string, valid func() error, used func()) (pairing.AcceptReply, error) {
	if err := checkBuckets(req.Buckets); err != nil {
		return pairing.AcceptReply{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := valid(); err != nil {
		return pairing.AcceptReply{}, err
	}
	links, err := b.receiveLinks()
	if err != nil {
		return pairing.AcceptReply{}, err
	}
	taken, err := b.takenBuckets(ctx)
	if err != nil {
		return pairing.AcceptReply{}, err
	}
	l := receiveLink{ID: newLinkID(), Source: req.Source, From: from, Deployment: req.Deployment, AccessKey: iam.RandomAccessKey(),
		Buckets: map[string]string{}, Deletes: req.Deletes, Created: time.Now().UTC()}
	for _, src := range req.Buckets {
		if _, ok := l.Buckets[src]; ok {
			continue
		}
		dst, err := b.receivingBucket(ctx, src, req.Source, taken)
		if err != nil {
			return pairing.AcceptReply{}, err
		}
		l.Buckets[src] = dst
	}
	secret := iam.RandomSecret()
	if err := b.iamChange(ctx, func() error {
		if _, err := b.in.IAM.PutPolicy(l.policy(), policyDoc(mapValues(l.Buckets), l.Deletes)); err != nil {
			return err
		}
		if _, err := b.in.IAM.GetUser(l.AccessKey); err == nil {
			return nil
		}
		_, err := b.in.IAM.AddUser(l.AccessKey, secret, []string{l.policy()})
		return err
	}); err != nil {
		return pairing.AcceptReply{}, err
	}
	if err := b.recv.save(ctx, append(links, l)); err != nil {
		return pairing.AcceptReply{}, err
	}
	used()
	b.log().Info("receiving backups", "from", req.Source, "address", from, "buckets", len(l.Buckets))
	return pairing.AcceptReply{Link: l.ID, Name: b.in.name(), AccessKey: l.AccessKey, SecretKey: secret,
		Region: b.region(), FP: b.fp, Buckets: l.Buckets}, nil
}

func (b *backupService) region() string {
	if b.in.cfg.Region != "" {
		return b.in.cfg.Region
	}
	return "us-east-1"
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// linkOf returns the active link whose user is ak.
func linkOf(links []receiveLink, ak string) int {
	for i, l := range links {
		if l.AccessKey == ak && l.Stopped == "" {
			return i
		}
	}
	return -1
}

// addReceiving adds buckets to the link of user ak (the sender asks, signed
// with the link's keys).
func (b *backupService) addReceiving(ctx context.Context, ak string, buckets []string) (map[string]string, error) {
	if err := checkBuckets(buckets); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	links, err := b.receiveLinks()
	if err != nil {
		return nil, err
	}
	i := linkOf(links, ak)
	if i < 0 {
		return nil, backupErr(http.StatusForbidden, "NotLinked", "this server no longer receives backups from you")
	}
	l := &links[i]
	taken, err := b.takenBuckets(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	changed := false
	for _, src := range buckets {
		if dst, ok := l.Buckets[src]; ok {
			out[src] = dst
			continue
		}
		dst, err := b.receivingBucket(ctx, src, l.Source, taken)
		if err != nil {
			return nil, err
		}
		l.Buckets[src], out[src], changed = dst, dst, true
	}
	if !changed {
		return out, nil
	}
	if err := b.iamChange(ctx, func() error {
		_, err := b.in.IAM.PutPolicy(l.policy(), policyDoc(mapValues(l.Buckets), l.Deletes))
		return err
	}); err != nil {
		return nil, err
	}
	return out, b.recv.save(ctx, links)
}

// stop removes the user and policy of link i and marks it stopped by who.
func (b *backupService) stopLocked(ctx context.Context, l *receiveLink, who string) error {
	if err := b.iamChange(ctx, func() error {
		if err := b.in.IAM.RemoveUser(l.AccessKey); err != nil && !errors.Is(err, iam.ErrNotFound) {
			return err
		}
		if err := b.in.IAM.RemovePolicy(l.policy()); err != nil && !errors.Is(err, iam.ErrNotFound) {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	l.Stopped, l.StoppedAt = who, time.Now().UTC()
	return nil
}

// senderLeft: the sender stopped its backups (signed with the link's keys).
func (b *backupService) senderLeft(ctx context.Context, ak string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	links, err := b.receiveLinks()
	if err != nil {
		return err
	}
	i := linkOf(links, ak)
	if i < 0 {
		return nil
	}
	if err := b.stopLocked(ctx, &links[i], "sender"); err != nil {
		return err
	}
	b.log().Info("a server stopped sending its backups here", "from", links[i].Source)
	return b.recv.save(ctx, links)
}

// StopReceiving stops a link on this side (the buckets stay); forget also
// removes it from the list.
func (b *backupService) StopReceiving(ctx context.Context, id string, forget bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	links, err := b.receiveLinks()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(links, func(l receiveLink) bool { return l.ID == id })
	if i < 0 {
		return backupErr(http.StatusNotFound, "NotFound", "no backup link %s", id)
	}
	if links[i].Stopped == "" {
		if err := b.stopLocked(ctx, &links[i], "here"); err != nil {
			return err
		}
	}
	if forget {
		links = slices.Delete(links, i, i+1)
	}
	return b.recv.save(ctx, links)
}

// replicaSeen records a replica written by user ak.
func (b *backupService) replicaSeen(ak string) { b.seen.Store(ak, time.Now().UTC()) }

// NewCode shows a new receiving code.
func (b *backupService) NewCode(context.Context) (any, error) {
	code, expires := b.codes.New()
	b.respond(b.base())
	return b.codeView(code, expires), nil
}

// CancelCode discards the receiving code.
func (b *backupService) CancelCode() { b.codes.Cancel() }

type codeView struct {
	Code    string    `json:"code"`
	Expires time.Time `json:"expires"`
	// Scheme and Port are the S3 API's; URLs lists this machine's
	// addresses with them.
	Scheme string   `json:"scheme"`
	Port   string   `json:"port"`
	URLs   []string `json:"urls"`
}

func (b *backupService) codeView(code string, expires time.Time) codeView {
	v := codeView{Code: pairing.Format(code), Expires: expires, Scheme: b.scheme(), Port: b.port}
	if c := b.in.cluster; c != nil && c.selfURL != "" {
		v.URLs = append(v.URLs, c.selfURL)
	}
	if host, _, err := net.SplitHostPort(b.in.cfg.Address); err == nil {
		if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() {
			// The S3 API listens on this address only.
			v.URLs = append(v.URLs, v.Scheme+"://"+net.JoinHostPort(host, b.port))
			return v
		}
	}
	for _, a := range discover.Addresses() {
		v.URLs = append(v.URLs, v.Scheme+"://"+net.JoinHostPort(a, b.port))
	}
	return v
}

// base is the context of the server's background work.
func (b *backupService) base() context.Context {
	b.in.topoMu.Lock()
	defer b.in.topoMu.Unlock()
	if b.in.runCtx != nil {
		return b.in.runCtx
	}
	return context.Background()
}

// discovery tells whether this server answers who is on the network (the
// Topology map of other servers).
func (b *backupService) discovery() bool { return b.pairPort >= 0 && !b.in.cfg.NoLANDiscovery }

// respond answers on the network: always when discovery is on, else for the
// receiving code while there is one.
func (b *backupService) respond(base context.Context) {
	if b.pairPort < 0 || !b.responding.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithCancel(base)
	r := pairing.Responder{
		ID: func() string {
			_, k, _, ok := b.codes.Current()
			if !ok {
				return ""
			}
			return k.ID
		},
		URL: func() string { return b.scheme() + "://" + net.JoinHostPort("0.0.0.0", b.port) },
	}
	if b.discovery() {
		r.Here = b.here
	}
	go func() {
		defer b.responding.Store(false)
		defer cancel()
		go pairing.Respond(ctx, b.pairPort, r, b.log())
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, _, _, ok := b.codes.Current(); !ok && !b.discovery() {
				return
			}
		}
	}()
}

type receiveView struct {
	ID           string       `json:"id"`
	Source       string       `json:"source"`
	From         string       `json:"from,omitempty"`
	Buckets      []bucketPair `json:"buckets"`
	Deletes      bool         `json:"deletes"`
	Created      time.Time    `json:"created"`
	LastReceived time.Time    `json:"lastReceived,omitzero"`
	Stopped      string       `json:"stopped,omitempty"`
	StoppedAt    time.Time    `json:"stoppedAt,omitzero"`
}

type bucketPair struct {
	Source string `json:"source"`
	Bucket string `json:"bucket"`
}

func pairs(m map[string]string) []bucketPair {
	out := make([]bucketPair, 0, len(m))
	for s, d := range m {
		out = append(out, bucketPair{Source: s, Bucket: d})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

// Receiving reports the receiving code and the links that send here.
func (b *backupService) Receiving(ctx context.Context) (any, error) {
	links, err := b.receiveLinks()
	if err != nil {
		return nil, err
	}
	out := struct {
		Code  *codeView     `json:"code,omitempty"`
		Links []receiveView `json:"links"`
	}{Links: []receiveView{}}
	if code, _, exp, ok := b.codes.Current(); ok {
		v := b.codeView(code, exp)
		out.Code = &v
	}
	for _, l := range links {
		v := receiveView{ID: l.ID, Source: l.Source, From: l.From, Buckets: pairs(l.Buckets), Deletes: l.Deletes,
			Created: l.Created, Stopped: l.Stopped, StoppedAt: l.StoppedAt}
		if t, ok := b.seen.Load(l.AccessKey); ok {
			v.LastReceived = t.(time.Time)
		}
		out.Links = append(out.Links, v)
	}
	return out, nil
}

// ServePairing serves the pairing endpoints on the S3 port. accessKey is
// "" for an unsigned request.
func (b *backupService) ServePairing(w http.ResponseWriter, r *http.Request, accessKey string, body io.Reader) {
	fail := func(status int, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	}
	ok := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	codeErr := func(err error) {
		switch {
		case errors.Is(err, pairing.ErrNoCode), errors.Is(err, pairing.ErrBadCode), errors.Is(err, pairing.ErrReplay):
			fail(http.StatusForbidden, err)
		default:
			fail(http.StatusBadRequest, err)
		}
	}
	failCode := func(status int, code string, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "code": code})
	}
	ctx := r.Context()
	switch {
	case accessKey == "" && r.Method == http.MethodPost && r.URL.Path == pairing.PathRequest:
		var start pairing.RequestStart
		if err := decodeLimited(body, 1<<12, &start); err != nil {
			fail(http.StatusBadRequest, errors.New("malformed request"))
			return
		}
		from, _, _ := net.SplitHostPort(r.RemoteAddr)
		rep, err := b.openRequest(ctx, start, from)
		if err != nil {
			var be *backupError
			if errors.As(err, &be) {
				failCode(be.status, be.code, be)
				return
			}
			fail(http.StatusInternalServerError, err)
			return
		}
		ok(rep)
	case accessKey == "" && r.Method == http.MethodPost && (r.URL.Path == pairing.PathHello || r.URL.Path == pairing.PathAccept):
		var env pairing.Envelope
		if err := json.NewDecoder(io.LimitReader(body, 1<<16)).Decode(&env); err != nil {
			fail(http.StatusBadRequest, errors.New("malformed pairing message"))
			return
		}
		if b.servePairingRequest(w, r, env, failCode, ok) {
			return
		}
		if r.URL.Path == pairing.PathHello {
			req, k, err := b.codes.OpenHello(env)
			if err != nil {
				codeErr(err)
				return
			}
			out, err := pairing.SealHelloReply(k, req, pairing.HelloReply{Name: b.in.name(), Version: version.Version, FP: b.fp, Deployment: b.deployment()})
			if err != nil {
				fail(http.StatusInternalServerError, err)
				return
			}
			ok(out)
			return
		}
		req, k, err := b.codes.OpenAccept(env)
		if err != nil {
			codeErr(err)
			return
		}
		from, _, _ := net.SplitHostPort(r.RemoteAddr)
		rep, err := b.accept(ctx, k, req, from, func() error {
			if _, cur, _, ok := b.codes.Current(); !ok || cur.ID != k.ID {
				return pairing.ErrNoCode
			}
			return nil
		}, func() { b.codes.Consume(k) })
		if err != nil {
			b.log().Warn("could not set up receiving backups", "from", req.Source, "err", err)
			codeErr(err)
			return
		}
		out, err := pairing.SealAcceptReply(k, req, rep)
		if err != nil {
			fail(http.StatusInternalServerError, err)
			return
		}
		ok(out)
	case accessKey != "" && r.Method == http.MethodPost && r.URL.Path == pairing.PathBuckets:
		var in struct {
			Buckets []string `json:"buckets"`
		}
		if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&in); err != nil {
			fail(http.StatusBadRequest, errors.New("malformed request"))
			return
		}
		m, err := b.addReceiving(ctx, accessKey, in.Buckets)
		if err != nil {
			status := http.StatusBadRequest
			var be *backupError
			if errors.As(err, &be) {
				status = be.status
			}
			fail(status, err)
			return
		}
		ok(map[string]any{"buckets": m})
	case accessKey != "" && r.Method == http.MethodDelete && r.URL.Path == pairing.PathLink:
		if err := b.senderLeft(ctx, accessKey); err != nil {
			fail(http.StatusInternalServerError, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case accessKey == "":
		fail(http.StatusForbidden, errors.New("this request must be signed with the keys of a backup link"))
	default:
		fail(http.StatusNotFound, errors.New("no such pairing endpoint"))
	}
}

// ---------------------------------------------------------------- sending side

// sendLink is a server this one sends backups to.
type sendLink struct {
	ID       string `json:"id"`
	Peer     string `json:"peer"`
	Endpoint string `json:"endpoint"`
	// Deployment identifies the receiver (when it said).
	Deployment string `json:"deployment,omitempty"`
	FP         string `json:"fp,omitempty"`
	Region     string `json:"region"`
	AccessKey  string `json:"accessKey"`
	SecretKey  string `json:"secretKey"`
	// Buckets maps each bucket here to its bucket on the peer.
	Buckets map[string]string `json:"buckets"`
	// Skip lists the buckets left out when the link was made: Future does
	// not add them.
	Skip []string `json:"skip,omitempty"`
	// Future: buckets created later are sent too.
	Future  bool      `json:"future,omitempty"`
	Deletes bool      `json:"deletes,omitempty"`
	Created time.Time `json:"created"`
}

// target is the replication target of a bucket of the link.
func (l sendLink) target(src string) replication.Target {
	sum := sha256.Sum256([]byte(src))
	id := l.ID
	if len(id) > 8 {
		id = id[:8]
	}
	return replication.Target{ID: "bk-" + id + "-" + hex.EncodeToString(sum[:4]), Endpoint: l.Endpoint, Bucket: l.Buckets[src],
		Region: l.Region, AccessKey: l.AccessKey, SecretKey: l.SecretKey, FP: l.FP, Link: l.ID, Peer: l.Peer}
}

func ruleID(t replication.Target) string { return "to-" + t.ID }

func (l sendLink) client() (*client.Client, error) {
	c, err := client.New(l.Endpoint, l.AccessKey, l.SecretKey, l.Region)
	if err != nil {
		return nil, err
	}
	if l.FP != "" {
		c.SetTLSPin(l.FP)
	}
	return c, nil
}

func (b *backupService) sendLinks() ([]sendLink, error) {
	var ls []sendLink
	err := b.links.load(&ls)
	return ls, err
}

// peerError explains why a receiver could not be used.
func peerError(err error) error {
	var re *pairing.RemoteError
	switch {
	case errors.As(err, &re) && re.Status == http.StatusForbidden:
		return backupErr(http.StatusBadRequest, "BadCode", "%s", re.Message)
	case errors.As(err, &re):
		return backupErr(http.StatusBadGateway, "Refused", "%s", re.Message)
	case errors.Is(err, pairing.ErrCertificate):
		return backupErr(http.StatusBadGateway, "Certificate", "%v", err)
	case errors.Is(err, pairing.ErrBadCode):
		return backupErr(http.StatusBadRequest, "BadCode", "%v", err)
	}
	return backupErr(http.StatusBadGateway, "Unreachable", "%v", err)
}

// findPeer reaches the receiver: at address, or the one that answers for
// the code on the network.
func (b *backupService) findPeer(ctx context.Context, address string, k pairing.Keys) (pairing.Peer, error) {
	if address != "" {
		p, err := pairing.Hello(ctx, address, k)
		if err != nil {
			return pairing.Peer{}, peerError(err)
		}
		return p, nil
	}
	urls := pairing.Find(ctx, k, 3*time.Second)
	if len(urls) == 0 {
		return pairing.Peer{}, backupErr(http.StatusNotFound, "NotFound",
			"no server on this network shows this code: enter the receiving server's address with the code")
	}
	var last error
	for _, u := range urls {
		p, err := pairing.Hello(ctx, u, k)
		if err == nil {
			return p, nil
		}
		last = err
	}
	return pairing.Peer{}, peerError(last)
}

// receivingHere lists the buckets that receive backups from other servers
// (never sent on).
func (b *backupService) receivingHere() map[string]bool {
	out := map[string]bool{}
	links, _ := b.receiveLinks()
	for _, l := range links {
		for _, d := range l.Buckets {
			out[d] = true
		}
	}
	return out
}

// localBuckets lists the buckets that can be sent.
func (b *backupService) localBuckets(ctx context.Context) ([]string, error) {
	bs, err := b.in.Layer.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	recv := b.receivingHere()
	var out []string
	for _, bk := range bs {
		if !recv[bk.Name] {
			out = append(out, bk.Name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// helloView describes the receiver a code leads to.
type helloView struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	URL     string   `json:"url"`
	Secure  bool     `json:"secure"`
	Pinned  bool     `json:"pinned"`
	Buckets []string `json:"buckets"` // the buckets here that can be sent
}

func parseCode(input, address string) (string, pairing.Keys, error) {
	addr, code, err := pairing.Parse(input)
	if err != nil {
		return "", pairing.Keys{}, backupErr(http.StatusBadRequest, "BadInput", "%v", err)
	}
	if address != "" {
		addr = address
	}
	return addr, pairing.Derive(code), nil
}

// Hello finds the receiver of a code and describes it.
func (b *backupService) Hello(ctx context.Context, input, address string) (any, error) {
	addr, k, err := parseCode(input, address)
	if err != nil {
		return nil, err
	}
	p, err := b.findPeer(ctx, addr, k)
	if err != nil {
		return nil, err
	}
	bs, err := b.localBuckets(ctx)
	if err != nil {
		return nil, err
	}
	if bs == nil {
		bs = []string{}
	}
	return helloView{Name: p.Hello.Name, Version: p.Hello.Version, URL: p.URL, Secure: strings.HasPrefix(p.URL, "https://"),
		Pinned: p.Pin != "", Buckets: bs}, nil
}

// Link sets up backups of buckets to the receiver of a code.
func (b *backupService) Link(ctx context.Context, in admin.BackupLink) (any, error) {
	addr, k, err := parseCode(in.Code, in.Address)
	if err != nil {
		return nil, err
	}
	local, err := b.checkLocal(ctx, in.Buckets)
	if err != nil {
		return nil, err
	}
	p, err := b.findPeer(ctx, addr, k)
	if err != nil {
		return nil, err
	}
	l, err := b.finishLink(ctx, p, k, in.Buckets, in.Future, in.Deletes, local)
	if err != nil {
		return nil, err
	}
	return b.linkView(ctx, l), nil
}

// finishLink asks the receiver p to take the buckets, records the link and
// sets each bucket up.
func (b *backupService) finishLink(ctx context.Context, p pairing.Peer, k pairing.Keys, buckets []string, future, deletes bool, local []string) (sendLink, error) {
	rep, err := pairing.Accept(ctx, p, k, pairing.AcceptRequest{Source: b.in.name(), Deployment: b.deployment(), Buckets: buckets, Deletes: deletes})
	if err != nil {
		return sendLink{}, peerError(err)
	}
	l := sendLink{ID: rep.Link, Peer: rep.Name, Endpoint: p.URL, Deployment: p.Hello.Deployment, FP: p.Pin, Region: rep.Region, AccessKey: rep.AccessKey,
		SecretKey: rep.SecretKey, Buckets: rep.Buckets, Future: future, Deletes: deletes, Created: time.Now().UTC()}
	for _, bk := range local {
		if _, ok := l.Buckets[bk]; !ok {
			l.Skip = append(l.Skip, bk)
		}
	}
	b.mu.Lock()
	links, err := b.sendLinks()
	if err == nil {
		err = b.links.save(ctx, append(links, l))
	}
	b.mu.Unlock()
	if err != nil {
		return sendLink{}, err
	}
	b.log().Info("sending backups", "to", l.Peer, "endpoint", l.Endpoint, "buckets", len(l.Buckets))
	for _, src := range slices.Sorted(mapKeys(l.Buckets)) {
		b.setup(ctx, l, src)
	}
	return l, nil
}

func mapKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// setup registers the target and rule of a bucket and starts sending what
// it holds. A failure is kept for the Console and retried by run.
func (b *backupService) setup(ctx context.Context, l sendLink, src string) {
	err := b.setupBucket(ctx, l, src)
	b.pendMu.Lock()
	defer b.pendMu.Unlock()
	if err != nil {
		key := l.ID + "/" + src
		if b.pending[key] != err.Error() { // logged once, not on every retry
			b.log().Warn("a bucket is not sent to its backup yet", "bucket", src, "to", l.Peer, "err", err)
		}
		b.pending[key] = err.Error()
		return
	}
	delete(b.pending, l.ID+"/"+src)
}

func (b *backupService) setupBucket(ctx context.Context, l sendLink, src string) error {
	repl := b.in.Replication
	t := l.target(src)
	if err := repl.AddTarget(ctx, t); err != nil {
		return err
	}
	rule := replication.Rule{ID: ruleID(t), Status: "Enabled", Priority: 1, Filter: &replication.Filter{}}
	rule.Destination.Bucket = t.ARN()
	markers := "Disabled"
	if l.Deletes {
		markers = "Enabled"
	}
	rule.DeleteMarkerReplication = &replication.Status{Status: markers}
	if err := b.in.Layer.UpdateBucketConfig(ctx, src, func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		raw, err := replication.WithRule(cfg.Replication, rule)
		if err != nil {
			return err
		}
		cfg.Replication = raw
		return nil
	}); err != nil {
		return err
	}
	if _, err := repl.StartResync(ctx, src, replication.ResyncOptions{}); err != nil && !errors.Is(err, replication.ErrResyncRunning) {
		return err
	}
	return nil
}

// AddBuckets sends more buckets over a link.
func (b *backupService) AddBuckets(ctx context.Context, id string, buckets []string) (any, error) {
	if err := checkBuckets(buckets); err != nil {
		return nil, backupErr(http.StatusBadRequest, "BadInput", "%v", err)
	}
	l, err := b.addBuckets(ctx, id, buckets)
	if err != nil {
		return nil, err
	}
	return b.linkView(ctx, l), nil
}

func (b *backupService) addBuckets(ctx context.Context, id string, buckets []string) (sendLink, error) {
	links, err := b.sendLinks()
	if err != nil {
		return sendLink{}, err
	}
	i := slices.IndexFunc(links, func(l sendLink) bool { return l.ID == id })
	if i < 0 {
		return sendLink{}, backupErr(http.StatusNotFound, "NotFound", "no backup link %s", id)
	}
	c, err := links[i].client()
	if err != nil {
		return sendLink{}, err
	}
	var out struct {
		Buckets map[string]string `json:"buckets"`
	}
	if err := c.JSON(ctx, http.MethodPost, pairing.PathBuckets, nil, map[string]any{"buckets": buckets}, &out); err != nil {
		var ae *client.APIError
		if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
			return sendLink{}, backupErr(http.StatusBadGateway, "Stopped", "%s no longer receives backups from this server", links[i].Peer)
		}
		return sendLink{}, backupErr(http.StatusBadGateway, "Unreachable", "%s: %v", links[i].Peer, err)
	}
	b.mu.Lock()
	links, err = b.sendLinks() // again: it may have changed meanwhile
	if err == nil {
		if i = slices.IndexFunc(links, func(l sendLink) bool { return l.ID == id }); i < 0 {
			err = backupErr(http.StatusNotFound, "NotFound", "no backup link %s", id)
		}
	}
	if err == nil {
		for s, d := range out.Buckets {
			links[i].Buckets[s] = d
			links[i].Skip = slices.DeleteFunc(links[i].Skip, func(x string) bool { return x == s })
		}
		err = b.links.save(ctx, links)
	}
	b.mu.Unlock()
	if err != nil {
		return sendLink{}, err
	}
	for _, s := range buckets {
		if _, ok := out.Buckets[s]; ok {
			b.setup(ctx, links[i], s)
		}
	}
	return links[i], nil
}

// RemoveLink stops sending backups over a link: its rules and targets go,
// and the receiver is told (it removes the link's user; the backups stay).
func (b *backupService) RemoveLink(ctx context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	links, err := b.sendLinks()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(links, func(l sendLink) bool { return l.ID == id })
	if i < 0 {
		return backupErr(http.StatusNotFound, "NotFound", "no backup link %s", id)
	}
	l := links[i]
	for src := range l.Buckets {
		t := l.target(src)
		err := b.in.Layer.UpdateBucketConfig(ctx, src, func(cfg *storage.BucketConfig) error {
			raw, err := replication.WithoutRule(cfg.Replication, ruleID(t))
			if err != nil {
				return err
			}
			cfg.Replication = raw
			return nil
		})
		if err != nil && !errors.Is(err, storage.ErrBucketNotFound) {
			return err
		}
		if b.in.Replication.KnownTarget(t.ID) {
			if err := b.in.Replication.RemoveTarget(t.ID); err != nil {
				return err
			}
		}
	}
	if err := b.links.save(ctx, slices.Delete(links, i, i+1)); err != nil {
		return err
	}
	b.pendMu.Lock()
	for k := range b.pending {
		if strings.HasPrefix(k, id+"/") {
			delete(b.pending, k)
		}
	}
	b.pendMu.Unlock()
	if c, err := l.client(); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := c.JSON(cctx, http.MethodDelete, pairing.PathLink, nil, nil, nil); err != nil {
			b.log().Info("could not tell the receiving server that the backups stopped", "to", l.Peer, "err", err)
		}
		cancel()
	}
	return nil
}

// linkBucket is the state of one bucket of a link.
type linkBucket struct {
	Source string `json:"source"`
	Bucket string `json:"bucket,omitempty"`
	// State: waiting (not set up yet), copying (first copy), sending,
	// failing or ok.
	State         string                    `json:"state"`
	Queued        int                       `json:"queued"`
	Completed     int64                     `json:"completed"`
	Retrying      int                       `json:"retrying"`
	LastError     string                    `json:"lastError,omitempty"`
	LastErrorTime time.Time                 `json:"lastErrorTime,omitzero"`
	Resync        *replication.ResyncStatus `json:"resync,omitempty"`
	Pending       string                    `json:"pending,omitempty"`
}

type linkView struct {
	ID       string       `json:"id"`
	Peer     string       `json:"peer"`
	Endpoint string       `json:"endpoint"`
	Pinned   bool         `json:"pinned"`
	Future   bool         `json:"future"`
	Deletes  bool         `json:"deletes"`
	Created  time.Time    `json:"created"`
	Buckets  []linkBucket `json:"buckets"`
}

func (b *backupService) linkView(_ context.Context, l sendLink) linkView {
	status := map[string]replication.TargetStatus{}
	for _, st := range b.in.Replication.Status() {
		status[st.ID] = st
	}
	resyncs := map[string]replication.ResyncStatus{}
	for _, rs := range b.in.Replication.Resyncs() {
		resyncs[rs.Bucket] = rs
	}
	b.pendMu.Lock()
	pending := map[string]string{}
	for k, v := range b.pending {
		if s, ok := strings.CutPrefix(k, l.ID+"/"); ok {
			pending[s] = v
		}
	}
	b.pendMu.Unlock()
	v := linkView{ID: l.ID, Peer: l.Peer, Endpoint: l.Endpoint, Pinned: l.FP != "", Future: l.Future, Deletes: l.Deletes,
		Created: l.Created, Buckets: []linkBucket{}}
	for _, src := range slices.Sorted(mapKeys(l.Buckets)) {
		t := l.target(src)
		lb := linkBucket{Source: src, Bucket: l.Buckets[src], Pending: pending[src]}
		delete(pending, src)
		st, known := status[t.ID]
		switch {
		case !known:
			lb.State = "waiting"
		default:
			lb.Queued, lb.Completed, lb.Retrying = st.Queued, st.Completed, st.Retrying
			lb.LastError, lb.LastErrorTime = st.LastError, st.LastErrorTime
			if rs, ok := resyncs[src]; ok {
				lb.Resync = &rs
			}
			switch {
			case lb.Resync != nil && lb.Resync.State == replication.ResyncRunning:
				lb.State = "copying"
			case st.Retrying > 0:
				lb.State = "failing"
			case st.Queued > 0:
				lb.State = "sending"
			default:
				lb.State = "ok"
			}
		}
		v.Buckets = append(v.Buckets, lb)
	}
	for _, src := range slices.Sorted(mapKeys(pending)) {
		v.Buckets = append(v.Buckets, linkBucket{Source: src, State: "waiting", Pending: pending[src]})
	}
	return v
}

// Links reports the links this server sends backups over.
func (b *backupService) Links(ctx context.Context) (any, error) {
	links, err := b.sendLinks()
	if err != nil {
		return nil, err
	}
	out := []linkView{}
	for _, l := range links {
		out = append(out, b.linkView(ctx, l))
	}
	return map[string]any{"links": out}, nil
}

// run keeps the links complete: buckets created later are added to the
// links that send them (Future), and buckets whose setup failed are set up
// again. In a cluster the metadata leader does it.
func (b *backupService) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c := b.in.cluster; c != nil && (c.raft == nil || c.raft.Status().State != "leader") {
			continue
		}
		b.step(ctx)
	}
}

func (b *backupService) step(ctx context.Context) {
	links, err := b.sendLinks()
	if err != nil || len(links) == 0 {
		return
	}
	local, err := b.localBuckets(ctx)
	if err != nil {
		return
	}
	for _, l := range links {
		for src := range l.Buckets {
			if slices.Contains(local, src) && !b.in.Replication.KnownTarget(l.target(src).ID) {
				b.setup(ctx, l, src)
			}
		}
		if !l.Future {
			continue
		}
		var add []string
		for _, bk := range local {
			if _, ok := l.Buckets[bk]; !ok && !slices.Contains(l.Skip, bk) {
				add = append(add, bk)
			}
		}
		if len(add) == 0 {
			continue
		}
		if _, err := b.addBuckets(ctx, l.ID, add); err != nil {
			b.pendMu.Lock()
			for _, bk := range add {
				b.pending[l.ID+"/"+bk] = err.Error()
			}
			b.pendMu.Unlock()
		}
	}
}
