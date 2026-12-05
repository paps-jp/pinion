// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

const adminUsage = `admin info ALIAS
       pinion admin user    add ALIAS ACCESS_KEY [SECRET_KEY] [--policy p1,p2] | ls ALIAS | info ALIAS AK | rm ALIAS AK
                            | enable ALIAS AK | disable ALIAS AK | set-policy ALIAS AK p1,p2
       pinion admin group   add ALIAS NAME [--members a,b] [--policy p1,p2] | ls ALIAS | info ALIAS NAME | rm ALIAS NAME
                            | set-members ALIAS NAME a,b | set-policy ALIAS NAME p1,p2 | enable|disable ALIAS NAME
       pinion admin policy  ls ALIAS | info ALIAS NAME | create ALIAS NAME FILE | rm ALIAS NAME
                            | attach ALIAS NAME --user U | --group G | detach ALIAS NAME --user U | --group G
       pinion admin svcacct add ALIAS [--parent USER] [--name N] [--policy FILE] [--expiry 24h] | ls ALIAS [--parent USER]
                            | info ALIAS AK | rm ALIAS AK | enable|disable ALIAS AK
       pinion admin backup-config  ALIAS --out FILE --passphrase-env VAR
       pinion admin restore-config ALIAS FILE --passphrase-env VAR
       pinion admin heal ALIAS[/BUCKET[/PREFIX]] [--dry-run] [--deep] [--no-wait] | heal ALIAS --status
       pinion admin kms status ALIAS | kms key create ALIAS NAME | kms key ls ALIAS
       pinion admin convert status|start|pause ALIAS [--rate KEYS_PER_SECOND] [--workers N]   (MinIO takeover)
       pinion admin pool ls ALIAS | pool decommission|cancel ALIAS INDEX   (several pools)
       pinion admin pool add ALIAS http(s)://NODE{5...8}:9000/data{1...4}   (a running distributed deployment)`

func (a *App) adminClient(alias string) (*client.Client, error) {
	t, err := a.parseTarget(alias, true)
	if err != nil {
		return nil, err
	}
	if t.Bucket != "" {
		return nil, usagef("expected ALIAS, got %q", alias)
	}
	return t.c, nil
}

func runAdmin(a *App, args []string) error {
	if len(args) == 0 {
		return usagef("missing admin subcommand")
	}
	switch args[0] {
	case "info":
		return a.adminInfo(args[1:])
	case "user":
		return a.adminUser(args[1:])
	case "group":
		return a.adminGroup(args[1:])
	case "policy":
		return a.adminPolicy(args[1:])
	case "svcacct", "service-account":
		return a.adminSvcacct(args[1:])
	case "backup-config":
		return a.adminBackup(args[1:])
	case "restore-config":
		return a.adminRestore(args[1:])
	case "heal":
		return a.adminHeal(args[1:])
	case "kms":
		return a.adminKMS(args[1:])
	case "convert":
		return a.adminConvert(args[1:])
	case "pool":
		return a.adminPool(args[1:])
	}
	return usagef("unknown admin subcommand %q", args[0])
}

func need(args []string, n int, what string) error {
	if len(args) < n {
		return usagef("missing %s", what)
	}
	return nil
}

func (a *App) adminInfo(args []string) error {
	if err := need(args, 1, "ALIAS"); err != nil {
		return err
	}
	c, err := a.adminClient(args[0])
	if err != nil {
		return err
	}
	var info map[string]any
	if err := c.Admin(a.Ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, info)
		return nil
	}
	keys := make([]string, 0, len(info))
	for k := range info {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(a.Stdout, "%-16s %v\n", k+":", info[k])
	}
	return nil
}

type userJSON struct {
	AccessKey string   `json:"accessKey"`
	SecretKey string   `json:"secretKey,omitempty"`
	Status    string   `json:"status"`
	Policies  []string `json:"policies"`
}

