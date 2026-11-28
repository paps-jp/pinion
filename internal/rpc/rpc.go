// SPDX-License-Identifier: MIT OR Apache-2.0

// Package rpc implements Pinion's internal RPC: gRPC-compatible framing
// (5-byte message prefix, grpc-status / grpc-message trailers, paths of the
// form /package.Service/Method) over HTTP/2, with protobuf messages encoded
// by internal/proto. HTTP/2 runs over TLS (mutual TLS between nodes) or, in
// development, over cleartext (h2c). Every request is signed with an HMAC
// key shared by the nodes of a deployment.
//
// Only the standard library is used; the wire format is compatible with gRPC
// so other tools can speak it, but Pinion does not depend on grpc-go.
package rpc

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/paps-jp/pinion/internal/otel"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Status codes (the gRPC subset Pinion uses).
const (
	OK               = 0
	Canceled         = 1
	Unknown          = 2
	InvalidArgument  = 3
	DeadlineExceeded = 4
	NotFound         = 5
	AlreadyExists    = 6
	PermissionDenied = 7
	Unimplemented    = 12
	Internal         = 13
	Unavailable      = 14
	Unauthenticated  = 16
)

// Telemetry traces internal calls (set by the server; nil disables).
var Telemetry *otel.Telemetry

// MaxMessage bounds a single message.
const MaxMessage = 64 << 20

// Error is an RPC status.
type Error struct {
	Code int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Msg) }

