// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
)

const serviceUsage = `service install [--name pinion] [--config-dir DIR] [--manual] [SERVER ARGS...] | service start|stop|status|uninstall [--name pinion]`

// The Windows service: `pinion service install` registers
// `pinion service run`, which the service manager starts and which runs
// `pinion server` with the arguments given at install time.

type serviceOpts struct {
	name      string
	configDir string
	manual    bool
}

var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$`)

// parseServiceArgs splits the arguments of `pinion service SUB ...` into
// the service's own flags and, for install and run, the arguments of
// `pinion server` (everything else, in order; `--` ends the service's
// flags).
func parseServiceArgs(args []string) (sub string, o serviceOpts, server []string, err error) {
	if len(args) == 0 {
		return "", o, nil, usagef("expected `pinion %s`", serviceUsage)
	}
	sub, args = args[0], args[1:]
	o.name = "pinion"
	takesServer := sub == "install" || sub == "run"
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if !takesServer {
				return "", o, nil, usagef("service %s takes no server arguments", sub)
			}
			server = append(server, args[i+1:]...)
			break
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		isFlag := strings.HasPrefix(a, "-")
		switch {
		case isFlag && (name == "name" || name == "config-dir"):
			if !hasVal {
				if i+1 >= len(args) {
					return "", o, nil, usagef("flag --%s needs a value", name)
				}
				i++
				val = args[i]
			}
			if name == "name" {
				o.name = val
			} else {
				o.configDir = val
			}
		case isFlag && name == "manual" && sub == "install":
			o.manual = !hasVal || val == "true" || val == "1"
		case takesServer:
			server = append(server, a)
		default:
			return "", o, nil, usagef("unexpected %q (expected `pinion %s`)", a, serviceUsage)
		}
	}
	if !serviceName.MatchString(o.name) {
		return "", o, nil, usagef("invalid service name %q (letters, digits, '-', '_' and '.')", o.name)
	}
	if len(server) > 0 && server[0] == "server" {
		server = server[1:] // `pinion service install server D:\data` reads naturally too
	}
	return sub, o, server, nil
}

// winQuote quotes one argument for a Windows command line, the way
// CommandLineToArgvW and the Go runtime read it back.
func winQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\v\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteByte(c)
	}
	b.WriteString(strings.Repeat(`\`, slashes)) // so that the closing quote stays a quote
	b.WriteByte('"')
	return b.String()
}

// serviceCommand is the command line the service manager runs.
func serviceCommand(exe string, o serviceOpts, server []string) string {
	parts := []string{winQuote(exe), "service", "run", "--name", winQuote(o.name), "--config-dir", winQuote(o.configDir), "--", "server"}
	for _, s := range server {
		parts = append(parts, winQuote(s))
	}
	return strings.Join(parts, " ")
}

// parseEnvFile reads KEY=VALUE lines (blank lines and lines starting with
// # are skipped; a value may be quoted). Notepad's byte order mark is
// ignored.
func parseEnvFile(r io.Reader) ([][2]string, error) {
	var out [][2]string
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Bytes()
		if n == 1 {
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
		}
		s := strings.TrimSpace(string(line))
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		s = strings.TrimPrefix(s, "export ")
		k, v, ok := strings.Cut(s, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || strings.ContainsAny(k, " \t") {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", n)
		}
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out = append(out, [2]string{k, v})
	}
	return out, sc.Err()
}

// logFile is the service's log: appended to, and moved to NAME.1 (one old
// file kept) when it grows past max bytes.
type logFile struct {
	mu       sync.Mutex
	path     string
	max      int64
	f        *os.File
	size     int64
	onRotate func(*os.File) // the new file, e.g. to send standard error there
}

func openLog(path string, max int64) (*logFile, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &logFile{path: path, max: max, f: f, size: st.Size()}, nil
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > 0 && l.size+int64(len(p)) > l.max {
		l.rotate()
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *logFile) rotate() {
	old := l.path + ".1"
	l.f.Close()
	_ = os.Remove(old)
	_ = os.Rename(l.path, old)
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil { // keep writing where we can
		if f, err = os.OpenFile(old, os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
			return
		}
	}
	l.f, l.size = f, 0
	if l.onRotate != nil {
		l.onRotate(f)
	}
}

// File is the file written now.
func (l *logFile) File() *os.File {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

// tailLines returns up to n last lines of a file.
func tailLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const chunk = 16 << 10
	if st, err := f.Stat(); err == nil && st.Size() > chunk {
		_, _ = f.Seek(-chunk, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	lines := strings.Split(strings.TrimRight(string(b), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	return lines
}

func runService(a *App, args []string) error {
	sub, o, server, err := parseServiceArgs(args)
	if err != nil {
		return err
	}
	return runServiceOS(a, sub, o, server)
}