func (a *App) adminUser(args []string) error {
	fl := newFlags()
	policy := fl.String("policy", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "subcommand and ALIAS"); err != nil {
		return err
	}
	sub := pos[0]
	c, err := a.adminClient(pos[1])
	if err != nil {
		return err
	}
	rest := pos[2:]
	switch sub {
	case "add":
		if err := need(rest, 1, "ACCESS_KEY"); err != nil {
			return err
		}
		req := map[string]any{"accessKey": rest[0], "policies": splitList(*policy)}
		if len(rest) > 1 {
			req["secretKey"] = rest[1]
		}
		var u userJSON
		if err := c.Admin(a.Ctx, http.MethodPost, "/users", nil, req, &u); err != nil {
			return err
		}
		txt := fmt.Sprintf("Added user `%s` (policies: %s).", u.AccessKey, strings.Join(u.Policies, ","))
		if len(rest) < 2 {
			txt += fmt.Sprintf("\nSecret key: %s   (shown once; store it now)", u.SecretKey)
		}
		a.emit(u, txt)
	case "ls":
		var out struct{ Users []userJSON }
		if err := c.Admin(a.Ctx, http.MethodGet, "/users", nil, nil, &out); err != nil {
			return err
		}
		for _, u := range out.Users {
			a.emit(u, fmt.Sprintf("%-9s %-24s %s", u.Status, u.AccessKey, strings.Join(u.Policies, ",")))
		}
	case "info", "rm", "enable", "disable", "set-policy":
		if err := need(rest, 1, "ACCESS_KEY"); err != nil {
			return err
		}
		path := "/users/" + url.PathEscape(rest[0])
		var u userJSON
		switch sub {
		case "info":
			err = c.Admin(a.Ctx, http.MethodGet, path, nil, nil, &u)
		case "rm":
			if err = c.Admin(a.Ctx, http.MethodDelete, path, nil, nil, nil); err == nil {
				a.emit(map[string]any{"status": "ok", "removed": rest[0]}, fmt.Sprintf("Removed user `%s`.", rest[0]))
				return nil
			}
		case "enable", "disable":
			err = c.Admin(a.Ctx, http.MethodPatch, path, nil, map[string]any{"status": sub + "d"}, &u)
		case "set-policy":
			if err := need(rest, 2, "POLICIES"); err != nil {
				return err
			}
			err = c.Admin(a.Ctx, http.MethodPatch, path, nil, map[string]any{"policies": splitList(rest[1])}, &u)
		}
		if err != nil {
			return err
		}
		a.emit(u, fmt.Sprintf("User `%s`: %s, policies: %s", u.AccessKey, u.Status, strings.Join(u.Policies, ",")))
	default:
		return usagef("unknown user subcommand %q", sub)
	}
	return nil
}

type groupJSON struct {
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Members  []string `json:"members"`
	Policies []string `json:"policies"`
}

func (a *App) adminGroup(args []string) error {
	fl := newFlags()
	members := fl.String("members", "")
	policy := fl.String("policy", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "subcommand and ALIAS"); err != nil {
		return err
	}
	sub := pos[0]
	c, err := a.adminClient(pos[1])
	if err != nil {
		return err
	}
	rest := pos[2:]
	show := func(g groupJSON) {
		a.emit(g, fmt.Sprintf("%-9s %-20s members: %s  policies: %s", g.Status, g.Name, strings.Join(g.Members, ","), strings.Join(g.Policies, ",")))
	}
	if sub == "ls" {
		var out struct{ Groups []groupJSON }
		if err := c.Admin(a.Ctx, http.MethodGet, "/groups", nil, nil, &out); err != nil {
			return err
		}
		for _, g := range out.Groups {
			show(g)
		}
		return nil
	}
	if err := need(rest, 1, "NAME"); err != nil {
		return err
	}
	path := "/groups/" + url.PathEscape(rest[0])
	var g groupJSON
	switch sub {
	case "add":
		ms, ps := splitList(*members), splitList(*policy)
		err = c.Admin(a.Ctx, http.MethodPost, "/groups", nil, map[string]any{"name": rest[0], "members": ms, "policies": ps}, &g)
	case "info":
		err = c.Admin(a.Ctx, http.MethodGet, path, nil, nil, &g)
	case "rm":
		if err = c.Admin(a.Ctx, http.MethodDelete, path, nil, nil, nil); err == nil {
			a.emit(map[string]any{"status": "ok", "removed": rest[0]}, fmt.Sprintf("Removed group `%s`.", rest[0]))
			return nil
		}
	case "set-members", "set-policy":
		if err := need(rest, 2, "LIST"); err != nil {
			return err
		}
		field := map[string]string{"set-members": "members", "set-policy": "policies"}[sub]
		err = c.Admin(a.Ctx, http.MethodPatch, path, nil, map[string]any{field: splitList(rest[1])}, &g)
	case "enable", "disable":
		err = c.Admin(a.Ctx, http.MethodPatch, path, nil, map[string]any{"status": sub + "d"}, &g)
	default:
		return usagef("unknown group subcommand %q", sub)
	}
	if err != nil {
		return err
	}
	show(g)
	return nil
}

