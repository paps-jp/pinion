// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import "testing"

func TestRegisterLocalAliasReplacesOwnURLs(t *testing.T) {
	dir := t.TempDir()
	a := &App{Env: Env{Getenv: func(k string) string {
		if k == "PINION_CONFIG_DIR" {
			return dir
		}
		return ""
	}}}
	local := func() string {
		cf, err := a.loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		return cf.Aliases["local"].URL
	}
	if ok, err := a.registerLocalAlias("http://127.0.0.1:9000", "admin", "password1", ""); !ok || err != nil {
		t.Fatalf("first registration: %v %v", ok, err)
	}
	// The same server, now with the cluster certificate: the alias it
	// registered at its loopback address moves to the advertised address.
	if ok, err := a.registerLocalAlias("https://node1:9000", "admin", "password1", "/ca.crt",
		"http://127.0.0.1:9000", "https://127.0.0.1:9000"); !ok || err != nil || local() != "https://node1:9000" {
		t.Fatalf("replace: %v %v %s", ok, err, local())
	}
	// An alias the user pointed elsewhere stays.
	cf, _ := a.loadConfig()
	cf.Aliases["local"] = Alias{URL: "https://other:9000"}
	if err := a.saveConfig(cf); err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.registerLocalAlias("https://node1:9000", "admin", "password1", "",
		"http://127.0.0.1:9000", "https://127.0.0.1:9000"); ok || local() != "https://other:9000" {
		t.Fatalf("user alias replaced: %s", local())
	}
}
