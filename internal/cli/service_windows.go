// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/paps-jp/pinion/internal/winsvc"
)

const (
	serviceLogMax   = 32 << 20 // per file; one old file is kept
	serviceEnvFile  = "pinion.env"
	serviceLogFile  = "pinion.log"
	serviceStartMax = 30 * time.Second
	serviceStopMax  = 60 * time.Second
)

func runServiceOS(a *App, sub string, o serviceOpts, server []string) error {
	if o.configDir == "" {
		o.configDir = defaultServiceDir(o.name)
	}
	switch sub {
	case "install":
		return serviceInstall(a, o, server)
	case "uninstall", "remove":
		return serviceUninstall(a, o)
	case "start":
		return serviceStart(a, o)
	case "stop":
		return serviceStop(a, o)
	case "status":
		return serviceStatus(a, o)
	case "run":
		return serviceRun(o, server)
	}
	return usagef("unknown service command %q (expected `pinion %s`)", sub, serviceUsage)
}

func defaultServiceDir(name string) string {
	base := os.Getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, name)
}

// serviceErr explains the service manager's usual refusals.
func serviceErr(o serviceOpts, err error) error {
	switch {
	case errors.Is(err, winsvc.ErrAccessDenied):
		return fmt.Errorf("%w\n\nManaging services needs an administrator: open PowerShell with \"Run as administrator\" and run the command again", err)
	case errors.Is(err, winsvc.ErrNotInstalled):
		return fmt.Errorf("no service named %q is installed (pinion service install%s)", o.name, nameFlag(o))
	case errors.Is(err, winsvc.ErrMarkedDelete):
		return fmt.Errorf("the service %q is being removed; close the Services window (services.msc) and any tool that has it open, then try again", o.name)
	}
	return err
}

