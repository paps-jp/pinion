// SPDX-License-Identifier: MIT OR Apache-2.0

// Command pii-mask is a transform/v1 plugin that masks e-mail addresses,
// phone numbers and card numbers in text objects on download.
package main

import (
	"regexp"
	"strings"

	"github.com/paps-jp/pinion/sdk/go/plugin"
)

var (
	email = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	card  = regexp.MustCompile(`\b(?:\d[ -]?){12,15}\d\b`)
	phone = regexp.MustCompile(`(?:\+\d{1,3}[ -]?)?\d{2,4}[ -]\d{2,4}[ -]\d{3,4}\b`)
)

// mask replaces letters and digits with '*', keeping the last keep runes.
func mask(s string, keep int) string {
	r := []rune(s)
	for i := 0; i < len(r)-keep; i++ {
		if r[i] != ' ' && r[i] != '-' {
			r[i] = '*'
		}
	}
	return string(r)
}

func init() {
	plugin.SetInfo("pii-mask", "1.0.0")
	plugin.HandleTransform(func(r *plugin.TransformRequest) *plugin.TransformResponse {
		if r.ContentType != "" && !strings.HasPrefix(r.ContentType, "text/") && r.ContentType != "application/json" {
			return &plugin.TransformResponse{Body: r.Body} // not text: unchanged
		}
		s := string(r.Body)
		s = email.ReplaceAllStringFunc(s, func(m string) string {
			user, domain, _ := strings.Cut(m, "@")
			return mask(user, 1) + "@" + domain
		})
		s = card.ReplaceAllStringFunc(s, func(m string) string { return mask(m, 4) })
		s = phone.ReplaceAllStringFunc(s, func(m string) string { return mask(m, 2) })
		return &plugin.TransformResponse{Body: []byte(s)}
	})
}

func main() { plugin.Main() }
