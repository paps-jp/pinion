// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"strings"
	"testing"
)

func TestServerIdentity(t *testing.T) {
	for _, c := range []struct{ name, url, wantName, wantURL string }{
		{"", "", "", ""},
		{" attic ", "", "attic", ""},
		{"書庫 1", "http://192.0.2.16:9000", "書庫 1", "http://192.0.2.16:9000"},
		{"", " https://s3.example.com/ ", "", "https://s3.example.com"},
		{"", "https://[2001:db8::16]:9000", "", "https://[2001:db8::16]:9000"},
	} {
		name, u, err := serverIdentity(c.name, c.url)
		if err != nil || name != c.wantName || u != c.wantURL {
			t.Errorf("%q %q: %q %q %v, want %q %q", c.name, c.url, name, u, err, c.wantName, c.wantURL)
		}
	}
	for _, c := range []struct{ name, url, want string }{
		{strings.Repeat("a", 64), "", "PINION_SERVER_NAME"},
		{"a\nb", "", "PINION_SERVER_NAME"},
		{"", "s3.example.com:9000", "PINION_SERVER_URL"},
		{"", "ftp://s3.example.com", "PINION_SERVER_URL"},
		{"", "http://", "PINION_SERVER_URL"},
		{"", "http://user:secret@s3.example.com", "PINION_SERVER_URL"},
		{"", "http://s3.example.com/path", "PINION_SERVER_URL"},
		{"", "http://s3.example.com?x=1", "PINION_SERVER_URL"},
	} {
		if _, _, err := serverIdentity(c.name, c.url); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q %q: %v, want an error naming %s", c.name, c.url, err, c.want)
		}
	}
}