func serviceInstall(a *App, o serviceOpts, server []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.Abs(exe); err != nil {
		return err
	}
	if o.configDir, err = filepath.Abs(o.configDir); err != nil {
		return err
	}
	display := "Pinion"
	if o.name != "pinion" {
		display = "Pinion (" + o.name + ")"
	}
	cmd := serviceCommand(exe, o, server)
	err = winsvc.Install(winsvc.Config{
		Name:        o.name,
		DisplayName: display,
		Description: "Pinion object storage (S3 compatible). Settings, log and data: " + o.configDir,
		Command:     cmd,
		Manual:      o.manual,
	})
	if errors.Is(err, winsvc.ErrExists) {
		return fmt.Errorf("a service named %q is already installed; to change it, run `pinion service uninstall --name %s` first (the data is kept)", o.name, o.name)
	}
	if err != nil {
		return serviceErr(o, err)
	}
	if err := os.MkdirAll(o.configDir, 0o700); err == nil {
		err = winsvc.SecureDir(o.configDir)
	}
	if err != nil {
		_ = winsvc.Remove(o.name)
		return fmt.Errorf("prepare %s: %w", o.configDir, err)
	}
	w := a.Stdout
	start := "at boot"
	if o.manual {
		start = "when started with `pinion service start`"
	}
	fmt.Fprintf(w, "Installed the Windows service %q. It runs as LocalSystem and starts %s.\n", o.name, start)
	fmt.Fprintf(w, "  Command:  %s\n", cmd)
	fmt.Fprintf(w, "  Folder:   %s (SYSTEM and Administrators only)\n", o.configDir)
	fmt.Fprintf(w, "  Settings: %s (optional; KEY=VALUE lines such as PINION_ROOT_USER, PINION_ROOT_PASSWORD)\n", filepath.Join(o.configDir, serviceEnvFile))
	fmt.Fprintf(w, "  Log:      %s\n", filepath.Join(o.configDir, serviceLogFile))
	if !hasDataArg(server) {
		fmt.Fprintf(w, "  Data:     %s\n", filepath.Join(o.configDir, "data"))
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(strings.ToLower(exe), strings.ToLower(home)+`\`) {
		fmt.Fprintf(w, "\nNote: the service runs %s from your user folder. For a lasting install, install Pinion for every user (irm https://paps-jp.github.io/pinion/install.ps1 | iex, as administrator, puts it in C:\\Program Files\\Pinion) and install the service from there.\n", exe)
	}
	fmt.Fprintf(w, "\nTo choose the root user and password, write them to the settings file before the first start. Then start the service:\n  pinion service start%s\n", nameFlag(o))
	return nil
}

func nameFlag(o serviceOpts) string {
	if o.name == "pinion" {
		return ""
	}
	return " --name " + o.name
}

// hasDataArg reports whether the server arguments name drives (a word that
// is not a flag or a flag's value) or PINION_VOLUMES is meant to.
func hasDataArg(server []string) bool {
	for i := 0; i < len(server); i++ {
		s := server[i]
		if strings.HasPrefix(s, "-") {
			if !strings.Contains(s, "=") && i+1 < len(server) && !strings.HasPrefix(server[i+1], "-") && !isBoolServerFlag(s) {
				i++ // the flag's value
			}
			continue
		}
		return true
	}
	return false
}

func isBoolServerFlag(s string) bool {
	switch strings.TrimLeft(s, "-") {
	case "dev", "tls", "no-alias", "insecure", "json":
		return true
	}
	return false
}

// installedDir reads the folder of an installed service from its command
// line (--config-dir), falling back to the default.
func installedDir(o serviceOpts, command string) string {
	p, err := syscall.UTF16PtrFromString(command)
	if err != nil {
		return o.configDir
	}
	var argc int32
	argv, err := syscall.CommandLineToArgv(p, &argc)
	if err != nil {
		return o.configDir
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(argv))))
	args := make([]string, argc)
	for i := range args {
		args[i] = syscall.UTF16ToString((*argv[i])[:])
	}
	for i, s := range args {
		if s == "--" {
			break
		}
		if s == "--config-dir" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return o.configDir
}

func serviceStart(a *App, o serviceOpts) error {
	info, err := winsvc.Status(o.name)
	if err != nil {
		return serviceErr(o, err)
	}
	logPath := filepath.Join(installedDir(o, info.Command), serviceLogFile)
	if info.State == "running" {
		fmt.Fprintf(a.Stdout, "The service %q is already running (process %d). Log: %s\n", o.name, info.PID, logPath)
		return nil
	}
	if err := winsvc.Start(o.name); err != nil && !errors.Is(err, winsvc.ErrRunning) {
		return serviceErr(o, err)
	}
	info, err = winsvc.Wait(o.name, serviceStartMax, "running", "stopped")
	if err == nil && info.State == "running" {
		// A server that cannot start (a port in use, a drive missing)
		// stops within moments.
		info, err = winsvc.Wait(o.name, 3*time.Second, "stopped")
	}
	if err != nil {
		return serviceErr(o, err)
	}
	if info.State != "running" {
		msg := fmt.Sprintf("the service %q did not start (state %s", o.name, info.State)
		if info.ExitCode != 0 {
			msg += fmt.Sprintf(", exit code %d", info.ExitCode)
		}
		msg += "). The end of " + logPath + ":"
		for _, l := range tailLines(logPath, 15) {
			msg += "\n  " + l
		}
		return errors.New(msg)
	}
	fmt.Fprintf(a.Stdout, "The service %q is running (process %d). Log: %s\n", o.name, info.PID, logPath)
	return nil
}

func serviceStop(a *App, o serviceOpts) error {
	err := winsvc.Stop(o.name)
	if errors.Is(err, winsvc.ErrNotActive) {
		fmt.Fprintf(a.Stdout, "The service %q is not running.\n", o.name)
		return nil
	}
	if err != nil {
		return serviceErr(o, err)
	}
	info, err := winsvc.Wait(o.name, serviceStopMax, "stopped")
	if err != nil {
		return serviceErr(o, err)
	}
	if info.State != "stopped" {
		return fmt.Errorf("the service %q is still %s after %s", o.name, info.State, serviceStopMax)
	}
	fmt.Fprintf(a.Stdout, "Stopped the service %q.\n", o.name)
	return nil
}

func serviceUninstall(a *App, o serviceOpts) error {
	info, err := winsvc.Status(o.name)
	if err != nil {
		return serviceErr(o, err)
	}
	dir := installedDir(o, info.Command)
	if info.State != "stopped" {
		if err := serviceStop(a, o); err != nil {
			return err
		}
	}
	if err := winsvc.Remove(o.name); err != nil {
		return serviceErr(o, err)
	}
	fmt.Fprintf(a.Stdout, "Removed the service %q. The settings, log and data in %s are kept; delete that folder to remove them.\n", o.name, dir)
	return nil
}

func serviceStatus(a *App, o serviceOpts) error {
	info, err := winsvc.Status(o.name)
	if err != nil {
		return serviceErr(o, err)
	}
	dir := installedDir(o, info.Command)
	start := "automatic"
	if info.Manual {
		start = "manual"
	}
	if a.JSON {
		a.printJSON(a.Stdout, map[string]any{"name": o.name, "state": info.State, "pid": info.PID, "start": start,
			"exitCode": info.ExitCode, "command": info.Command, "folder": dir, "log": filepath.Join(dir, serviceLogFile)})
		return nil
	}
	w := a.Stdout
	fmt.Fprintf(w, "Service:  %s\n", o.name)
	state := info.State
	if info.PID != 0 {
		state += fmt.Sprintf(" (process %d)", info.PID)
	}
	if info.ExitCode != 0 {
		state += fmt.Sprintf(", last exit code %d", info.ExitCode)
	}
	fmt.Fprintf(w, "State:    %s\n", state)
	fmt.Fprintf(w, "Start:    %s\n", start)
	fmt.Fprintf(w, "Command:  %s\n", info.Command)
	fmt.Fprintf(w, "Settings: %s\n", filepath.Join(dir, serviceEnvFile))
	fmt.Fprintf(w, "Log:      %s\n", filepath.Join(dir, serviceLogFile))
	return nil
}

// serviceRun is what the service manager starts: it runs `pinion server`
// with the log, the settings file and the folder of the service.
func serviceRun(o serviceOpts, server []string) error {
	if err := os.MkdirAll(o.configDir, 0o700); err != nil {
		return err
	}
	log, err := openLog(filepath.Join(o.configDir, serviceLogFile), serviceLogMax)
	if err != nil {
		return err
	}
	defer log.Close()
	_ = winsvc.RedirectStderr(log.File())
	log.onRotate = func(f *os.File) { _ = winsvc.RedirectStderr(f) }
	note := func(format string, args ...any) {
		fmt.Fprintf(log, "time=%s level=INFO msg=%q\n", time.Now().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
	}
	err = winsvc.Run(o.name, func(ctx context.Context) error {
		if err := serviceEnv(o.configDir); err != nil {
			fmt.Fprintf(log, "time=%s level=ERROR msg=%q\n", time.Now().Format(time.RFC3339Nano), err.Error())
			return err
		}
		note("service %s: starting pinion server %s", o.name, strings.Join(server, " "))
		// The alias "local" would land in the service's own folder, which
		// no user's CLI reads.
		code := Main(append([]string{"server", "--no-alias"}, server...), Env{Stdout: log, Stderr: log, Ctx: ctx})
		note("service %s: the server exited with code %d", o.name, code)
		if code != ExitOK {
			return fmt.Errorf("pinion server exited with code %d", code)
		}
		return nil
	})
	if errors.Is(err, winsvc.ErrNotAService) {
		return fmt.Errorf("`pinion service run` is started by Windows; use `pinion service start%s`", nameFlag(o))
	}
	return err
}

// serviceEnv prepares the server's environment: the service's folder as
// PINION_CONFIG_DIR and working directory, then the settings file.
func serviceEnv(dir string) error {
	if err := os.Setenv("PINION_CONFIG_DIR", dir); err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, serviceEnvFile)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	kv, err := parseEnvFile(f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range kv {
		if err := os.Setenv(p[0], p[1]); err != nil {
			return fmt.Errorf("%s: %s: %w", path, p[0], err)
		}
	}
	return nil
}
