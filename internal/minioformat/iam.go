// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// IAMUser is a MinIO IAM user (.minio.sys/config/iam/users/NAME/identity.json
// and .minio.sys/config/iam/policydb/users/NAME.json). As observed, both are
// stored as plain JSON when MinIO runs without a KMS:
//
//	{"version":1,"credentials":{"accessKey":"...","secretKey":"...","status":"on"},"updatedAt":"..."}
//	{"version":1,"policy":"readwrite","updatedAt":"..."}
type IAMUser struct {
	AccessKey string
	SecretKey string
	Enabled   bool
	Policies  []string
}

// IAMUsers reads the IAM users of the deployment with their attached
// policies. Users whose identity cannot be read (for example encrypted with
// a KMS) are reported in skipped.
func (d *Deployment) IAMUsers() (users []IAMUser, skipped []string, err error) {
	const prefix = "config/iam/users/"
	var keys []string
	if err := d.WalkKeys(".minio.sys", prefix, "", func(k string) bool {
		if strings.HasSuffix(k, "/identity.json") {
			keys = append(keys, k)
		}
		return true
	}); err != nil {
		return nil, nil, err
	}
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), "/identity.json")
		raw, err := d.readSys(k)
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		u, err := parseIdentity(raw)
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		if p, err := d.readSys("config/iam/policydb/users/" + name + ".json"); err == nil {
			u.Policies = parsePolicyDB(p)
		}
		users = append(users, u)
	}
	return users, skipped, nil
}

func (d *Deployment) readSys(key string) ([]byte, error) {
	r, _, err := d.OpenVersion(".minio.sys", key, "")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, 1<<20))
}

func parseIdentity(raw []byte) (IAMUser, error) {
	var id struct {
		Credentials struct {
			AccessKey string `json:"accessKey"`
			SecretKey string `json:"secretKey"`
			Status    string `json:"status"`
		} `json:"credentials"`
	}
	if err := json.Unmarshal(raw, &id); err != nil {
		return IAMUser{}, err
	}
	c := id.Credentials
	if c.AccessKey == "" || c.SecretKey == "" {
		return IAMUser{}, fmt.Errorf("identity without credentials")
	}
	return IAMUser{AccessKey: c.AccessKey, SecretKey: c.SecretKey, Enabled: c.Status != "off" && c.Status != "disabled"}, nil
}

func parsePolicyDB(raw []byte) []string {
	var p struct {
		Policy string `json:"policy"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	var out []string
	for _, s := range strings.Split(p.Policy, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// IAMServiceAccount is a MinIO service account
// (.minio.sys/config/iam/service-accounts/ACCESSKEY/identity.json). As
// observed (MinIO RELEASE.2025-09-07, no KMS), the identity is plain JSON:
//
//	{"version":1,"credentials":{"accessKey":"...","secretKey":"...",
//	  "sessionToken":"<JWT>","expiration":"1970-01-01T00:00:00Z",
//	  "status":"on","parentUser":"minioadmin","name":"...",
//	  "claims":{...}},"updatedAt":"..."}
//
// The JWT payload carries "parent", "accessKey", "sa-policy" and, for
// "embedded-policy", "sessionPolicy" (the base64 of the policy document).
// After the policy of a service account was edited, the payload had the new
// policy while "credentials.claims" still held the old one, so the payload
// is read first.
type IAMServiceAccount struct {
	AccessKey string
	SecretKey string
	Parent    string
	Name      string
	// Policy is the embedded policy that restricts the parent's rights; nil
	// means the parent's rights ("inherited-policy").
	Policy     json.RawMessage
	Expiration *time.Time
	Enabled    bool
}

// IAMServiceAccounts reads the service accounts of the deployment. Accounts
// whose identity or embedded policy cannot be read are reported in skipped
// (never imported with the parent's full rights instead).
func (d *Deployment) IAMServiceAccounts() (accounts []IAMServiceAccount, skipped []string, err error) {
	const prefix = "config/iam/service-accounts/"
	var keys []string
	if err := d.WalkKeys(".minio.sys", prefix, "", func(k string) bool {
		if strings.HasSuffix(k, "/identity.json") {
			keys = append(keys, k)
		}
		return true
	}); err != nil {
		return nil, nil, err
	}
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), "/identity.json")
		raw, err := d.readSys(k)
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		sa, err := parseServiceAccount(raw)
		if err != nil {
			skipped = append(skipped, name)
			continue
		}
		accounts = append(accounts, sa)
	}
	return accounts, skipped, nil
}

func parseServiceAccount(raw []byte) (IAMServiceAccount, error) {
	var id struct {
		Credentials struct {
			AccessKey    string          `json:"accessKey"`
			SecretKey    string          `json:"secretKey"`
			SessionToken string          `json:"sessionToken"`
			Expiration   time.Time       `json:"expiration"`
			Status       string          `json:"status"`
			ParentUser   string          `json:"parentUser"`
			Name         string          `json:"name"`
			Claims       json.RawMessage `json:"claims"`
		} `json:"credentials"`
	}
	if err := json.Unmarshal(raw, &id); err != nil {
		return IAMServiceAccount{}, err
	}
	c := id.Credentials
	if c.AccessKey == "" || c.SecretKey == "" {
		return IAMServiceAccount{}, fmt.Errorf("identity without credentials")
	}
	claims, err := tokenClaims(c.SessionToken)
	if err != nil {
		claims = c.Claims
	}
	var cl struct {
		Parent        string `json:"parent"`
		SAPolicy      string `json:"sa-policy"`
		SessionPolicy string `json:"sessionPolicy"`
	}
	if len(claims) > 0 {
		if err := json.Unmarshal(claims, &cl); err != nil {
			return IAMServiceAccount{}, fmt.Errorf("claims: %w", err)
		}
	}
	sa := IAMServiceAccount{AccessKey: c.AccessKey, SecretKey: c.SecretKey, Parent: c.ParentUser, Name: c.Name,
		Enabled: c.Status != "off" && c.Status != "disabled"}
	if sa.Parent == "" {
		sa.Parent = cl.Parent
	}
	if sa.Parent == "" {
		return IAMServiceAccount{}, fmt.Errorf("service account without parent")
	}
	if !c.Expiration.IsZero() && c.Expiration.Unix() > 0 {
		e := c.Expiration.UTC()
		sa.Expiration = &e
	}
	switch cl.SAPolicy {
	case "inherited-policy":
	case "embedded-policy":
		doc, err := base64.StdEncoding.DecodeString(cl.SessionPolicy)
		if err != nil || !json.Valid(doc) || len(doc) == 0 {
			return IAMServiceAccount{}, fmt.Errorf("embedded policy cannot be read")
		}
		sa.Policy = doc
	default:
		// Unknown or missing: the account's rights cannot be known.
		return IAMServiceAccount{}, fmt.Errorf("unknown sa-policy %q", cl.SAPolicy)
	}
	return sa, nil
}

// tokenClaims returns the payload of a JWT without checking its signature
// (the identity file itself is the trusted source).
func tokenClaims(tok string) (json.RawMessage, error) {
	p := strings.Split(tok, ".")
	if len(p) != 3 {
		return nil, fmt.Errorf("not a JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p[1], "="))
	if err != nil || !json.Valid(b) {
		return nil, fmt.Errorf("bad JWT payload")
	}
	return b, nil
}
