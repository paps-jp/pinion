// SPDX-License-Identifier: MIT OR Apache-2.0

// Command grpcguest is a gRPC plugin for tests: it denies keys containing
// "secret", exits on keys containing "crash" and fails on "fail".
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/rpc"
)

func xorPad(b, ctx []byte) []byte {
	pad := sha256.Sum256(append([]byte("test-kms:"), ctx...))
	out := make([]byte, len(b))
	for i := range b {
		out[i] = b[i] ^ pad[i%32]
	}
	return out
}

func main() {
	token := os.Getenv("PINION_PLUGIN_TOKEN")
	if os.Getenv("PINION_ROOT_PASSWORD") != "" {
		fmt.Fprintln(os.Stderr, "leaked the root password")
		os.Exit(2)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	fmt.Printf("pinion-plugin|1|tcp|%s\n", ln.Addr())
	fmt.Println("plugin ready")
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("Grpc-Status", "16")
			w.WriteHeader(200)
			return
		}
		req, _ := rpc.ReadFrame(r.Body)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		var out []byte
		status := "0"
		switch r.URL.Path {
		case "/pinion.plugin.v1.Plugin/Info":
			out = (&plugin.InfoResponse{Name: "grpcguest", Version: "1.0.0", APIs: []string{"hook/v1"}}).Marshal()
		case "/grpc.health.v1.Health/Check":
			out = []byte{8, 1}
		case "/pinion.plugin.v1.Plugin/BeforeWrite":
			var wr plugin.WriteRequest
			_ = wr.Unmarshal(req)
			switch {
			case strings.Contains(wr.Key, "crash"):
				os.Exit(1)
			case strings.Contains(wr.Key, "fail"):
				status = "13"
			case strings.Contains(wr.Key, "secret"):
				out = (&plugin.WriteResponse{Reason: "no secrets (" + wr.Config["team"] + ")"}).Marshal()
			default:
				out = (&plugin.WriteResponse{Allow: true}).Marshal()
			}
		case "/pinion.plugin.v1.Plugin/GenerateKey":
			var gr plugin.GenerateKeyRequest
			_ = gr.Unmarshal(req)
			key := make([]byte, 32)
			_, _ = rand.Read(key)
			// "Seal" by XOR with a fixed pad bound to the context (tests only).
			out = (&plugin.GenerateKeyResponse{Plaintext: key, Ciphertext: xorPad(key, gr.Context)}).Marshal()
		case "/pinion.plugin.v1.Plugin/Decrypt":
			var dr plugin.DecryptRequest
			_ = dr.Unmarshal(req)
			out = (&plugin.DecryptResponse{Plaintext: xorPad(dr.Ciphertext, dr.Context)}).Marshal()
		default:
			status = "12"
		}
		w.WriteHeader(200)
		if status == "0" {
			_ = rpc.WriteFrame(w, out)
		}
		w.Header().Set("Grpc-Status", status)
		w.Header().Set("Grpc-Message", "")
	})}
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetUnencryptedHTTP2(true)
	_ = srv.Serve(ln)
}
