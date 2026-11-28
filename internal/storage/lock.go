// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"errors"
	"fmt"
	"time"
)

// Object Lock retention modes (S3 semantics).
const (
	// LockGovernance protects a version until the retention date; users with
	// s3:BypassGovernanceRetention can delete it or shorten the retention by
	// sending x-amz-bypass-governance-retention: true.
	LockGovernance = "GOVERNANCE"
	// LockCompliance protects a version until the retention date; nobody,
	// including the root user, can delete it or shorten the retention.
	LockCompliance = "COMPLIANCE"
)

// Retention is the Object Lock retention of a version.
type Retention struct {
	Mode  string    `json:"mode"`
	Until time.Time `json:"until"`
}

// Active reports whether the retention protects the version at now.
func (r *Retention) Active(now time.Time) bool { return r != nil && r.Until.After(now) }

// ErrObjectLocked is returned when an operation would delete or weaken the
// protection of a version under Object Lock.
var ErrObjectLocked = errors.New("the object version is protected by Object Lock")

// LockedError explains why a version is locked. errors.Is(err,
// ErrObjectLocked) is true.
type LockedError struct{ Reason string }

func (e *LockedError) Error() string        { return ErrObjectLocked.Error() + ": " + e.Reason }
func (e *LockedError) Is(target error) bool { return target == ErrObjectLocked }

// CheckDeletable reports whether a version with the given retention and
// legal hold may be deleted permanently.
func CheckDeletable(r *Retention, legalHold, bypassGovernance bool, now time.Time) error {
	if legalHold {
		return &LockedError{Reason: "a legal hold is set (remove it first)"}
	}
	if !r.Active(now) {
		return nil
	}
	if r.Mode == LockGovernance && bypassGovernance {
		return nil
	}
	return &LockedError{Reason: fmt.Sprintf("%s retention until %s", r.Mode, r.Until.UTC().Format(time.RFC3339))}
}

// CheckRetentionChange reports whether the retention of a version may change
// from cur to next (nil removes it). Extending in the same mode is always
// allowed; shortening, removing or changing the mode needs GOVERNANCE plus
// the bypass permission (COMPLIANCE can only be extended).
func CheckRetentionChange(cur, next *Retention, bypassGovernance bool, now time.Time) error {
	if !cur.Active(now) {
		return nil
	}
	// Shortening, removing or changing the mode of an active retention
	// (GOVERNANCE to COMPLIANCE included) needs the governance bypass;
	// COMPLIANCE can only be extended.
	weaker := next == nil || next.Until.Before(cur.Until) || next.Mode != cur.Mode
	if !weaker {
		return nil
	}
	if cur.Mode == LockGovernance && bypassGovernance {
		return nil
	}
	return &LockedError{Reason: fmt.Sprintf("the current %s retention until %s cannot be shortened, removed or changed to another mode",
		cur.Mode, cur.Until.UTC().Format(time.RFC3339))}
}

// LockUpdate changes the Object Lock settings of a version.
type LockUpdate struct {
	// SetRetention replaces the retention with Retention (nil removes it).
	SetRetention bool
	Retention    *Retention
	// LegalHold, when non-nil, sets or clears the legal hold.
	LegalHold *bool
	// Bypass allows weakening a GOVERNANCE retention.
	Bypass bool
	Now    time.Time
}

// Apply checks and applies u to a version's retention and legal hold.
func (u LockUpdate) Apply(r **Retention, legal *bool) error {
	now := u.Now
	if now.IsZero() {
		now = time.Now()
	}
	if u.SetRetention {
		if err := CheckRetentionChange(*r, u.Retention, u.Bypass, now); err != nil {
			return err
		}
		*r = u.Retention
	}
	if u.LegalHold != nil {
		*legal = *u.LegalHold
	}
	return nil
}
