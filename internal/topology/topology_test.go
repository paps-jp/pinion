// SPDX-License-Identifier: MIT OR Apache-2.0

package topology

import (
	"strings"
	"testing"
)

func TestExpandEllipses(t *testing.T) {
	got, err := ExpandEllipses([]string{"/data{1...3}", "http://node{1...2}/d{01...02}", "/plain"})
	if err != nil {
		t.Fatal(err)
	}
	want := "/data1,/data2,/data3,http://node1/d01,http://node1/d02,http://node2/d01,http://node2/d02,/plain"
	if strings.Join(got, ",") != want {
		t.Fatalf("got %v", got)
	}
	if _, err := ExpandEllipses([]string{"/d{3...1}"}); err == nil {
		t.Fatal("expected error for reversed range")
	}
}
