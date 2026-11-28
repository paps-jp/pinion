// SPDX-License-Identifier: MIT OR Apache-2.0

package client

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"net/http"
	"net/url"
)

// GetReplication returns the bucket replication configuration XML (nil if none).
func (c *Client) GetReplication(ctx context.Context, bucket string) ([]byte, error) {
	body, found, err := c.BucketSubresource(ctx, bucket, "replication")
	if err != nil || !found {
		return nil, err
	}
	return body, nil
}

// PutReplication stores a replication configuration (XML).
func (c *Client) PutReplication(ctx context.Context, bucket string, xmlDoc []byte) error {
	sum := md5.Sum(xmlDoc)
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"replication": {""}}, h, xmlDoc, nil)
}

// DeleteReplication removes the replication configuration.
func (c *Client) DeleteReplication(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, "", url.Values{"replication": {""}}, nil, nil, nil)
}
