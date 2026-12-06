// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !wasip1

package plugin

import (
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

// The gRPC side of ABI v1: listen on loopback, print the handshake line,
// serve pinion.plugin.v1.Plugin over h2c and require the bearer token from
// PINION_PLUGIN_TOKEN.

func logMessage(level int, msg string) {
	prefix := [...]string{"DEBUG", "INFO", "WARN", "ERROR"}[min(max(level, 0), 3)]
	fmt.Fprintln(os.Stderr, prefix+" "+msg) // the server logs a plugin's stderr
}

// Main serves the registered handlers as a gRPC plugin. It exits when the
// server stops the plugin, and when the server that started it is gone (it
// was killed or crashed).
func Main() {
	if os.Getenv("PINION_PLUGIN_PROTOCOL") != "1" {
		fmt.Fprintln(os.Stderr, "This is a Pinion plugin: Pinion starts it (runtime: grpc in pinion-plugin.yaml). See docs/plugins/abi-v1.md.")
		os.Exit(2)
	}
	go watchParent(time.Second, func() {
		logMessage(2, "the server that started this plugin is gone; exiting")
		os.Exit(0)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	if err := Serve(ln, os.Getenv("PINION_PLUGIN_TOKEN"), os.Stdout); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// watchParent calls gone once the process that started this one has ended.
// On Unix an orphan is handed to another process (init, launchd or a
// subreaper), so its parent ID changes. Windows keeps the old ID; there the
// server's job object ends its plugins, and this returns at once.
func watchParent(every time.Duration, gone func()) {
	if runtime.GOOS == "windows" {
		return
	}
	ppid := os.Getppid()
	if ppid <= 1 {
		return // started by init itself, or already an orphan: nothing to watch
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for range t.C {
		if os.Getppid() != ppid {
			gone()
			return
		}
	}
}

// Serve prints the handshake line for ln to out and serves the plugin
// (tests may call it directly).
func Serve(ln net.Listener, token string, out io.Writer) error {
	fmt.Fprintf(out, "pinion-plugin|1|tcp|%s\n", ln.Addr())
	srv := &http.Server{Handler: Handler(token)}
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetUnencryptedHTTP2(true)
	srv.Protocols.SetHTTP1(true)
	return srv.Serve(ln)
}

// gRPC status codes.
const (
	codeOK              = 0
	codeInvalidArgument = 3
	codeUnimplemented   = 12
	codeInternal        = 13
	codeUnauthenticated = 16
)

func readFrame(r io.Reader) ([]byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil // an empty request message
		}
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > 64<<20 {
		return nil, errors.New("message too large")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

// Handler returns the plugin's HTTP/2 handler.
func Handler(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(code int, msg string) {
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Grpc-Status", fmt.Sprint(code))
			w.Header().Set("Grpc-Message", url.PathEscape(msg))
			w.WriteHeader(http.StatusOK)
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			fail(codeUnauthenticated, "bad token")
			return
		}
		req, err := readFrame(r.Body)
		if err != nil {
			fail(codeInvalidArgument, err.Error())
			return
		}
		var res []byte
		switch r.URL.Path {
		case "/grpc.health.v1.Health/Check":
			res = []byte{8, 1} // SERVING
		case "/pinion.plugin.v1.Plugin/Info":
			res = info.Marshal()
		case "/pinion.plugin.v1.Plugin/BeforeWrite":
			if writeHandler == nil {
				fail(codeUnimplemented, "no hook/v1 handler")
				return
			}
			res = callWrite(req)
		case "/pinion.plugin.v1.Plugin/Transform":
			if transformHandler == nil {
				fail(codeUnimplemented, "no transform/v1 handler")
				return
			}
			res = callTransform(req)
		case "/pinion.plugin.v1.Plugin/OnEvents":
			if eventsHandler == nil {
				fail(codeUnimplemented, "no event-target/v1 handler")
				return
			}
			res = callEvents(req)
		case "/pinion.plugin.v1.Plugin/GenerateKey", "/pinion.plugin.v1.Plugin/Decrypt":
			if generateHandler == nil || decryptHandler == nil {
				fail(codeUnimplemented, "no kms/v1 handlers")
				return
			}
			var err error
			if strings.HasSuffix(r.URL.Path, "GenerateKey") {
				var in GenerateKeyRequest
				if err = in.Unmarshal(req); err == nil {
					var out *GenerateKeyResponse
					if out, err = generateHandler(&in); err == nil {
						res = out.Marshal()
					}
				}
			} else {
				var in DecryptRequest
				if err = in.Unmarshal(req); err == nil {
					var out *DecryptResponse
					if out, err = decryptHandler(&in); err == nil {
						res = out.Marshal()
					}
				}
			}
			if err != nil {
				fail(codeInternal, err.Error())
				return
			}
		default:
			if method, ok := strings.CutPrefix(r.URL.Path, "/pinion.plugin.v1.Plugin/"); ok && searchHandler != nil {
				out, known, err := callSearch(method, req)
				if known {
					if err != nil {
						fail(codeInternal, err.Error())
						return
					}
					res = out
					break
				}
			}
			fail(codeUnimplemented, "unknown method "+r.URL.Path)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		w.WriteHeader(http.StatusOK)
		var h [5]byte
		binary.BigEndian.PutUint32(h[1:], uint32(len(res)))
		_, _ = w.Write(h[:])
		_, _ = w.Write(res)
		w.Header().Set("Grpc-Status", "0")
		w.Header().Set("Grpc-Message", "")
	})
}
