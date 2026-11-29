// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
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
