// SPDX-License-Identifier: MIT OR Apache-2.0

package lifecycle

import (
	"strings"
	"testing"
	"time"
)

func TestParseAndValidate(t *testing.T) {
	good := `<LifecycleConfiguration><Rule><ID>tmp</ID><Status>Enabled</Status><Filter><Prefix>tmp/</Prefix></Filter>
		<Expiration><Days>3</Days></Expiration></Rule></LifecycleConfiguration>`
	c, err := Parse([]byte(good))
	if err != nil || len(c.Rules) != 1 || c.Rules[0].prefix() != "tmp/" {
		t.Fatalf("parse: %v %+v", err, c)
	}
	if !strings.Contains(string(c.Marshal()), "<Days>3</Days>") {
		t.Fatalf("marshal: %s", c.Marshal())
	}
	bad := map[string]string{
		"no action":    `<LifecycleConfiguration><Rule><Status>Enabled</Status></Rule></LifecycleConfiguration>`,
		"bad status":   `<LifecycleConfiguration><Rule><Status>On</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
		"zero days":    `<LifecycleConfiguration><Rule><Status>Enabled</Status><Expiration><Days>0</Days></Expiration></Rule></LifecycleConfiguration>`,
		"two kinds":    `<LifecycleConfiguration><Rule><Status>Enabled</Status><Expiration><Days>1</Days><Date>2026-12-01T00:00:00Z</Date></Expiration></Rule></LifecycleConfiguration>`,
		"not midnight": `<LifecycleConfiguration><Rule><Status>Enabled</Status><Expiration><Date>2026-12-01T10:00:00Z</Date></Expiration></Rule></LifecycleConfiguration>`,
		"duplicate id": `<LifecycleConfiguration><Rule><ID>a</ID><Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule><Rule><ID>a</ID><Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
	}
	for name, doc := range bad {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Transitions go to COLD, the cold tier; other classes are refused.
	tr := `<LifecycleConfiguration><Rule><Status>Enabled</Status><Transition><Days>30</Days><StorageClass>GLACIER</StorageClass></Transition></Rule></LifecycleConfiguration>`
	if _, err := Parse([]byte(tr)); !IsInvalidStorageClass(err) {
		t.Errorf("transition to GLACIER: %v", err)
	}
	cold := `<LifecycleConfiguration><Rule><Status>Enabled</Status><Filter><Prefix>logs/</Prefix></Filter><Transition><Days>30</Days><StorageClass>COLD</StorageClass></Transition></Rule></LifecycleConfiguration>`
	lc, err := Parse([]byte(cold))
	if err != nil || len(lc.Rules[0].Transitions) != 1 || *lc.Rules[0].Transitions[0].Days != 30 {
		t.Fatalf("transition to COLD: %+v %v", lc, err)
	}
	if again, err := Parse(lc.Marshal()); err != nil || again.Rules[0].Transitions[0].StorageClass != "COLD" {
		t.Fatalf("round trip: %v", err)
	}
	nct := `<LifecycleConfiguration><Rule><Status>Enabled</Status><NoncurrentVersionTransition><NoncurrentDays>30</NoncurrentDays><StorageClass>COLD</StorageClass></NoncurrentVersionTransition></Rule></LifecycleConfiguration>`
	if _, err := Parse([]byte(nct)); !IsNotImplemented(err) {
		t.Errorf("noncurrent transition: %v", err)
	}
}

func TestDueRoundsToMidnightUTC(t *testing.T) {
	mt := time.Date(2026, 11, 28, 15, 30, 0, 0, time.UTC)
	if got := Due(mt, 1); !got.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("Due = %v", got)
	}
	mid := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	if got := Due(mid, 1); !got.Equal(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("Due at midnight = %v", got)
	}
}

func TestMatches(t *testing.T) {
	p := "logs/"
	gt := int64(10)
	r := Rule{Status: "Enabled", Filter: &Filter{And: &And{Prefix: &p, Tags: []Tag{{"env", "dev"}}, ObjectSizeGreaterThan: &gt}}}
	if !r.Matches(Object{Key: "logs/a", Size: 11, Tags: map[string]string{"env": "dev"}}) {
		t.Error("should match")
	}
	for _, o := range []Object{
		{Key: "other/a", Size: 11, Tags: map[string]string{"env": "dev"}},
		{Key: "logs/a", Size: 11, Tags: map[string]string{"env": "prod"}},
		{Key: "logs/a", Size: 5, Tags: map[string]string{"env": "dev"}},
	} {
		if r.Matches(o) {
			t.Errorf("should not match %+v", o)
		}
	}
	r.Status = "Disabled"
	if r.Matches(Object{Key: "logs/a", Size: 11, Tags: map[string]string{"env": "dev"}}) {
		t.Error("disabled rule matched")
	}
}
