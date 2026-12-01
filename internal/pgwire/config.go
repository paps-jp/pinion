// SPDX-License-Identifier: MIT OR Apache-2.0

package pgwire

import (
	"crypto/tls"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Config describes one PostgreSQL server and the credentials to use.
type Config struct {
	Host     string // host name or IP address; default localhost
	Port     int    // default 5432
	User     string // default "postgres"
	Password string
	Database string // default: the user name
	// SSLMode is disable, prefer (default), require, verify-ca or
	// verify-full, as in libpq.
	SSLMode string
	// TLS is the base TLS configuration (root CAs, client certificates).
	// It is cloned; ServerName defaults to Host.
	TLS *tls.Config
}

// ParseConfig parses a connection string in URL form
// (postgres://user:pass@host:5432/db?sslmode=disable) or in key=value form
// (host=db port=5432 user=app password='a b' dbname=events sslmode=require).
func ParseConfig(conn string) (Config, error) {
	var c Config
	s := strings.TrimSpace(conn)
	var err error
	if strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://") {
		err = parseURL(&c, s)
	} else {
		err = parseKV(&c, s)
	}
	if err != nil {
		return Config{}, err
	}
	c.defaults()
	if err := c.check(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c *Config) defaults() {
	if c.Host == "" {
		c.Host = "localhost"
	}
	if c.Port == 0 {
		c.Port = 5432
	}
	if c.User == "" {
		c.User = "postgres"
	}
	if c.Database == "" {
		c.Database = c.User
	}
	if c.SSLMode == "" {
		c.SSLMode = "prefer"
	}
}

func (c *Config) check() error {
	switch c.SSLMode {
	case "disable", "prefer", "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("postgres: unsupported sslmode %q (use disable, prefer, require, verify-ca or verify-full)", c.SSLMode)
	}
	if strings.Contains(c.Host, ",") {
		return fmt.Errorf("postgres: multiple hosts (%q) are not supported", c.Host)
	}
	if strings.HasPrefix(c.Host, "/") || strings.HasPrefix(c.Host, "@") {
		return fmt.Errorf("postgres: Unix-domain sockets (%q) are not supported; use a TCP host", c.Host)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("postgres: port %d is out of range", c.Port)
	}
	return nil
}

// set applies one connection parameter.
func (c *Config) set(k, v string) error {
	switch k {
	case "host", "hostaddr":
		c.Host = v
	case "port":
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("postgres: invalid port %q", v)
		}
		c.Port = p
	case "user":
		c.User = v
	case "password":
		c.Password = v
	case "dbname":
		c.Database = v
	case "sslmode":
		c.SSLMode = v
	default:
		return fmt.Errorf("postgres: unsupported connection parameter %q (use host, port, user, password, dbname or sslmode)", k)
	}
	return nil
}

func parseURL(c *Config, s string) error {
	u, err := url.Parse(s)
	if err != nil {
		// Do not echo the string: it may hold a password.
		return fmt.Errorf("postgres: invalid connection URL: %w", redact(err))
	}
	if u.User != nil {
		c.User = u.User.Username()
		c.Password, _ = u.User.Password()
	}
	c.Host = u.Hostname()
	if p := u.Port(); p != "" {
		if err := c.set("port", p); err != nil {
			return err
		}
	}
	c.Database = strings.TrimPrefix(u.Path, "/")
	for k, vs := range u.Query() {
		for _, v := range vs {
			if err := c.set(k, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// redact drops the URL from a *url.Error.
func redact(err error) error {
	if ue, ok := err.(*url.Error); ok {
		return ue.Err
	}
	return err
}

// parseKV parses libpq's keyword/value form: pairs separated by spaces,
// optional spaces around '=', values optionally in single quotes, and
// backslash escapes for quotes and backslashes.
func parseKV(c *Config, s string) error {
	isSpace := func(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
	i := 0
	skip := func() {
		for i < len(s) && isSpace(s[i]) {
			i++
		}
	}
	for {
		skip()
		if i == len(s) {
			return nil
		}
		start := i
		for i < len(s) && s[i] != '=' && !isSpace(s[i]) {
			i++
		}
		key := s[start:i]
		skip()
		if i == len(s) || s[i] != '=' {
			return fmt.Errorf("postgres: connection string: missing \"=\" after %q", key)
		}
		i++
		skip()
		var val strings.Builder
		if i < len(s) && s[i] == '\'' {
			i++
			closed := false
			for i < len(s) {
				b := s[i]
				i++
				if b == '\\' && i < len(s) {
					val.WriteByte(s[i])
					i++
					continue
				}
				if b == '\'' {
					closed = true
					break
				}
				val.WriteByte(b)
			}
			if !closed {
				return fmt.Errorf("postgres: connection string: unterminated quoted value for %q", key)
			}
		} else {
			for i < len(s) && !isSpace(s[i]) {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				val.WriteByte(s[i])
				i++
			}
		}
		if err := c.set(key, val.String()); err != nil {
			return err
		}
	}
}
