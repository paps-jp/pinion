// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/paps-jp/pinion/internal/client"
)

// Alias is a named server.
type Alias struct {
	URL       string `json:"url"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
	Region    string `json:"region,omitempty"`
	// CAFile adds a trusted CA (e.g. the self-signed dev certificate).
	CAFile string `json:"caFile,omitempty"`
	// Insecure skips TLS verification (development only).
	Insecure bool `json:"insecure,omitempty"`
}

type configFile struct {
	Version int              `json:"version"`
	Aliases map[string]Alias `json:"aliases"`
}

func (a *App) configDir() string {
	if d := a.Getenv("PINION_CONFIG_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".pinion"
	}
	return filepath.Join(home, ".pinion")
}

func (a *App) loadConfig() (*configFile, error) {
	cf := &configFile{Version: 1, Aliases: map[string]Alias{}}
	raw, err := os.ReadFile(filepath.Join(a.configDir(), "config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return cf, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, cf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Join(a.configDir(), "config.json"), err)
	}
	if cf.Aliases == nil {
		cf.Aliases = map[string]Alias{}
	}
	return cf, nil
}

func (a *App) saveConfig(cf *configFile) error {
	if err := os.MkdirAll(a.configDir(), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(cf, "", "  ")
	p := filepath.Join(a.configDir(), "config.json")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// aliasFromEnv supports PINION_HOST_<alias> and mc's MC_HOST_<alias>
// (format: http://ACCESS_KEY:SECRET_KEY@host:port).
func (a *App) aliasFromEnv(name string) (Alias, bool) {
	for _, prefix := range []string{"PINION_HOST_", "MC_HOST_"} {
		v := a.Getenv(prefix + name)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.User == nil {
			continue
		}
		sk, _ := u.User.Password()
		al := Alias{AccessKey: u.User.Username(), SecretKey: sk}
		u.User = nil
		al.URL = u.String()
		return al, true
	}
	return Alias{}, false
}

func (a *App) lookupAlias(name string) (Alias, bool, error) {
	if al, ok := a.aliasFromEnv(name); ok {
		return al, true, nil
	}
	cf, err := a.loadConfig()
	if err != nil {
		return Alias{}, false, err
	}
	al, ok := cf.Aliases[name]
	return al, ok, nil
}

// target is a parsed CLI path: either local or ALIAS/BUCKET/KEY.
type target struct {
	Local  string
	Alias  string
	Bucket string
	Key    string
	c      *client.Client
}

func (t target) remote() bool { return t.Alias != "" }

func (t target) String() string {
	if !t.remote() {
		return t.Local
	}
	s := t.Alias
	if t.Bucket != "" {
		s += "/" + t.Bucket
	}
	if t.Key != "" {
		s += "/" + t.Key
	}
	return s
}

// parseTarget resolves arg. When mustRemote is set, an unknown alias is an
// error instead of a local path.
func (a *App) parseTarget(arg string, mustRemote bool) (target, error) {
	looksLocal := filepath.IsAbs(arg) || strings.HasPrefix(arg, ".") || strings.HasPrefix(arg, `\`) ||
		(len(arg) >= 2 && arg[1] == ':')
	if !looksLocal {
		name, rest, _ := strings.Cut(arg, "/")
		al, ok, err := a.lookupAlias(name)
		if err != nil {
			return target{}, err
		}
		if ok {
			c, err := client.New(al.URL, al.AccessKey, al.SecretKey, al.Region)
			if err != nil {
				return target{}, err
			}
			if err := c.SetTLS(al.CAFile, al.Insecure || a.Insecure); err != nil {
				return target{}, err
			}
			b, k, _ := strings.Cut(rest, "/")
			return target{Alias: name, Bucket: b, Key: k, c: c}, nil
		}
		if mustRemote {
			return target{}, usagef("unknown alias %q in %q; create it with `pinion alias set %s http://host:9000 ACCESS_KEY SECRET_KEY` "+
				"(`pinion server` registers \"local\" automatically)", name, arg, name)
		}
	}
	if mustRemote {
		return target{}, usagef("%q is a local path; expected ALIAS/BUCKET[/KEY]", arg)
	}
	return target{Local: arg}, nil
}

// validRegion accepts an empty region (us-east-1) or a name of lowercase
// letters, digits, '-' and '_' (us-east-1, ap-northeast-1, garage).
func validRegion(r string) bool {
	if len(r) > 64 {
		return false
	}
	for _, c := range r {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func runAlias(a *App, args []string) error {
	if len(args) == 0 {
		return usagef("missing subcommand")
	}
	cf, err := a.loadConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "set":
		fl := newFlags()
		caFile := fl.String("ca", "")
		region := fl.String("region", "")
		pos, err := fl.Parse(args[1:])
		if err != nil {
			return err
		}
		args = append([]string{"set"}, pos...)
		if len(args) != 5 {
			return usagef("alias set needs NAME URL ACCESS_KEY SECRET_KEY [--ca FILE] [--region REGION]")
		}
		if !validRegion(*region) {
			return usagef("--region %q: use a region name such as us-east-1 or ap-northeast-1", *region)
		}
		if *caFile != "" {
			if abs, err := filepath.Abs(*caFile); err == nil {
				*caFile = abs
			}
			if _, err := os.Stat(*caFile); err != nil {
				return usagef("--ca: %v", err)
			}
		}
		if strings.ContainsAny(args[1], `/\:`) {
			return usagef("alias names must not contain '/', '\\' or ':'")
		}
		if _, err := client.New(args[2], args[3], args[4], *region); err != nil {
			return usagef("%v", err)
		}
		cf.Aliases[args[1]] = Alias{URL: args[2], AccessKey: args[3], SecretKey: args[4], CAFile: *caFile, Region: *region}
		if err := a.saveConfig(cf); err != nil {
			return err
		}
		out := map[string]any{"status": "ok", "alias": args[1], "url": args[2]}
		if *region != "" {
			out["region"] = *region
		}
		a.emit(out, fmt.Sprintf("Added alias %q -> %s", args[1], args[2]))
	case "ls", "list":
		for name, al := range cf.Aliases {
			out := map[string]any{"alias": name, "url": al.URL, "accessKey": al.AccessKey}
			text := fmt.Sprintf("%-12s %s  (access key %s)", name, al.URL, al.AccessKey)
			if al.Region != "" {
				out["region"] = al.Region
				text = fmt.Sprintf("%-12s %s  (access key %s, region %s)", name, al.URL, al.AccessKey, al.Region)
			}
			a.emit(out, text)
		}
	case "rm", "remove":
		if len(args) != 2 {
			return usagef("alias rm needs NAME")
		}
		if _, ok := cf.Aliases[args[1]]; !ok {
			return fmt.Errorf("alias %q does not exist", args[1])
		}
		delete(cf.Aliases, args[1])
		if err := a.saveConfig(cf); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "removed": args[1]}, fmt.Sprintf("Removed alias %q", args[1]))
	default:
		return usagef("unknown alias subcommand %q", args[0])
	}
	return nil
}