// Errorf returns an *Error.
func Errorf(code int, format string, args ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Code returns the status code of err (OK for nil, Unknown for non-RPC
// errors).
func Code(err error) int {
	if err == nil {
		return OK
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return Unknown
}

// ---------------------------------------------------------------- framing

// WriteFrame writes one length-prefixed message.
func WriteFrame(w io.Writer, msg []byte) error {
	var hdr [5]byte
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(msg)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(msg)
	return err
}

// ReadFrame reads one message; io.EOF means a clean end of stream.
func ReadFrame(r io.Reader) ([]byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	if hdr[0] != 0 {
		return nil, Errorf(Internal, "compressed messages are not supported")
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxMessage {
		return nil, Errorf(Internal, "message of %d bytes exceeds the limit", n)
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(r, msg); err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	return msg, nil
}

// ---------------------------------------------------------------- auth

// Key derives the request-signing key of a deployment from the root
// credentials, which every node shares.
func Key(accessKey, secretKey string) []byte {
	h := sha256.New()
	h.Write([]byte("pinion-rpc-v1\x00"))
	h.Write([]byte(accessKey))
	h.Write([]byte{0})
	h.Write([]byte(secretKey))
	return h.Sum(nil)
}

const (
	hdrTime = "X-Pinion-Rpc-Time"
	hdrSig  = "X-Pinion-Rpc-Signature"
	maxSkew = 5 * time.Minute
)

func signature(key []byte, method, ts string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(method))
	m.Write([]byte{'\n'})
	m.Write([]byte(ts))
	return hex.EncodeToString(m.Sum(nil))
}

// IsRPC reports whether r is an internal RPC request.
func IsRPC(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") &&
		strings.HasPrefix(r.URL.Path, "/pinion.")
}

// ---------------------------------------------------------------- server

// Stream is the server side of a call.
type Stream struct {
	ctx  context.Context
	body io.Reader
	w    http.ResponseWriter
	fl   http.Flusher
	sent bool
}

// Context returns the request context.
func (s *Stream) Context() context.Context { return s.ctx }

// Recv returns the next request message (io.EOF at the end).
func (s *Stream) Recv() ([]byte, error) { return ReadFrame(s.body) }

// Send writes a response message.
func (s *Stream) Send(msg []byte) error {
	s.sent = true
	if err := WriteFrame(s.w, msg); err != nil {
		return err
	}
	if s.fl != nil {
		s.fl.Flush()
	}
	return nil
}

// Handler serves one method.
type Handler func(*Stream) error

// Server dispatches calls by path.
type Server struct {
	key      []byte
	mu       sync.RWMutex
	handlers map[string]Handler
}

// NewServer returns a server that accepts calls signed with key.
func NewServer(key []byte) *Server { return &Server{key: key, handlers: map[string]Handler{}} }

// Handle registers a streaming handler for "/package.Service/Method".
func (s *Server) Handle(method string, h Handler) {
	s.mu.Lock()
	s.handlers[method] = h
	s.mu.Unlock()
}

// Unary registers a handler for a one-request, one-response method.
func (s *Server) Unary(method string, h func(ctx context.Context, req []byte) ([]byte, error)) {
	s.Handle(method, func(st *Stream) error {
		req, err := st.Recv()
		if err != nil {
			return Errorf(InvalidArgument, "missing request message: %v", err)
		}
		resp, err := h(st.Context(), req)
		if err != nil {
			return err
		}
		return st.Send(resp)
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/grpc")
	w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
	fail := func(code int, msg string) {
		w.Header().Set("Grpc-Status", strconv.Itoa(code))
		w.Header().Set("Grpc-Message", url.PathEscape(msg))
		w.WriteHeader(http.StatusOK)
	}
	ts := r.Header.Get(hdrTime)
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || time.Since(time.Unix(sec, 0)).Abs() > maxSkew ||
		!hmac.Equal([]byte(r.Header.Get(hdrSig)), []byte(signature(s.key, r.URL.Path, ts))) {
		fail(Unauthenticated, "invalid or expired internode signature (do all nodes use the same root credentials and synchronized clocks?)")
		return
	}
	s.mu.RLock()
	h := s.handlers[r.URL.Path]
	s.mu.RUnlock()
	if h == nil {
		fail(12, "unknown method "+r.URL.Path) // UNIMPLEMENTED
		return
	}
	fl, _ := w.(http.Flusher)
	ctx := r.Context()
	span := Telemetry.Start(ctx, "rpc "+r.URL.Path, otel.KindServer, r)
	if span != nil {
		ctx = otel.ContextWithSpan(ctx, span)
		defer span.End()
	}
	st := &Stream{ctx: ctx, body: bufio.NewReaderSize(r.Body, 256<<10), w: w, fl: fl}
	w.WriteHeader(http.StatusOK)
	err = h(st)
	if err != nil {
		span.SetError(err.Error())
	}
	code, msg := OK, ""
	if err != nil {
		code, msg = Code(err), err.Error()
		var e *Error
		if errors.As(err, &e) {
			msg = e.Msg
		}
		if code == Unknown {
			code = Internal
		}
	}
	w.Header().Set("Grpc-Status", strconv.Itoa(code))
	if msg != "" {
		w.Header().Set("Grpc-Message", url.PathEscape(msg))
	}
}

// ---------------------------------------------------------------- client

// Client calls methods on one node.
type Client struct {
	base string // scheme://host:port
	key  []byte
	hc   *http.Client
	// Header is added to every request (e.g. Authorization for plugins).
	// Without a key, requests carry no internal signature, so the client
	// can talk to any gRPC server.
	Header http.Header
}

// NewTransport returns an HTTP/2 transport: h2c for http:// and TLS (with the
// given config, e.g. a client certificate) for https://.
func NewTransport(tlsCfg *tls.Config) *http.Transport {
	t := &http.Transport{
		TLSClientConfig:     tlsCfg,
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: 16,
	}
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP2(true)
	t.Protocols.SetUnencryptedHTTP2(true)
	return t
}

// NewClient returns a client for base (e.g. http://node2:9000).
func NewClient(base string, key []byte, t http.RoundTripper) *Client {
	return &Client{base: strings.TrimRight(base, "/"), key: key, hc: &http.Client{Transport: t}}
}

// Base returns the node URL.
func (c *Client) Base() string { return c.base }

func (c *Client) newRequest(ctx context.Context, method string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+method, body)
	if err != nil {
		return nil, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/grpc+proto")
	req.Header.Set("Te", "trailers")
	if c.key != nil {
		req.Header.Set(hdrTime, ts)
		req.Header.Set(hdrSig, signature(c.key, method, ts))
	}
	for k, v := range c.Header {
		req.Header[k] = v
	}
	if p := otel.SpanFromContext(ctx); p != nil {
		req.Header.Set("Traceparent", p.TraceParent())
	}
	return req, nil
}

// unavailable wraps transport errors.
func unavailable(err error) error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Code: Canceled, Msg: err.Error()}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: DeadlineExceeded, Msg: err.Error()}
	}
	return &Error{Code: Unavailable, Msg: err.Error()}
}

func status(resp *http.Response) error {
	code, _ := strconv.Atoi(resp.Trailer.Get("Grpc-Status"))
	if resp.Trailer.Get("Grpc-Status") == "" {
		// Trailers-only response: the status is in the headers.
		if v := resp.Header.Get("Grpc-Status"); v != "" {
			code, _ = strconv.Atoi(v)
			msg, _ := url.PathUnescape(resp.Header.Get("Grpc-Message"))
			if code != OK {
				return &Error{Code: code, Msg: msg}
			}
			return nil
		}
		return &Error{Code: Internal, Msg: "missing grpc-status"}
	}
	if code == OK {
		return nil
	}
	msg, _ := url.PathUnescape(resp.Trailer.Get("Grpc-Message"))
	return &Error{Code: code, Msg: msg}
}

func checkResponse(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return &Error{Code: Unavailable, Msg: fmt.Sprintf("node answered HTTP %d (is it a Pinion server of the same deployment?)", resp.StatusCode)}
	}
	if v := resp.Header.Get("Grpc-Status"); v != "" && v != "0" {
		return status(resp)
	}
	return nil
}

// Unary sends one request and returns one response.
func (c *Client) Unary(ctx context.Context, method string, req []byte) ([]byte, error) {
	var buf strings.Builder
	_ = WriteFrame(&buf, req)
	hr, err := c.newRequest(ctx, method, strings.NewReader(buf.String()))
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(hr)
	if err != nil {
		return nil, unavailable(err)
	}
	defer resp.Body.Close()
	if err := checkResponse(resp); err != nil {
		return nil, err
	}
	msg, err := ReadFrame(resp.Body)
	if err != nil && err != io.EOF {
		return nil, unavailable(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := status(resp); err != nil {
		return nil, err
	}
	return msg, nil
}

// ClientStream is an in-progress client-streaming call.
type ClientStream struct {
	pw   *io.PipeWriter
	bw   *bufio.Writer
	done chan struct{}
	resp []byte
	err  error
}

// SendStream starts a client-streaming call: send messages with Send, then
// CloseAndRecv for the response.
func (c *Client) SendStream(ctx context.Context, method string) (*ClientStream, error) {
	pr, pw := io.Pipe()
	hr, err := c.newRequest(ctx, method, pr)
	if err != nil {
		return nil, err
	}
	cs := &ClientStream{pw: pw, bw: bufio.NewWriterSize(pw, 256<<10), done: make(chan struct{})}
	go func() {
		defer close(cs.done)
		resp, err := c.hc.Do(hr)
		if err != nil {
			cs.err = unavailable(err)
			pr.CloseWithError(cs.err)
			return
		}
		defer resp.Body.Close()
		if err := checkResponse(resp); err != nil {
			cs.err = err
			pr.CloseWithError(err)
			return
		}
		msg, err := ReadFrame(resp.Body)
		if err != nil && err != io.EOF {
			cs.err = unavailable(err)
			pr.CloseWithError(cs.err)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		if err := status(resp); err != nil {
			cs.err = err
			pr.CloseWithError(err)
			return
		}
		cs.resp = msg
	}()
	return cs, nil
}

// Send writes one message.
func (cs *ClientStream) Send(msg []byte) error {
	if err := WriteFrame(cs.bw, msg); err != nil {
		return cs.failure(err)
	}
	return nil
}

func (cs *ClientStream) failure(err error) error {
	select {
	case <-cs.done:
		if cs.err != nil {
			return cs.err
		}
	default:
	}
	return unavailable(err)
}

// CloseAndRecv ends the request and waits for the response.
func (cs *ClientStream) CloseAndRecv() ([]byte, error) {
	if err := cs.bw.Flush(); err != nil {
		cs.pw.CloseWithError(err)
		<-cs.done
		return nil, cs.failure(err)
	}
	cs.pw.Close()
	<-cs.done
	return cs.resp, cs.err
}

// Abort cancels the call.
func (cs *ClientStream) Abort(err error) {
	cs.pw.CloseWithError(err)
	<-cs.done
}

// ServerStream is an in-progress server-streaming call.
type ServerStream struct {
	resp *http.Response
	body *bufio.Reader
}

// RecvStream sends one request and returns a stream of responses.
func (c *Client) RecvStream(ctx context.Context, method string, req []byte) (*ServerStream, error) {
	var buf strings.Builder
	_ = WriteFrame(&buf, req)
	hr, err := c.newRequest(ctx, method, strings.NewReader(buf.String()))
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(hr)
	if err != nil {
		return nil, unavailable(err)
	}
	if err := checkResponse(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return &ServerStream{resp: resp, body: bufio.NewReaderSize(resp.Body, 256<<10)}, nil
}

// Recv returns the next message, or io.EOF after a successful end.
func (s *ServerStream) Recv() ([]byte, error) {
	msg, err := ReadFrame(s.body)
	if err == io.EOF {
		_, _ = io.Copy(io.Discard, s.body)
		if serr := status(s.resp); serr != nil {
			return nil, serr
		}
		return nil, io.EOF
	}
	if err != nil {
		return nil, unavailable(err)
	}
	return msg, nil
}

// Close releases the stream.
func (s *ServerStream) Close() error { return s.resp.Body.Close() }
