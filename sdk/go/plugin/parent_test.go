// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !wasip1 && !windows

package plugin

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// A plugin ends when the server that started it is killed: the test binary
// plays the server (parent) and the plugin (child), which writes the time to
// a file while it runs.
func TestPluginEndsWhenServerIsGone(t *testing.T) {
	beat := filepath.Join(t.TempDir(), "beat")
	parent := exec.Command(os.Args[0], "-test.run=^TestHelperParentWatch$")
	parent.Env = append(os.Environ(), "PINION_SDK_TEST=parent", "PINION_SDK_BEAT="+beat)
	out, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer parent.Process.Kill()
	sc := bufio.NewScanner(out)
	if !sc.Scan() {
		t.Fatal("the parent did not start the child")
	}
	if _, err := strconv.Atoi(sc.Text()); err != nil {
		t.Fatalf("parent said %q", sc.Text())
	}
	read := func() string { b, _ := os.ReadFile(beat); return string(b) }
	for deadline := time.Now().Add(10 * time.Second); read() == ""; {
		if time.Now().After(deadline) {
			t.Fatal("the child does not run")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	for deadline := time.Now().Add(10 * time.Second); ; {
		before := read()
		time.Sleep(400 * time.Millisecond)
		if read() == before {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin still runs after the server was killed")
		}
	}
}

// TestHelperParentWatch is the parent or the child of the test above.
func TestHelperParentWatch(t *testing.T) {
	switch os.Getenv("PINION_SDK_TEST") {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestHelperParentWatch$")
		child.Env = append(os.Environ(), "PINION_SDK_TEST=child")
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		os.Stdout.WriteString(strconv.Itoa(child.Process.Pid) + "\n")
		time.Sleep(time.Minute) // until killed
		os.Exit(0)
	case "child":
		go watchParent(50*time.Millisecond, func() { os.Exit(0) })
		for end := time.Now().Add(time.Minute); time.Now().Before(end); {
			os.WriteFile(os.Getenv("PINION_SDK_BEAT"), []byte(time.Now().Format(time.RFC3339Nano)), 0o600)
			time.Sleep(50 * time.Millisecond)
		}
		os.Exit(0)
	}
}
