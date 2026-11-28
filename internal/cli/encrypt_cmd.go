// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const encryptUsage = "encrypt info|set|clear ALIAS/BUCKET [s3|kms[:KEY]]"

// runEncrypt manages the default server-side encryption of a bucket.
func runEncrypt(a *App, args []string) error {
	if len(args) < 2 {
		return usagef("expected info|set|clear ALIAS/BUCKET")
	}
	t, err := a.parseTarget(args[1], true)
	if err != nil {
		return err
	}
	if t.Bucket == "" || t.Key != "" {
		return usagef("expected ALIAS/BUCKET")
	}
	switch args[0] {
	case "info":
		alg, key, err := t.c.GetEncryption(a.Ctx, t.Bucket)
		if err != nil {
			return err
		}
		txt := fmt.Sprintf("Default encryption of `%s`: ", t)
		switch alg {
		case "":
			txt += "none"
		case "AES256":
			txt += "SSE-S3"
		default:
			txt += "SSE-KMS (key " + orDefault(key) + ")"
		}
		a.emit(map[string]any{"bucket": t.String(), "algorithm": alg, "keyId": key}, txt)
	case "set":
		if len(args) != 3 {
			return usagef("expected encrypt set ALIAS/BUCKET s3|kms[:KEY]")
		}
		mode, key, _ := strings.Cut(args[2], ":")
		alg := map[string]string{"s3": "AES256", "sse-s3": "AES256", "kms": "aws:kms", "sse-kms": "aws:kms"}[strings.ToLower(mode)]
		if alg == "" || alg == "AES256" && key != "" {
			return usagef("use s3 or kms[:KEY]")
		}
		if err := t.c.PutEncryption(a.Ctx, t.Bucket, alg, key); err != nil {
			return err
		}
		a.emit(map[string]any{"bucket": t.String(), "algorithm": alg, "keyId": key}, fmt.Sprintf("New objects in `%s` are encrypted (%s).", t, args[2]))
	case "clear":
		if err := t.c.DeleteEncryption(a.Ctx, t.Bucket); err != nil {
			return err
		}
		a.emit(map[string]any{"bucket": t.String(), "algorithm": ""}, fmt.Sprintf("Default encryption removed from `%s` (existing objects stay encrypted).", t))
	default:
		return usagef("unknown encrypt subcommand %q", args[0])
	}
	return nil
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

// adminKMS: pinion admin kms status ALIAS | kms key create ALIAS NAME | kms key ls ALIAS
func (a *App) adminKMS(args []string) error {
	if len(args) >= 2 && args[0] == "status" || len(args) >= 3 && args[0] == "key" && args[1] == "ls" {
		alias := args[len(args)-1]
		c, err := a.adminClient(alias)
		if err != nil {
			return err
		}
		var st map[string]any
		if err := c.Admin(a.Ctx, http.MethodGet, "/kms", nil, nil, &st); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, st)
			return nil
		}
		if st["configured"] != true {
			fmt.Fprintf(a.Stdout, "KMS: not configured (%v)\n", st["hint"])
			return nil
		}
		fmt.Fprintf(a.Stdout, "KMS: configured, default key %v\n", st["defaultKey"])
		if keys, ok := st["keys"].([]any); ok {
			for _, k := range keys {
				fmt.Fprintf(a.Stdout, "  %v\n", k)
			}
		}
		return nil
	}
	if len(args) == 4 && args[0] == "key" && args[1] == "create" {
		c, err := a.adminClient(args[2])
		if err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodPost, "/kms/keys?name="+url.QueryEscape(args[3]), nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"name": args[3]}, fmt.Sprintf("Created KMS key %q (use it with SSE-KMS or `pinion encrypt set ALIAS/BUCKET kms:%s`).", args[3], args[3]))
		return nil
	}
	return usagef("expected kms status ALIAS | kms key create ALIAS NAME | kms key ls ALIAS")
}
