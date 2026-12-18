// Package deptnames labels department codes for people. Departments are stored
// as HR department codes (migration 044); every response and event that
// carries a department also carries its name next to it:
//
//	"department": "FLEET", "department_name": "Fleet & Transport"
//
// The keys labelled are department, to_department, from_department and dept
// (stock thresholds); each gains <key>_name unless the payload already has
// one. General stock ("") is named "General"; a value HR does not know (one
// written before the remap) is named as itself.
package deptnames

import (
	"bytes"
	"encoding/json"
)

// Keys are the department-valued JSON keys that get a <key>_name sibling.
var Keys = []string{"department", "to_department", "from_department", "dept"}

// Namer labels one stored department value.
type Namer func(code string) string

// Annotate walks a decoded JSON value (maps, slices, nested) and adds the
// name beside every department key holding a string. It changes v in place.
func Annotate(v any, name Namer) {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range Keys {
			code, ok := t[k].(string)
			if !ok {
				continue
			}
			if _, has := t[k+"_name"]; has {
				continue
			}
			t[k+"_name"] = name(code)
		}
		for _, child := range t {
			Annotate(child, name)
		}
	case []any:
		for _, child := range t {
			Annotate(child, name)
		}
	case []map[string]any:
		for _, child := range t {
			Annotate(child, name)
		}
	}
}

// mentionsDepartment is a cheap test that a JSON body could hold a
// department key, so bodies without one are passed through untouched.
func mentionsDepartment(body []byte) bool {
	return bytes.Contains(body, []byte(`department"`)) || bytes.Contains(body, []byte(`"dept"`))
}

// AnnotateJSON adds department names to a JSON document. A body with no
// department key, or that does not parse, comes back unchanged.
func AnnotateJSON(body []byte, name Namer) []byte {
	if !mentionsDepartment(body) {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep every number exactly as written
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return body
	}
	Annotate(doc, name)
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}
