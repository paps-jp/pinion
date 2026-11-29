// SPDX-License-Identifier: MIT OR Apache-2.0

package apply

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type schemaNode struct {
	Properties map[string]*schemaNode `json:"properties"`
	Items      *schemaNode            `json:"items"`
	Pattern    string                 `json:"pattern"`
}

// The JSON Schema of pinion.yaml lists exactly the fields that pinion apply
// reads (it sets additionalProperties: false), and its patterns are valid
// ECMA-262 (no inline flags such as (?i)).
func TestSchemaMatchesFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "schema", "pinion.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root schemaNode
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	var walk func(path string, n *schemaNode, typ reflect.Type)
	walk = func(path string, n *schemaNode, typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
			if n.Items != nil {
				n = n.Items
			}
		}
		if typ.Kind() != reflect.Struct {
			return
		}
		var fields, props []string
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			fields = append(fields, name)
			if p, ok := n.Properties[name]; ok {
				walk(path+"."+name, p, f.Type)
			}
		}
		for name := range n.Properties {
			props = append(props, name)
		}
		sort.Strings(fields)
		sort.Strings(props)
		if !reflect.DeepEqual(fields, props) {
			t.Errorf("%s: the schema has %v, pinion apply reads %v", path, props, fields)
		}
	}
	walk("pinion.yaml", &root, reflect.TypeOf(File{}))

	var patterns func(path string, n *schemaNode)
	patterns = func(path string, n *schemaNode) {
		if strings.Contains(n.Pattern, "(?") {
			t.Errorf("%s: pattern %q uses a construct that is not ECMA-262", path, n.Pattern)
		}
		for k, p := range n.Properties {
			patterns(path+"."+k, p)
		}
		if n.Items != nil {
			patterns(path+"[]", n.Items)
		}
	}
	patterns("pinion.yaml", &root)
}
