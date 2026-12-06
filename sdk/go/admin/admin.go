// SPDX-License-Identifier: MIT OR Apache-2.0

// Package admin is a client for Pinion's admin API (/pinion/admin/v1,
// described by docs/api/admin-v1.json). Requests are signed with AWS
// Signature Version 4 like S3 requests. Standard library only.
package admin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client calls one Pinion server.
type Client struct {
	Endpoint     string // https://pinion.example.com:9000
	AccessKey    string
	SecretKey    string
	SessionToken string // temporary credentials (STS)
	Region       string // default us-east-1
	HTTP         *http.Client
}

// New returns a client.
func New(endpoint, accessKey, secretKey string) *Client {
	return &Client{Endpoint: strings.TrimRight(endpoint, "/"), AccessKey: accessKey, SecretKey: secretKey}
}

// Error is an admin API error.
type Error struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

func (e *Error) Error() string {
	s := fmt.Sprintf("%s: %s", e.Code, e.Message)
	if e.Hint != "" {
		s += " (hint: " + e.Hint + ")"
	}
	return s
}

// Do calls method path (relative to /pinion/admin/v1, with an optional
// query) with in as JSON and decodes the answer into out (both may be nil).
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	u, err := url.Parse(c.Endpoint + "/pinion/admin/v1" + path)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", c.SessionToken)
	}
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	Sign(req, body, c.AccessKey, c.SecretKey, region, "s3", time.Now())
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error Error `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		e.Error.Status = resp.StatusCode
		if e.Error.Code == "" {
			e.Error.Code, e.Error.Message = http.StatusText(resp.StatusCode), strings.TrimSpace(string(raw))
		}
		return &e.Error
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Info returns the server information.
func (c *Client) Info(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	return out, c.Do(ctx, http.MethodGet, "/info", nil, &out)
}

// SearchHit is one object found by Search.
type SearchHit struct {
	Bucket      string            `json:"bucket"`
	Key         string            `json:"key"`
	Size        int64             `json:"size"`
	ETag        string            `json:"etag"`
	Modified    time.Time         `json:"modified"`
	ContentType string            `json:"contentType"`
	Tags        map[string]string `json:"tags"`
	Meta        map[string]string `json:"meta"`
	TextFields  []string          `json:"textFields"` // where text: terms appear
	Snippets    []Snippet         `json:"snippets"`   // the contents around the text: term
	// Documents are the matching documents of a bundle (JSON Lines), best
	// first; DocumentsMatched counts them all.
	Documents        []Document `json:"documents"`
	DocumentsMatched int        `json:"documentsMatched"`
}

// Document is a matching document of a bundle.
type Document struct {
	Key      string          `json:"key"`
	Group    string          `json:"group"`
	Time     time.Time       `json:"time"`
	Line     int             `json:"line"`
	Fields   []string        `json:"fields"`
	Attrs    json.RawMessage `json:"attrs"`
	Snippets []Snippet       `json:"snippets"`
}

// SearchOptions are the options of SearchWith.
type SearchOptions struct {
	// Sort is "relevance", "key" or "" (the server's default).
	Sort string
	// PerObject bounds the documents of a bundle listed (0: 10);
	// PerGroup keeps at most this many documents of a group (0: no
	// limit); AllDocuments keeps every document of a document key, not
	// only the newest.
	PerObject, PerGroup int
	AllDocuments        bool
}

// Snippet is the text around a text: term in one field; Hit marks the term.
type Snippet struct {
	Field string `json:"field"`
	Parts []struct {
		Text string `json:"text"`
		Hit  bool   `json:"hit"`
	} `json:"parts"`
}

// SearchResult is one page of matches.
type SearchResult struct {
	Objects   []SearchHit `json:"objects"`
	Scanned   int         `json:"scanned"`
	Truncated bool        `json:"truncated"`
	Next      string      `json:"next"`
	Sort      string      `json:"sort"` // relevance or key
}

// Search finds objects by metadata (bucket "" for every bucket the key may
// list), e.g. `tag.project=x AND size>1GB AND modified<7d`. Queries with
// text: terms (object contents) are sent in a POST body, never in the URL.
func (c *Client) Search(ctx context.Context, bucket, query string, limit int, after string) (SearchResult, error) {
	return c.SearchSorted(ctx, bucket, query, limit, after, "")
}

// SearchSorted is Search with an order for text queries: "relevance",
// "key", or "" (relevance when every match must hold one text: term).
func (c *Client) SearchSorted(ctx context.Context, bucket, query string, limit int, after, sortBy string) (SearchResult, error) {
	return c.SearchWith(ctx, bucket, query, limit, after, SearchOptions{Sort: sortBy})
}

// SearchWith is Search with options.
func (c *Client) SearchWith(ctx context.Context, bucket, query string, limit int, after string, o SearchOptions) (SearchResult, error) {
	var out SearchResult
	if HasTextTerm(query) {
		body := map[string]any{"q": query}
		if o.Sort != "" {
			body["sort"] = o.Sort
		}
		if o.PerObject > 0 {
			body["perObject"] = o.PerObject
		}
		if o.PerGroup > 0 {
			body["perGroup"] = o.PerGroup
		}
		if o.AllDocuments {
			body["dedupe"] = false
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
		return out, c.Do(ctx, http.MethodPost, "/search", body, &out)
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
	return out, c.Do(ctx, http.MethodGet, "/search?"+q.Encode(), nil, &out)
}

// CountRequest asks for the number of documents of a bucket: bundle
// documents, and one per other object.
type CountRequest struct {
	Bucket string `json:"bucket"`
	// Q is "" (every document) or one text: term, such as text:invoice.
	Q string `json:"q,omitempty"`
	// Verify checks each document against its text (slower; otherwise
	// N-grams alone decide).
	Verify bool `json:"verify,omitempty"`
	// From and To bound the documents' times (From <= time < To).
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// By splits the count: "day" and/or "group".
	By []string `json:"by,omitempty"`
	// TZ is the time zone of days (IANA, default UTC).
	TZ    string `json:"tz,omitempty"`
	Limit int    `json:"limit,omitempty"`
	// Dedupe counts a document key once in each row (a page written twice
	// counts once).
	Dedupe bool `json:"dedupe,omitempty"`
}

// CountRow is one row of a count.
type CountRow struct {
	Day   string `json:"day"`
	Group string `json:"group"`
	Count int64  `json:"count"`
}

// CountResult is the answer of Count: the largest counts first.
type CountResult struct {
	Bucket    string     `json:"bucket"`
	Rows      []CountRow `json:"rows"`
	Truncated bool       `json:"truncated"`
}

// Count counts a bucket's documents (POST, so the term stays out of URLs
// and logs). It needs s3:ListBucket on the bucket and s3:GetObject on
// all of its objects.
func (c *Client) Count(ctx context.Context, r CountRequest) (CountResult, error) {
	var out CountResult
	return out, c.Do(ctx, http.MethodPost, "/search/count", r, &out)
}

// textTermRe finds what may be a text term ("text:x", "TEXT :x", or a
// wrong operator after text). A false positive only means a POST.
var textTermRe = regexp.MustCompile(`(?i)text\s*[:=!<>~^]`)

// HasTextTerm reports whether a search query may contain a text: term
// (such queries must not be put in a URL).
func HasTextTerm(query string) bool { return textTermRe.MatchString(query) }

// Approval is a planned agent write waiting for a person.
type Approval struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args"`
	Summary   string          `json:"summary"`
	Requester string          `json:"requester"`
	Status    string          `json:"status"`
	Expires   time.Time       `json:"expires"`
	Result    string          `json:"result"`
	Error     string          `json:"error"`
}

