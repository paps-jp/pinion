// SPDX-License-Identifier: MIT OR Apache-2.0

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
)

// The test binary is also the worker: with SANDBOX_TEST_WORKER=1 it serves
// requests, and some keys misbehave on purpose.
func TestMain(m *testing.M) {
	if os.Getenv("SANDBOX_TEST_WORKER") == "1" {
		err := Serve(os.Stdin, os.Stdout, func(ct, key string, body []byte) ([]extract.Text, error) {
			switch key {
			case "crash.docx":
				os.Exit(3)
			case "hang.docx":
				time.Sleep(time.Hour)
			case "panic.docx":
				panic("reader bug")
			case "memory.docx":
				var keep [][]byte
				for {
					keep = append(keep, make([]byte, 16<<20))
					time.Sleep(time.Millisecond)
				}
			}
			return extract.Extract(ct, key, body)
		}, 64<<20)
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func pool() *Pool {
	return &Pool{Timeout: 2 * time.Second, Command: func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "SANDBOX_TEST_WORKER=1")
		return cmd
	}}
}

func reason(err error) string {
	var se *extract.SkipError
	if errors.As(err, &se) {
		return se.Reason
	}
	return ""
}

func TestPool(t *testing.T) {
	p := pool()
	defer p.Close()
	// In the plugin's process: no worker for text.
	ts, err := p.Extract("text/plain", "a.txt", []byte("請求書"))
	if err != nil || len(ts) != 1 || p.w != nil {
		t.Fatalf("text: %v %v (worker %v)", ts, err, p.w)
	}
	// Office in the worker; skips come back as skips.
	if _, err := p.Extract("", "broken.docx", []byte("PK not a zip")); reason(err) != "damaged-file" {
		t.Fatalf("damaged: %v", err)
	}
	for _, key := range []string{"crash.docx", "panic.docx", "hang.docx", "memory.docx"} {
		start := time.Now()
		_, err := p.Extract("", key, []byte("x"))
		if reason(err) != ReasonFailed {
			t.Fatalf("%s: %v", key, err)
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%s took %v", key, time.Since(start))
		}
		// The next object is extracted by a new worker.
		if _, err := p.Extract("", "broken.docx", []byte("PK")); reason(err) != "damaged-file" {
			t.Fatalf("after %s: %v", key, err)
		}
	}
	// A large body crosses the pipe.
	big := strings.Repeat("あ", 2<<20)
	if _, err := p.Extract("", "big.docx", []byte(big)); reason(err) != "damaged-file" {
		t.Fatalf("big: %v", err)
	}
}
