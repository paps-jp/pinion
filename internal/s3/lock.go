// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"encoding/xml"
	"net/http"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// Object Lock (WORM): S3 API reference, "Locking objects with Object Lock".

type defaultRetentionXML struct {
	Mode  string `xml:"Mode"`
	Days  int    `xml:"Days,omitempty"`
	Years int    `xml:"Years,omitempty"`
}

type objectLockRuleXML struct {
	DefaultRetention *defaultRetentionXML `xml:"DefaultRetention"`
}

type objectLockConfiguration struct {
	XMLName           xml.Name           `xml:"ObjectLockConfiguration"`
	Xmlns             string             `xml:"xmlns,attr,omitempty"`
	ObjectLockEnabled string             `xml:"ObjectLockEnabled,omitempty"`
	Rule              *objectLockRuleXML `xml:"Rule,omitempty"`
}

type retentionXML struct {
	XMLName         xml.Name `xml:"Retention"`
	Xmlns           string   `xml:"xmlns,attr,omitempty"`
	Mode            string   `xml:"Mode,omitempty"`
	RetainUntilDate string   `xml:"RetainUntilDate,omitempty"`
}

type legalHoldXML struct {
	XMLName xml.Name `xml:"LegalHold"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
	Status  string   `xml:"Status"`
}

var (
	errLockNotEnabled = s3err.InvalidRequest.WithMessage("Bucket is missing Object Lock Configuration.").
				WithHint("Create the bucket with Object Lock enabled (x-amz-bucket-object-lock-enabled: true, or `pinion mb --lock governance:30d`).")
	errNoRetention = s3err.NoSuchObjectLockConfiguration.WithMessage("The specified object does not have a ObjectLock configuration.")
	errNoLegalHold = s3err.NoSuchObjectLockConfiguration.WithMessage("The specified object does not have a legal hold configuration.")
)

// lockConfig returns the bucket's Object Lock configuration (nil when the
// bucket has no Object Lock).
func (q *request) lockConfig() (*objectLockConfiguration, error) {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return nil, err
	}
	if len(cfg.ObjectLock) == 0 {
		return nil, nil
	}
	var c objectLockConfiguration
	if err := xml.Unmarshal(cfg.ObjectLock, &c); err != nil {
		return nil, err
	}
	if c.ObjectLockEnabled != "Enabled" {
		return nil, nil
	}
	return &c, nil
}

func validMode(m string) bool { return m == storage.LockGovernance || m == storage.LockCompliance }

func (c *objectLockConfiguration) defaultRetention(now time.Time) *storage.Retention {
	if c == nil || c.Rule == nil || c.Rule.DefaultRetention == nil {
		return nil
	}
	d := c.Rule.DefaultRetention
	until := now.AddDate(d.Years, 0, d.Days)
	return &storage.Retention{Mode: d.Mode, Until: until.UTC()}
}

// lockOptions reads the Object Lock headers of a write (PutObject,
// CreateMultipartUpload, CopyObject) and applies the bucket's default
// retention when none is given.
func (q *request) lockOptions(opts *storage.PutOptions) error {
	h := q.r.Header
	mode := h.Get("X-Amz-Object-Lock-Mode")
	until := h.Get("X-Amz-Object-Lock-Retain-Until-Date")
	hold := h.Get("X-Amz-Object-Lock-Legal-Hold")
	lc, err := q.lockConfig()
	if err != nil {
		return err
	}
	if lc == nil {
		if mode != "" || until != "" || hold != "" {
			return errLockNotEnabled
		}
		return nil
	}
	if (mode == "") != (until == "") {
		return s3err.InvalidArgument.WithMessage("x-amz-object-lock-mode and x-amz-object-lock-retain-until-date must be given together.")
	}
	if mode != "" {
		if !validMode(mode) {
			return s3err.InvalidArgument.WithMessage("Unknown wormMode directive.").WithHint("Use GOVERNANCE or COMPLIANCE.")
		}
		t, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return s3err.InvalidArgument.WithMessage("The retain until date must be in ISO 8601 format.")
		}
		if !t.After(time.Now()) {
			return s3err.InvalidArgument.WithMessage("The retain until date must be in the future!")
		}
		if err := q.authorize("s3:PutObjectRetention", arnObject(q.bucket, q.key)); err != nil {
			return err
		}
		opts.Retention = &storage.Retention{Mode: mode, Until: t.UTC()}
	} else {
		opts.Retention = lc.defaultRetention(time.Now())
	}
	switch hold {
	case "":
	case "ON", "OFF":
		if err := q.authorize("s3:PutObjectLegalHold", arnObject(q.bucket, q.key)); err != nil {
			return err
		}
		opts.LegalHold = hold == "ON"
	default:
		return s3err.InvalidArgument.WithMessage("Legal Hold must be either of 'ON' or 'OFF'.")
	}
	return nil
}

// setLockHeaders adds the Object Lock headers of a version to a response.
func setLockHeaders(h http.Header, info storage.ObjectInfo) {
	if info.Retention != nil {
		h.Set("X-Amz-Object-Lock-Mode", info.Retention.Mode)
		h.Set("X-Amz-Object-Lock-Retain-Until-Date", info.Retention.Until.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	if info.LegalHold {
		h.Set("X-Amz-Object-Lock-Legal-Hold", "ON")
	}
}

// bypassGovernance reads x-amz-bypass-governance-retention and checks the
// permission it needs.
func (q *request) bypassGovernance(key string) (bool, error) {
	if !strings.EqualFold(q.r.Header.Get("X-Amz-Bypass-Governance-Retention"), "true") {
		return false, nil
	}
	if err := q.authorize("s3:BypassGovernanceRetention", arnObject(q.bucket, key)); err != nil {
		return false, err
	}
	return true, nil
}

// ---------------------------------------------------------------- bucket

func (q *request) getObjectLockConfiguration() error {
	lc, err := q.lockConfig()
	if err != nil {
		return err
	}
	if lc == nil {
		return s3err.ObjectLockConfigurationNotFound
	}
	lc.Xmlns = xmlns
	return q.writeXML(http.StatusOK, lc)
}

func (q *request) putObjectLockConfiguration() error {
	var req objectLockConfiguration
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	if req.ObjectLockEnabled != "Enabled" {
		return s3err.MalformedXML.WithMessage("ObjectLockEnabled must be Enabled.")
	}
	if r := req.Rule; r != nil {
		d := r.DefaultRetention
		if d == nil || !validMode(d.Mode) || (d.Days != 0 && d.Years != 0) {
			return s3err.MalformedXML.WithMessage("DefaultRetention needs a Mode (GOVERNANCE or COMPLIANCE) and either Days or Years.")
		}
		if d.Days <= 0 && d.Years <= 0 {
			return s3err.InvalidRetentionPeriod
		}
	}
	req.Xmlns = ""
	raw, err := xml.Marshal(req)
	if err != nil {
		return err
	}
	err = q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		if len(c.ObjectLock) == 0 && c.Versioning != storage.VersioningEnabled {
			return s3err.InvalidBucketState.WithMessage("Versioning must be 'Enabled' on the bucket to apply a Object Lock configuration.")
		}
		c.ObjectLock = raw
		return nil
	})
	if err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

// enableObjectLock is used by CreateBucket with x-amz-bucket-object-lock-enabled.
func (q *request) enableObjectLock() error {
	raw, _ := xml.Marshal(objectLockConfiguration{ObjectLockEnabled: "Enabled"})
	return q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Versioning = storage.VersioningEnabled
		c.ObjectLock = raw
		return nil
	})
}

// ---------------------------------------------------------------- objects

func (q *request) getObjectRetention() error {
	info, err := q.s.Layer.StatObject(q.ctx(), q.bucket, q.key, q.versionID())
	if err != nil {
		return err
	}
	if info.Retention == nil {
		return errNoRetention
	}
	return q.writeXML(http.StatusOK, retentionXML{Xmlns: xmlns, Mode: info.Retention.Mode,
		RetainUntilDate: info.Retention.Until.UTC().Format("2006-01-02T15:04:05.000Z")})
}

func (q *request) putObjectRetention() error {
	lc, err := q.lockConfig()
	if err != nil {
		return err
	}
	if lc == nil {
		return errLockNotEnabled
	}
	var req retentionXML
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	u := storage.LockUpdate{SetRetention: true}
	if req.Mode != "" || req.RetainUntilDate != "" {
		if !validMode(req.Mode) {
			return s3err.MalformedXML.WithMessage("Mode must be GOVERNANCE or COMPLIANCE.")
		}
		t, err := time.Parse(time.RFC3339, req.RetainUntilDate)
		if err != nil {
			return s3err.MalformedXML.WithMessage("RetainUntilDate must be in ISO 8601 format.")
		}
		if !t.After(time.Now()) {
			return s3err.InvalidArgument.WithMessage("The retain until date must be in the future!")
		}
		u.Retention = &storage.Retention{Mode: req.Mode, Until: t.UTC()}
	}
	if u.Bypass, err = q.bypassGovernance(q.key); err != nil {
		return err
	}
	if err := q.s.Layer.PutObjectLock(q.ctx(), q.bucket, q.key, q.versionID(), u); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) getObjectLegalHold() error {
	info, err := q.s.Layer.StatObject(q.ctx(), q.bucket, q.key, q.versionID())
	if err != nil {
		return err
	}
	lc, err := q.lockConfig()
	if err != nil {
		return err
	}
	if lc == nil {
		return errNoLegalHold
	}
	status := "OFF"
	if info.LegalHold {
		status = "ON"
	}
	return q.writeXML(http.StatusOK, legalHoldXML{Xmlns: xmlns, Status: status})
}

func (q *request) putObjectLegalHold() error {
	lc, err := q.lockConfig()
	if err != nil {
		return err
	}
	if lc == nil {
		return errLockNotEnabled
	}
	var req legalHoldXML
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	if req.Status != "ON" && req.Status != "OFF" {
		return s3err.MalformedXML.WithMessage("Status must be ON or OFF.")
	}
	on := req.Status == "ON"
	if err := q.s.Layer.PutObjectLock(q.ctx(), q.bucket, q.key, q.versionID(), storage.LockUpdate{LegalHold: &on}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}
