// SPDX-License-Identifier: MIT OR Apache-2.0

package yamlite

import (
	"encoding/json"
	"testing"
)

func TestUnmarshal(t *testing.T) {
	doc := `# pinion.yaml
version: 1
buckets:
  - name: artifacts        # CI outputs
    trash: 7d
    lifecycle:
      - id: ci
        prefix: "ci/"
        expireDays: 14
    cors:
      - origins: [https://app.example.com, "https://*.example.test"]
        methods: [GET, PUT]
        maxAge: 600
  - name: site
    policy: public-read
users:
  - accessKey: ci-bot
    policies:
      - readwrite
    enabled: true
    note: 'it''s fine'
policies:
  - name: p
    document: {Version: "2012-10-17", Statement: [{Effect: Allow, Action: "s3:*", Resource: "*"}]}
script: |
  line one
  line two
empty:
`
	v, err := Unmarshal([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(v)
	want := `{"buckets":[{"cors":[{"maxAge":600,"methods":["GET","PUT"],"origins":["https://app.example.com","https://*.example.test"]}],"lifecycle":[{"expireDays":14,"id":"ci","prefix":"ci/"}],"name":"artifacts","trash":"7d"},{"name":"site","policy":"public-read"}],"empty":null,"policies":[{"document":{"Statement":[{"Action":"s3:*","Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"},"name":"p"}],"script":"line one\nline two\n","users":[{"accessKey":"ci-bot","enabled":true,"note":"it's fine","policies":["readwrite"]}],"version":1}`
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	for _, bad := range []string{"a: 1\n  b: 2\n", "a: 1\na: 2\n", "\tx: 1\n", "x: [1, 2\n", "just text\n"} {
		if _, err := Unmarshal([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