func (a *App) adminPolicy(args []string) error {
	fl := newFlags()
	user := fl.String("user", "")
	group := fl.String("group", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "subcommand and ALIAS"); err != nil {
		return err
	}
	sub := pos[0]
	c, err := a.adminClient(pos[1])
	if err != nil {
		return err
	}
	rest := pos[2:]
	type policyJSON struct {
		Name     string          `json:"name"`
		Builtin  bool            `json:"builtin,omitempty"`
		Document json.RawMessage `json:"document"`
	}
	switch sub {
	case "ls":
		var out struct{ Policies []policyJSON }
		if err := c.Admin(a.Ctx, http.MethodGet, "/policies", nil, nil, &out); err != nil {
			return err
		}
		for _, p := range out.Policies {
			kind := "custom"
			if p.Builtin {
				kind = "built-in"
			}
			a.emit(map[string]any{"name": p.Name, "builtin": p.Builtin}, fmt.Sprintf("%-9s %s", kind, p.Name))
		}
		return nil
	case "info":
		if err := need(rest, 1, "NAME"); err != nil {
			return err
		}
		var p policyJSON
		if err := c.Admin(a.Ctx, http.MethodGet, "/policies/"+url.PathEscape(rest[0]), nil, nil, &p); err != nil {
			return err
		}
		a.emit(p, string(p.Document))
		return nil
	case "create":
		if err := need(rest, 2, "NAME and FILE"); err != nil {
			return err
		}
		doc, err := os.ReadFile(rest[1])
		if err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodPut, "/policies/"+url.PathEscape(rest[0]), nil, doc, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "policy": rest[0]}, fmt.Sprintf("Created policy `%s`.", rest[0]))
		return nil
	case "rm":
		if err := need(rest, 1, "NAME"); err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodDelete, "/policies/"+url.PathEscape(rest[0]), nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "removed": rest[0]}, fmt.Sprintf("Removed policy `%s`.", rest[0]))
		return nil
	case "attach", "detach":
		if err := need(rest, 1, "NAME"); err != nil {
			return err
		}
		if (*user == "") == (*group == "") {
			return usagef("give exactly one of --user or --group")
		}
		kind, name, path := "user", *user, "/users/"+url.PathEscape(*user)
		if *group != "" {
			kind, name, path = "group", *group, "/groups/"+url.PathEscape(*group)
		}
		var cur struct{ Policies []string }
		if err := c.Admin(a.Ctx, http.MethodGet, path, nil, nil, &cur); err != nil {
			return err
		}
		ps := cur.Policies
		if sub == "attach" {
			ps = append(ps, rest[0])
		} else {
			var keep []string
			for _, p := range ps {
				if p != rest[0] {
					keep = append(keep, p)
				}
			}
			ps = keep
		}
		if ps == nil {
			ps = []string{}
		}
		if err := c.Admin(a.Ctx, http.MethodPatch, path, nil, map[string]any{"policies": ps}, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "action": sub, "policy": rest[0], kind: name},
			fmt.Sprintf("Policy `%s` %sed %s %s `%s`.", rest[0], sub, map[string]string{"attach": "to", "detach": "from"}[sub], kind, name))
		return nil
	}
	return usagef("unknown policy subcommand %q", sub)
}

type svcJSON struct {
	AccessKey   string     `json:"accessKey"`
	SecretKey   string     `json:"secretKey,omitempty"`
	Parent      string     `json:"parent"`
	Name        string     `json:"name,omitempty"`
	Status      string     `json:"status"`
	Expiration  *time.Time `json:"expiration,omitempty"`
	Description string     `json:"description,omitempty"`
}

