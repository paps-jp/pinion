// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/mcp"
	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// WebIdentity verifies OpenID Connect tokens for AssumeRoleWithWebIdentity.
type WebIdentity interface {
	Verify(ctx context.Context, token, nonce string) (oidc.Claims, error)
	Policies(c oidc.Claims) []string
	Config() oidc.Config
}

const stsNS = "https://sts.amazonaws.com/doc/2011-06-15/"

const (
	stsMinDuration     = 15 * time.Minute
	stsMaxDuration     = 12 * time.Hour
	stsDefaultDuration = time.Hour
	stsMaxBody         = 64 << 10
	stsMaxPolicy       = 16 << 10
)

// isSTS reports whether a request is an STS call (POST / with an Action).
func isSTS(r *http.Request, bucket string) bool {
	if bucket != "" || (r.URL.Path != "/" && r.URL.Path != "") {
		return false
	}
	if r.URL.Query().Get("Action") != "" {
		return r.Method == http.MethodPost || r.Method == http.MethodGet
	}
	return r.Method == http.MethodPost && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
}

var (
	errSTSInvalid = &s3err.Error{Code: "InvalidParameterValue", StatusCode: http.StatusBadRequest}
	errSTSMissing = &s3err.Error{Code: "MissingParameter", StatusCode: http.StatusBadRequest}
	errSTSAction  = &s3err.Error{Code: "InvalidAction", StatusCode: http.StatusBadRequest}
	errSTSIDToken = &s3err.Error{Code: "InvalidIdentityToken", StatusCode: http.StatusBadRequest,
		Hint: "Check PINION_IDENTITY_OPENID_CONFIG_URL and PINION_IDENTITY_OPENID_CLIENT_ID, and that the token has not expired."}
)

func (s *Server) serveSTS(q *request) {
	q.api = "STS"
	form, res, err := s.stsForm(q.r)
	if err != nil {
		s.stsError(q, err)
		return
	}
	q.auth = res
	q.api = form.Get("Action")
	if form.Get("Version") != "" && form.Get("Version") != "2011-06-15" {
		s.stsError(q, errSTSInvalid.WithMessage("Version %q is not supported; use 2011-06-15.", form.Get("Version")))
		return
	}
	if s.IAM == nil {
		s.stsError(q, s3err.NotImplemented.WithMessage("Temporary credentials need the IAM store."))
		return
	}
	d, err := stsDuration(form.Get("DurationSeconds"))
	if err != nil {
		s.stsError(q, err)
		return
	}
	policy, err := stsPolicy(form.Get("Policy"))
	if err != nil {
		s.stsError(q, err)
		return
	}
	switch form.Get("Action") {
	case "AssumeRole":
		s.assumeRole(q, res, d, policy, form)
	case "AssumeRoleWithWebIdentity":
		s.assumeRoleWithWebIdentity(q, d, policy, form)
	case "":
		s.stsError(q, errSTSMissing.WithMessage("The Action parameter is required."))
	default:
		s.stsError(q, errSTSAction.WithMessage("Action %q is not supported; use AssumeRole or AssumeRoleWithWebIdentity.", form.Get("Action")))
	}
}

