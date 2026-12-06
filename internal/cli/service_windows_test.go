// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build windows

package cli

import (
	"strings"
	"syscall"
	"testing"
)

// The command line written at install time reads back as the same
// arguments, and its folder is found again.
func TestServiceCommandRoundTrip(t *testing.T) {
	o := serviceOpts{name: "pinion", configDir: `C:\Program Data\pin "x"\`}
	server := []string{`D:\my data\`, "--address", ":9000", `a"b`, ""}
	cmd := serviceCommand(`C:\Program Files\Pinion\pinion.exe`, o, server)
	p, _ := syscall.UTF16PtrFromString(cmd)
	var argc int32
	argv, err := syscall.CommandLineToArgv(p, &argc)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for i := range int(argc) {
		got = append(got, syscall.UTF16ToString((*argv[i])[:]))
	}
	want := append([]string{`C:\Program Files\Pinion\pinion.exe`, "service", "run", "--name", "pinion", "--config-dir", o.configDir, "--", "server"}, server...)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("read back\n%q\nwant\n%q", got, want)
	}
	if d := installedDir(serviceOpts{configDir: "fallback"}, cmd); d != o.configDir {
		t.Errorf("installedDir = %q", d)
	}
}