func (a *App) adminSvcacct(args []string) error {
	fl := newFlags()
	parent := fl.String("parent", "")
	name := fl.String("name", "")
	policyFile := fl.String("policy", "")
	expiry := fl.String("expiry", "")
	desc := fl.String("description", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "subcommand and ALIAS"); err != nil {
		return err
	}
	sub := pos[0]
	c, err := a.adminClient(pos[1])
	if err != nil {
		return err
	}
	rest := pos[2:]
	show := func(s svcJSON) string {
		exp := "never"
		if s.Expiration != nil {
			exp = s.Expiration.Local().Format(time.RFC3339)
		}
		return fmt.Sprintf("%-9s %-22s parent: %s  name: %s  expires: %s", s.Status, s.AccessKey, s.Parent, s.Name, exp)
	}
	switch sub {
	case "add":
		req := map[string]any{"parent": *parent, "name": *name, "description": *desc}
		if *policyFile != "" {
			doc, err := os.ReadFile(*policyFile)
			if err != nil {
				return err
			}
			req["policy"] = json.RawMessage(doc)
		}
		if *expiry != "" {
			d, err := time.ParseDuration(*expiry)
			if err != nil {
				return usagef("invalid --expiry: %v", err)
			}
			req["expiration"] = time.Now().Add(d).UTC()
		}
		var s svcJSON
		if err := c.Admin(a.Ctx, http.MethodPost, "/service-accounts", nil, req, &s); err != nil {
			return err
		}
		a.emit(s, show(s)+fmt.Sprintf("\nAccess key: %s\nSecret key: %s   (shown once; store it now)", s.AccessKey, s.SecretKey))
	case "ls":
		var out struct {
			ServiceAccounts []svcJSON `json:"serviceAccounts"`
		}
		path := "/service-accounts"
		if *parent != "" {
			path += "?parent=" + url.QueryEscape(*parent)
		}
		if err := c.Admin(a.Ctx, http.MethodGet, path, nil, nil, &out); err != nil {
			return err
		}
		for _, s := range out.ServiceAccounts {
			a.emit(s, show(s))
		}
	case "info", "rm", "enable", "disable":
		if err := need(rest, 1, "ACCESS_KEY"); err != nil {
			return err
		}
		path := "/service-accounts/" + url.PathEscape(rest[0])
		var s svcJSON
		switch sub {
		case "info":
			err = c.Admin(a.Ctx, http.MethodGet, path, nil, nil, &s)
		case "rm":
			if err = c.Admin(a.Ctx, http.MethodDelete, path, nil, nil, nil); err == nil {
				a.emit(map[string]any{"status": "ok", "removed": rest[0]}, fmt.Sprintf("Removed service account `%s`.", rest[0]))
				return nil
			}
		default:
			err = c.Admin(a.Ctx, http.MethodPatch, path, nil, map[string]any{"status": sub + "d"}, &s)
		}
		if err != nil {
			return err
		}
		a.emit(s, show(s))
	default:
		return usagef("unknown svcacct subcommand %q", sub)
	}
	return nil
}

func (a *App) passphraseFrom(env string) (string, error) {
	if env == "" {
		return "", usagef("--passphrase-env VAR is required (the passphrase is read from that environment variable, never from the command line)")
	}
	p := a.Getenv(env)
	if len(p) < 12 {
		return "", usagef("the environment variable %s must hold a passphrase of at least 12 characters", env)
	}
	return p, nil
}

func (a *App) adminBackup(args []string) error {
	fl := newFlags()
	out := fl.String("out", "")
	penv := fl.String("passphrase-env", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "ALIAS"); err != nil {
		return err
	}
	if *out == "" {
		return usagef("--out FILE is required")
	}
	pass, err := a.passphraseFrom(*penv)
	if err != nil {
		return err
	}
	c, err := a.adminClient(pos[0])
	if err != nil {
		return err
	}
	var blob []byte
	if err := c.Admin(a.Ctx, http.MethodGet, "/config/backup", http.Header{"X-Pinion-Passphrase": {pass}}, nil, &blob); err != nil {
		return err
	}
	if err := os.WriteFile(*out, blob, 0o600); err != nil {
		return err
	}
	a.emit(map[string]any{"status": "ok", "file": *out, "bytes": len(blob)},
		fmt.Sprintf("Wrote an encrypted configuration backup (IAM and bucket settings) to %s.", *out))
	return nil
}

func (a *App) adminRestore(args []string) error {
	fl := newFlags()
	penv := fl.String("passphrase-env", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if err := need(pos, 2, "ALIAS and FILE"); err != nil {
		return err
	}
	pass, err := a.passphraseFrom(*penv)
	if err != nil {
		return err
	}
	c, err := a.adminClient(pos[0])
	if err != nil {
		return err
	}
	blob, err := os.ReadFile(pos[1])
	if err != nil {
		return err
	}
	var res map[string]any
	if err := c.Admin(a.Ctx, http.MethodPost, "/config/restore", http.Header{"X-Pinion-Passphrase": {pass}}, blob, &res); err != nil {
		return err
	}
	a.emit(res, fmt.Sprintf("Restored configuration: %v buckets, %v users.", res["buckets"], res["users"]))
	return nil
}
