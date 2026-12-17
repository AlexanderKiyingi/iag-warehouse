package deptnames

import (
	"encoding/json"
	"strings"
	"testing"
)

func namer(code string) string {
	switch code {
	case "":
		return "General"
	case "FLEET":
		return "Fleet & Transport"
	}
	return code
}

func TestAnnotateNested(t *testing.T) {
	data := map[string]any{
		"department": "FLEET",
		"lines": []map[string]any{
			{"department": "", "qty": 1},
			{"department": "Legacy text"},
		},
		"moves": []any{map[string]any{"from_department": "FLEET", "to_department": ""}},
		"dept":  "FLEET",
		"other": map[string]any{"department": 3}, // not a string: left alone
	}
	Annotate(data, namer)
	if data["department_name"] != "Fleet & Transport" || data["dept_name"] != "Fleet & Transport" {
		t.Fatalf("top level: %+v", data)
	}
	lines := data["lines"].([]map[string]any)
	if lines[0]["department_name"] != "General" || lines[1]["department_name"] != "Legacy text" {
		t.Fatalf("lines: %+v", lines)
	}
	mv := data["moves"].([]any)[0].(map[string]any)
	if mv["from_department_name"] != "Fleet & Transport" || mv["to_department_name"] != "General" {
		t.Fatalf("moves: %+v", mv)
	}
	if _, has := data["other"].(map[string]any)["department_name"]; has {
		t.Fatal("a non-string department must not be named")
	}
}

func TestAnnotateKeepsAnExistingName(t *testing.T) {
	data := map[string]any{"department": "FLEET", "department_name": "Sent by caller"}
	Annotate(data, namer)
	if data["department_name"] != "Sent by caller" {
		t.Fatal("an existing *_name must win")
	}
}

func TestAnnotateJSON(t *testing.T) {
	in := []byte(`{"items":[{"department":"FLEET","qty":12345678901234567890.125}]}`)
	out := AnnotateJSON(in, namer)
	if !strings.Contains(string(out), `12345678901234567890.125`) {
		t.Fatalf("numbers must survive exactly: %s", out)
	}
	var v struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Items) != 1 || v.Items[0]["department_name"] != "Fleet & Transport" {
		t.Fatalf("name missing: %s", out)
	}
	plain := []byte(`{"id":"x","qty":1}`)
	if got := AnnotateJSON(plain, namer); string(got) != string(plain) {
		t.Fatalf("a body with no department must come back byte for byte: %s", got)
	}
	bad := []byte(`{"department": oops`)
	if got := AnnotateJSON(bad, namer); string(got) != string(bad) {
		t.Fatal("an unparsable body must come back unchanged")
	}
}