// stsForm reads the parameters (query and form body) and verifies the
// signature of signed requests.
func (s *Server) stsForm(r *http.Request) (url.Values, *auth.Result, error) {
	signed := r.Header.Get("Authorization") != "" || r.URL.Query().Get("X-Amz-Signature") != ""
	var body io.Reader = r.Body
	var res *auth.Result
	if signed {
		var err error
		if res, err = s.Auth.Verify(r); err != nil {
			return nil, nil, err
		}
		if res.Body != nil {
			body = res.Body
		}
	}
	b, err := io.ReadAll(io.LimitReader(body, stsMaxBody+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > stsMaxBody {
		return nil, nil, errSTSInvalid.WithMessage("The request body is larger than 64 KiB.")
	}
	form := r.URL.Query()
	if len(b) > 0 {
		bf, err := url.ParseQuery(string(b))
		if err != nil {
			return nil, nil, errSTSInvalid.WithMessage("The form body is not valid.")
		}
		for k, v := range bf {
			form[k] = v
		}
	}
	return form, res, nil
}

func stsDuration(v string) (time.Duration, error) {
	if v == "" {
		return stsDefaultDuration, nil
	}
	n, err := strconv.Atoi(v)
	d := time.Duration(n) * time.Second
	if err != nil || d < stsMinDuration || d > stsMaxDuration {
		return 0, errSTSInvalid.WithMessage("DurationSeconds must be between 900 and 43200.")
	}
	return d, nil
}

func stsPolicy(v string) (json.RawMessage, error) {
	if v == "" {
		return nil, nil
	}
	if len(v) > stsMaxPolicy {
		return nil, errSTSInvalid.WithMessage("The session policy is larger than 16 KiB.")
	}
	if _, err := iam.Parse([]byte(v)); err != nil {
		return nil, errSTSInvalid.WithMessage("The session policy is not valid: %v", err)
	}
	return json.RawMessage(v), nil
}

func (s *Server) assumeRole(q *request, res *auth.Result, d time.Duration, policy json.RawMessage, form url.Values) {
	if res == nil || res.Anonymous {
		s.stsError(q, s3err.AccessDenied.WithMessage("AssumeRole needs a request signed with long-term credentials."))
		return
	}
	if strings.HasPrefix(res.AccessKey, iam.STSPrefix) {
		s.stsError(q, s3err.AccessDenied.WithMessage("Temporary credentials cannot call AssumeRole; use the user's own access key."))
		return
	}
	parent, ok := s.IAM.Identity(res.AccessKey)
	if !ok {
		s.stsError(q, s3err.InvalidAccessKeyID)
		return
	}
	name := form.Get("RoleSessionName")
	if name == "" {
		name = parent.Username
	}
	sess, sk, token, err := s.IAM.IssueSession(iam.Session{Parent: res.AccessKey, Policy: policy, Name: name}, d)
	if err != nil {
		s.stsError(q, errSTSInvalid.WithMessage("%v", err))
		return
	}
	s.stsWrite(q, assumeRoleResponse{
		Result: assumeRoleResult{
			Credentials: stsCreds(sess, sk, token),
			User:        assumedRoleUser{Arn: "arn:pinion:sts:::assumed-role/" + parent.Username + "/" + name, ID: sess.AccessKey + ":" + name},
		},
		Meta: responseMetadata{RequestID: q.id},
	})
}

func (s *Server) assumeRoleWithWebIdentity(q *request, d time.Duration, policy json.RawMessage, form url.Values) {
	if s.OIDC == nil {
		s.stsError(q, s3err.NotImplemented.WithMessage("No OpenID provider is configured.").
			WithHint("Set PINION_IDENTITY_OPENID_CONFIG_URL and PINION_IDENTITY_OPENID_CLIENT_ID on the server."))
		return
	}
	tok := form.Get("WebIdentityToken")
	if tok == "" {
		s.stsError(q, errSTSMissing.WithMessage("The WebIdentityToken parameter is required."))
		return
	}
	claims, err := s.OIDC.Verify(q.ctx(), tok, "")
	if err != nil {
		if errors.Is(err, oidc.ErrInvalidToken) {
			s.stsError(q, errSTSIDToken.WithMessage("%v", err))
		} else {
			s.Log.Warn("OpenID provider unavailable", "err", err)
			s.stsError(q, &s3err.Error{Code: "IDPCommunicationError", StatusCode: http.StatusBadRequest,
				Message: "The OpenID provider could not be reached: " + err.Error()})
		}
		return
	}
	var policies []string
	for _, p := range s.OIDC.Policies(claims) {
		if s.IAM.PolicyExists(p) {
			policies = append(policies, p)
		}
	}
	if len(policies) == 0 {
		cfg := s.OIDC.Config()
		s.stsError(q, s3err.AccessDenied.WithMessage("The token grants no existing policy.").
			WithHint("Put policy names in the "+strconvQuote(cfg.ClaimName)+" claim, or set PINION_IDENTITY_OPENID_ROLE_POLICY."))
		return
	}
	cfg := s.OIDC.Config()
	name := claims.UserName(cfg.UserClaim)
	if rs := form.Get("RoleSessionName"); rs != "" {
		name = rs
	}
	sess, sk, token, err := s.IAM.IssueSession(iam.Session{Policies: policies, Policy: policy,
		Subject: claims.String("sub"), Issuer: claims.String("iss"), Name: name}, d)
	if err != nil {
		s.stsError(q, errSTSInvalid.WithMessage("%v", err))
		return
	}
	s.Log.Info("web identity session", "subject", sess.Subject, "issuer", sess.Issuer, "accessKey", sess.AccessKey, "policies", policies)
	s.stsWrite(q, webIdentityResponse{
		Result: webIdentityResult{
			Credentials: stsCreds(sess, sk, token),
			Subject:     sess.Subject,
			Audience:    cfg.ClientID,
			Provider:    sess.Issuer,
			User:        assumedRoleUser{Arn: "arn:pinion:sts:::assumed-role/web-identity/" + name, ID: sess.AccessKey + ":" + name},
		},
		Meta: responseMetadata{RequestID: q.id},
	})
}

func strconvQuote(s string) string { return strconv.Quote(s) }

func stsCreds(sess iam.Session, sk, token string) stsCredentials {
	return stsCredentials{AccessKeyID: sess.AccessKey, SecretAccessKey: sk, SessionToken: token,
		Expiration: sess.Expires.UTC().Format(time.RFC3339)}
}

type stsCredentials struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type assumedRoleUser struct {
	Arn string `xml:"Arn"`
	ID  string `xml:"AssumedRoleId"`
}

type responseMetadata struct {
	RequestID string `xml:"RequestId"`
}

type assumeRoleResult struct {
	Credentials stsCredentials  `xml:"Credentials"`
	User        assumedRoleUser `xml:"AssumedRoleUser"`
}

type assumeRoleResponse struct {
	XMLName xml.Name         `xml:"https://sts.amazonaws.com/doc/2011-06-15/ AssumeRoleResponse"`
	Result  assumeRoleResult `xml:"AssumeRoleResult"`
	Meta    responseMetadata `xml:"ResponseMetadata"`
}

type webIdentityResult struct {
	Credentials stsCredentials  `xml:"Credentials"`
	Subject     string          `xml:"SubjectFromWebIdentityToken"`
	Audience    string          `xml:"Audience,omitempty"`
	User        assumedRoleUser `xml:"AssumedRoleUser"`
	Provider    string          `xml:"Provider,omitempty"`
}

type webIdentityResponse struct {
	XMLName xml.Name          `xml:"https://sts.amazonaws.com/doc/2011-06-15/ AssumeRoleWithWebIdentityResponse"`
	Result  webIdentityResult `xml:"AssumeRoleWithWebIdentityResult"`
	Meta    responseMetadata  `xml:"ResponseMetadata"`
}

type stsErrorResponse struct {
	XMLName xml.Name `xml:"https://sts.amazonaws.com/doc/2011-06-15/ ErrorResponse"`
	Error   struct {
		Type    string `xml:"Type"`
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Error"`
	RequestID string `xml:"RequestId"`
}

func (s *Server) stsWrite(q *request, v any) {
	q.w.Header().Set("Content-Type", "text/xml")
	q.w.Header().Set("Cache-Control", "no-store")
	q.w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(q.w, xml.Header)
	_ = xml.NewEncoder(q.w).Encode(v)
}

func (s *Server) stsError(q *request, err error) {
	e := mapError(err)
	if e == nil {
		s.Log.Error("internal error", "requestId", q.id, "api", q.api, "err", err)
		e = s3err.InternalError
	}
	h := q.w.Header()
	h.Set("Content-Type", "text/xml")
	if e.Hint != "" {
		h.Set("X-Pinion-Hint", e.Hint)
	}
	q.w.WriteHeader(e.StatusCode)
	var out stsErrorResponse
	out.Error.Type = "Sender"
	if e.StatusCode >= 500 {
		out.Error.Type = "Receiver"
	}
	out.Error.Code, out.Error.Message, out.RequestID = e.Code, e.Message, q.id
	_, _ = io.WriteString(q.w, xml.Header)
	_ = xml.NewEncoder(q.w).Encode(out)
}

// identity resolves the identity of a verified request.
func (s *Server) identity(res *auth.Result) (iam.Identity, error) {
	switch {
	case res.Anonymous:
		return iam.Anonymous, nil
	case s.IAM == nil:
		return iam.Identity{AccessKey: res.AccessKey, Username: res.AccessKey, Root: true}, nil
	case res.Service != "" && res.Service != "s3":
		return iam.Identity{}, s3err.AuthorizationHeaderMalformed.WithMessage("Requests signed for the %q service are only accepted by STS.", res.Service).
			WithHint("Sign S3 requests with the service name \"s3\".")
	case strings.HasPrefix(res.AccessKey, iam.STSPrefix):
		id, err := s.IAM.SessionIdentity(res.AccessKey, res.SessionToken)
		if errors.Is(err, iam.ErrSessionParent) {
			return iam.Identity{}, s3err.InvalidAccessKeyID.WithMessage("%v", err)
		}
		return id, err
	}
	id, ok := s.IAM.Identity(res.AccessKey)
	if !ok {
		return iam.Identity{}, s3err.InvalidAccessKeyID
	}
	return id, nil
}

// MCPHandler serves MCP over HTTP for an authenticated access key.
type MCPHandler func(w http.ResponseWriter, r *http.Request, accessKey, sessionToken string, body io.Reader)

// serveMCP authenticates a request to /pinion/mcp: SigV4, or a bearer
// token holding temporary credentials (pinion mcp token).
func (s *Server) serveMCP(q *request) {
	q.api = "MCP"
	r := q.r
	var res *auth.Result
	if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		ak, sk, tok, err := mcp.DecodeBearer(strings.TrimSpace(b))
		if err == nil && s.IAM != nil {
			creds, found := s.IAM.Lookup(ak)
			switch {
			case !found || creds.Session == nil || subtle.ConstantTimeCompare([]byte(creds.SecretKey), []byte(sk)) != 1:
				err = errors.New("the token's credentials are not valid")
			default:
				err = creds.Session(tok)
			}
		}
		if err != nil {
			q.w.Header().Set("WWW-Authenticate", `Bearer realm="pinion"`)
			http.Error(q.w, "MCP authentication failed: "+err.Error(), http.StatusUnauthorized)
			return
		}
		res = &auth.Result{AccessKey: ak, SessionToken: tok, Service: "s3"}
	} else {
		var err error
		if res, err = s.Auth.Verify(r); err != nil {
			q.writeError(err)
			return
		}
		if res.Anonymous {
			q.w.Header().Set("WWW-Authenticate", `Bearer realm="pinion"`)
			http.Error(q.w, "MCP needs a SigV4 signature or a bearer token from `pinion mcp token ALIAS`", http.StatusUnauthorized)
			return
		}
	}
	q.auth = res
	ident, err := s.identity(res)
	if err != nil {
		q.writeError(err)
		return
	}
	q.ident = ident
	var body io.Reader = r.Body
	if res.Body != nil {
		body = res.Body
	}
	s.MCP(q.w, r, res.AccessKey, res.SessionToken, body)
}

// transformName returns the transform/v1 plugin a GET asks for.
func transformName(r *http.Request) string {
	if v := r.URL.Query().Get("x-pinion-transform"); v != "" {
		return v
	}
	return r.Header.Get("X-Pinion-Transform")
}

// transformObject runs a transform/v1 plugin over the object and sends its
// output instead of the stored bytes.
func (q *request) transformObject(obj storage.Object, info storage.ObjectInfo, name string, dk [32]byte, base [12]byte, head bool) error {
	if q.s.Plugins == nil {
		return s3err.InvalidRequest.WithMessage("Transforms need plugins (PINION_PLUGINS_DIR).")
	}
	limit, err := q.s.Plugins.TransformLimit(name, q.bucket, q.key)
	if err != nil {
		return s3err.InvalidRequest.WithMessage("%v", err).WithHint("List the plugins with `pinion plugin status ALIAS`; the transform's manifest must cover this bucket.")
	}
	if q.r.Header.Get("Range") != "" || q.r.URL.Query().Get("partNumber") != "" {
		return s3err.InvalidRequest.WithMessage("Range and partNumber cannot be combined with a transform.")
	}
	if info.Size > limit {
		return s3err.InvalidRequest.WithMessage("The object (%d bytes) is larger than the transform's limit of %d bytes.", info.Size, limit).
			WithHint("Raise limits.max_body in the plugin's manifest.")
	}
	var rd io.ReadCloser
	if info.Encryption != nil {
		rd = plainReader(obj, dk, base, 0, info.Size)
	} else if rd, err = obj.Reader(0, info.Size); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(rd, limit+1))
	rd.Close()
	if err != nil {
		return err
	}
	params := map[string]string{}
	for k, v := range q.r.URL.Query() {
		if p, ok := strings.CutPrefix(k, "x-pinion-param-"); ok && len(v) > 0 {
			params[p] = v[0]
		}
	}
	res, err := q.s.Plugins.Transform(q.ctx(), name, plugin.TransformRequest{Bucket: q.bucket, Key: q.key, ContentType: info.ContentType,
		Metadata: info.UserMeta, Body: body, Params: params, Principal: q.ident.AccessKey})
	if err == nil && res.Error != "" {
		err = errors.New(res.Error)
	}
	if err != nil {
		return s3err.TransformFailed.WithMessage("The transform %s failed: %v", name, err)
	}
	h := q.w.Header()
	ct := res.ContentType
	if ct == "" {
		ct = info.ContentType
	}
	h.Set("Content-Type", ct)
	h.Set("Content-Length", strconv.Itoa(len(res.Body)))
	h.Set("Last-Modified", info.ModTime.UTC().Format(http.TimeFormat))
	h.Set("X-Pinion-Transform", name)
	h.Del("ETag")
	q.w.WriteHeader(http.StatusOK)
	if !head {
		_, _ = q.w.Write(res.Body)
	}
	return nil
}
