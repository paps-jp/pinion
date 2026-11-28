// SPDX-License-Identifier: MIT OR Apache-2.0

package notify

import "testing"

func TestParseAndMatch(t *testing.T) {
	raw := `<NotificationConfiguration>
	  <QueueConfiguration><Id>imgs</Id><Queue>arn:pinion:sqs::a:webhook</Queue><Event>s3:ObjectCreated:*</Event>
	    <Filter><S3Key><FilterRule><Name>prefix</Name><Value>img/</Value></FilterRule><FilterRule><Name>suffix</Name><Value>.jpg</Value></FilterRule></S3Key></Filter></QueueConfiguration>
	  <TopicConfiguration><Id>all-deletes</Id><Topic>arn:minio:sqs::b:webhook</Topic><Event>s3:ObjectRemoved:Delete</Event></TopicConfiguration>
	</NotificationConfiguration>`
	c, err := Parse([]byte(raw), map[string]bool{"a": true, "b": true})
	if err != nil {
		t.Fatal(err)
	}
	if m := c.Match("s3:ObjectCreated:Put", "img/x.jpg"); len(m) != 1 || m[0] != [2]string{"imgs", "a"} {
		t.Fatalf("match: %v", m)
	}
	for _, k := range []string{"img/x.png", "doc/x.jpg"} {
		if m := c.Match("s3:ObjectCreated:Put", k); len(m) != 0 {
			t.Fatalf("filtered %s: %v", k, m)
		}
	}
	if m := c.Match("s3:ObjectRemoved:Delete", "anything"); len(m) != 1 || m[0][1] != "b" {
		t.Fatalf("delete match: %v", m)
	}
	if m := c.Match("s3:ObjectRemoved:DeleteMarkerCreated", "anything"); len(m) != 0 {
		t.Fatalf("exact event name: %v", m)
	}
	if _, err := Parse([]byte(raw), map[string]bool{"a": true}); err == nil {
		t.Fatal("unknown target accepted")
	}
	bad := `<NotificationConfiguration><QueueConfiguration><Queue>arn:pinion:sqs::a:webhook</Queue><Event>s3:Bogus</Event></QueueConfiguration></NotificationConfiguration>`
	if _, err := Parse([]byte(bad), map[string]bool{"a": true}); err == nil {
		t.Fatal("unknown event accepted")
	}
}