// Approvals lists approval requests (status "" for all).
func (c *Client) Approvals(ctx context.Context, status string) ([]Approval, error) {
	var out struct {
		Approvals []Approval `json:"approvals"`
	}
	path := "/approvals"
	if status != "" {
		path += "?status=" + url.QueryEscape(status)
	}
	return out.Approvals, c.Do(ctx, http.MethodGet, path, nil, &out)
}

// Decide approves (and runs) or rejects a request.
func (c *Client) Decide(ctx context.Context, id string, approve bool) (Approval, error) {
	verb := "reject"
	if approve {
		verb = "approve"
	}
	var out Approval
	return out, c.Do(ctx, http.MethodPost, "/approvals/"+url.PathEscape(id)+"/"+verb, nil, &out)
}

// PluginStatus describes a loaded plugin.
type PluginStatus struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	API       string `json:"api"`
	Runtime   string `json:"runtime"`
	State     string `json:"state"`
	Calls     int64  `json:"calls"`
	Failures  int64  `json:"failures"`
	LastError string `json:"lastError"`
}

// Plugins lists the server's plugins.
func (c *Client) Plugins(ctx context.Context) ([]PluginStatus, error) {
	var out struct {
		Plugins []PluginStatus `json:"plugins"`
	}
	return out.Plugins, c.Do(ctx, http.MethodGet, "/plugins", nil, &out)
}

// ReloadPlugin reloads one plugin (name "" for all).
func (c *Client) ReloadPlugin(ctx context.Context, name string) error {
	path := "/plugins/reload"
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
	}
	return c.Do(ctx, http.MethodPost, path, nil, nil)
}

// ---------------------------------------------------------------- SigV4

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Sign signs req with AWS Signature Version 4 (body is the payload).
func Sign(req *http.Request, body []byte, accessKey, secretKey, region, service string, t time.Time) {
	t = t.UTC()
	amzDate := t.Format("20060102T150405Z")
	date := t.Format("20060102")
	sum := sha256.Sum256(body)
	payload := hex.EncodeToString(sum[:])
	req.Header.Set("X-Amz-Date", amzDate)
	if service == "s3" {
		req.Header.Set("X-Amz-Content-Sha256", payload)
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	headers := map[string]string{"host": host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") || lk == "content-type" {
			headers[lk] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")
	q := req.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	path := req.URL.EscapedPath()
	if p, err := url.PathUnescape(path); err == nil {
		path = uriEncode(p, false)
	}
	if path == "" {
		path = "/"
	}
	canon := strings.Join([]string{req.Method, path, strings.Join(parts, "&"), canonHeaders.String(), signed, payload}, "\n")
	cs := sha256.Sum256([]byte(canon))
	scope := date + "/" + region + "/" + service + "/aws4_request"
	sts := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(cs[:])
	k := hmacSHA256([]byte("AWS4"+secretKey), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, sts))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}
