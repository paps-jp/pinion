// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseServiceArgs(t *testing.T) {
	for _, c := range []struct {
		args   []string
		sub    string
		o      serviceOpts
		server []string
		err    string
	}{
		{args: []string{"install"}, sub: "install", o: serviceOpts{name: "pinion"}},
		{args: []string{"install", "--name", "s3", `D:\data`, "--address", ":9100", "--manual"}, sub: "install",
			o: serviceOpts{name: "s3", manual: true}, server: []string{`D:\data`, "--address", ":9100"}},
		{args: []string{"install", "server", `D:\data`, "--config-dir=E:\\cfg"}, sub: "install",
			o: serviceOpts{name: "pinion", configDir: `E:\cfg`}, server: []string{`D:\data`}},
		{args: []string{"install", "--", "--name", "x"}, sub: "install", o: serviceOpts{name: "pinion"}, server: []string{"--name", "x"}},
		{args: []string{"run", "--name", "pinion", "--config-dir", `C:\ProgramData\pinion`, "--", "server", `D:\data`}, sub: "run",
			o: serviceOpts{name: "pinion", configDir: `C:\ProgramData\pinion`}, server: []string{`D:\data`}},
		{args: []string{"status", "--name=s3"}, sub: "status", o: serviceOpts{name: "s3"}},
		{args: []string{"start", `D:\data`}, err: "unexpected"},
		{args: []string{"stop", "--manual"}, err: "unexpected"},
		{args: []string{"install", "--name", "a b"}, err: "invalid service name"},
		{args: []string{"install", "--name"}, err: "needs a value"},
		{args: nil, err: "expected"},
	} {
		sub, o, server, err := parseServiceArgs(c.args)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: error %v, want %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil || sub != c.sub || o != c.o || !reflect.DeepEqual(server, c.server) {
			t.Errorf("%q: got %q %+v %q %v", c.args, sub, o, server, err)
		}
	}
}

func TestWinQuote(t *testing.T) {
	for in, want := range map[string]string{
		`D:\data`:                       `D:\data`,
		`C:\Program Files\Pinion\x.exe`: `"C:\Program Files\Pinion\x.exe"`,
		``:                              `""`,
		`a"b`:                           `"a\"b"`,
		`C:\dir with space\`:            `"C:\dir with space\\"`,
		`x\"y z`:                        `"x\\\"y z"`,
	} {
		if got := winQuote(in); got != want {
			t.Errorf("winQuote(%q) = %s, want %s", in, got, want)
		}
	}
	got := serviceCommand(`C:\Program Files\Pinion\pinion.exe`, serviceOpts{name: "pinion", configDir: `C:\ProgramData\pinion`}, []string{`D:\my data`, "--address", ":9000"})
	want := `"C:\Program Files\Pinion\pinion.exe" service run --name pinion --config-dir C:\ProgramData\pinion -- server "D:\my data" --address :9000`
	if got != want {
		t.Errorf("serviceCommand:\n got %s\nwant %s", got, want)
	}
}

func TestParseEnvFile(t *testing.T) {
	in := "\xef\xbb\xbf# root\r\nPINION_ROOT_USER=admin\r\n\r\n  PINION_ROOT_PASSWORD = \"pass word\" \r\nexport PINION_REGION='ap-1'\nEMPTY=\n"
	got, err := parseEnvFile(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{"PINION_ROOT_USER", "admin"}, {"PINION_ROOT_PASSWORD", "pass word"}, {"PINION_REGION", "ap-1"}, {"EMPTY", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := parseEnvFile(strings.NewReader("A=1\nnot a setting\n")); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("bad line: %v", err)
	}
}

func TestServiceLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pinion.log")
	l, err := openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	rotated := 0
	l.onRotate = func(*os.File) { rotated++ }
	line := strings.Repeat("x", 39) + "\n"
	for range 6 {
		if _, err := l.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	if rotated != 2 || len(cur) != 80 || len(old) != 80 {
		t.Errorf("rotated %d times, current %d bytes, old %d bytes", rotated, len(cur), len(old))
	}
	if got := tailLines(path, 1); len(got) != 1 || got[0] != line[:39] {
		t.Errorf("tail %q", got)
	}
}
