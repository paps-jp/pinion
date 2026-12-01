// SPDX-License-Identifier: MIT OR Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// PutTags replaces the tag set of an object.
func (c *Client) PutTags(ctx context.Context, bucket, key string, tags map[string]string) error {
	type tag struct {
		Key   string `xml:"Key"`
		Value string `xml:"Value"`
	}
	var doc struct {
		XMLName xml.Name `xml:"Tagging"`
		Tags    []tag    `xml:"TagSet>Tag"`
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		doc.Tags = append(doc.Tags, tag{k, tags[k]})
	}
	body, err := xml.Marshal(doc)
	if err != nil {
		return err
	}
	return c.doXML(ctx, http.MethodPut, bucket, key, url.Values{"tagging": {""}}, http.Header{"Content-Type": {"application/xml"}}, body, nil)
}

// SearchHit is one object found by Search.
type SearchHit struct {
	Bucket      string            `json:"bucket"`
	Key         string            `json:"key"`
	Size        int64             `json:"size"`
	ETag        string            `json:"etag"`
	Modified    time.Time         `json:"modified"`
	ContentType string            `json:"contentType,omitempty"`
	VersionID   string            `json:"versionId,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Meta        map[string]string `json:"meta,omitempty"`
	TextFields  []string          `json:"textFields,omitempty"`
	Snippets    []SearchSnippet   `json:"snippets,omitempty"`
}

// SearchSnippet is the text around a text: term; Hit marks the term.
type SearchSnippet struct {
	Field string `json:"field"`
	Parts []struct {
		Text string `json:"text"`
		Hit  bool   `json:"hit,omitempty"`
	} `json:"parts"`
}

// SearchResult is one page of Search.
type SearchResult struct {
	Query     string      `json:"query"`
	Objects   []SearchHit `json:"objects"`
	Scanned   int         `json:"scanned"`
	Truncated bool        `json:"truncated"`
	Next      string      `json:"next,omitempty"`
	Indexing  []string    `json:"indexing,omitempty"`
	Sort      string      `json:"sort,omitempty"`
}

// textTermRe finds what may be a text term ("text:x", "TEXT :x", or a
// wrong operator after text). A false positive only means a POST.
var textTermRe = regexp.MustCompile(`(?i)text\s*[:=!<>~^]`)

// MayHaveTextTerm reports whether a search query may hold a text: term,
// whose words must not go in a URL.
func MayHaveTextTerm(query string) bool { return textTermRe.MatchString(query) }

// Search runs a search (bucket "" searches every bucket the key may list).
// after resumes from SearchResult.Next. Queries that may hold text: terms
// go in a POST body, so their words stay out of URLs and logs.
func (c *Client) Search(ctx context.Context, bucket, query string, limit int, after string) (SearchResult, error) {
	return c.SearchSorted(ctx, bucket, query, limit, after, "")
}

// SearchSorted is Search with an order: "relevance", "key" or "" (the
// server's default: relevance when every match must hold one text: term).
func (c *Client) SearchSorted(ctx context.Context, bucket, query string, limit int, after, sortBy string) (SearchResult, error) {
	var out SearchResult
	if MayHaveTextTerm(query) {
		body := map[string]any{"q": query}
		if sortBy != "" {
			body["sort"] = sortBy
		}
		if bucket != "" {
			body["bucket"] = bucket
		}
		if limit > 0 {
			body["limit"] = limit
		}
		if after != "" {
			body["after"] = after
		}
		err := c.Admin(ctx, http.MethodPost, "/search", nil, body, &out)
		return out, err
	}
	q := url.Values{"q": {query}}
	if bucket != "" {
		q.Set("bucket", bucket)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if after != "" {
		q.Set("after", after)
	}
	err := c.Admin(ctx, http.MethodGet, "/search?"+q.Encode(), nil, nil, &out)
	return out, err
}

// Approval is a planned agent action awaiting a human decision.
type Approval struct {
	ID            string          `json:"id"`
	Tool          string          `json:"tool"`
	Args          json.RawMessage `json:"args"`
	Summary       string          `json:"summary"`
	Requester     string          `json:"requester"`
	RequesterName string          `json:"requesterName,omitempty"`
	Session       string          `json:"session,omitempty"`
	Created       time.Time       `json:"created"`
	Expires       time.Time       `json:"expires"`
	Status        string          `json:"status"`
	Approver      string          `json:"approver,omitempty"`
	Decided       time.Time       `json:"decided,omitzero"`
	Result        string          `json:"result,omitempty"`
	Error         string          `json:"error,omitempty"`
}

// RequestApproval records a planned write for a person to approve.
func (c *Client) RequestApproval(ctx context.Context, tool string, args json.RawMessage, agentSession string) (Approval, error) {
	var h http.Header
	if agentSession != "" {
		h = http.Header{"X-Pinion-Agent-Session": {agentSession}}
	}
	var out Approval
	err := c.Admin(ctx, http.MethodPost, "/approvals", h, map[string]any{"tool": tool, "args": args}, &out)
	return out, err
}

// Approvals lists approval requests (status "" for all).
func (c *Client) Approvals(ctx context.Context, status string) ([]Approval, error) {
	path := "/approvals"
	if status != "" {
		path += "?status=" + url.QueryEscape(status)
	}
	var out struct {
		Approvals []Approval `json:"approvals"`
	}
	err := c.Admin(ctx, http.MethodGet, path, nil, nil, &out)
	return out.Approvals, err
}

// GetApproval returns one approval request.
func (c *Client) GetApproval(ctx context.Context, id string) (Approval, error) {
	var out Approval
	err := c.Admin(ctx, http.MethodGet, "/approvals/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

// DecideApproval approves (and thereby runs) or rejects a request.
func (c *Client) DecideApproval(ctx context.Context, id string, approve bool) (Approval, error) {
	verb := "reject"
	if approve {
		verb = "approve"
	}
	var out Approval
	err := c.Admin(ctx, http.MethodPost, "/approvals/"+url.PathEscape(id)+"/"+verb, nil, nil, &out)
	return out, err
}

// TemporaryCredentials are STS credentials.
type TemporaryCredentials struct {
	AccessKeyID     string    `xml:"AccessKeyId" json:"accessKeyId"`
	SecretAccessKey string    `xml:"SecretAccessKey" json:"secretAccessKey"`
	SessionToken    string    `xml:"SessionToken" json:"sessionToken"`
	Expiration      time.Time `xml:"Expiration" json:"expiration"`
}

// AssumeRole asks the server's STS for temporary credentials of this key,
// optionally narrowed by an inline session policy.
func (c *Client) AssumeRole(ctx context.Context, d time.Duration, policy []byte, sessionName string) (TemporaryCredentials, error) {
	form := url.Values{"Action": {"AssumeRole"}, "Version": {"2011-06-15"}}
	if d > 0 {
		form.Set("DurationSeconds", strconv.Itoa(int(d/time.Second)))
	}
	if len(policy) > 0 {
		form.Set("Policy", string(policy))
	}
	if sessionName != "" {
		form.Set("RoleSessionName", sessionName)
	}
	body := []byte(form.Encode())
	var out struct {
		Creds TemporaryCredentials `xml:"AssumeRoleResult>Credentials"`
	}
	err := c.doXML(ctx, http.MethodPost, "", "", nil, http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, body, &out)
	return out.Creds, err
}
