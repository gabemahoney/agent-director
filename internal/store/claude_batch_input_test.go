package store

import "testing"

// b.hb2: argument comparison must never round numbers or erase JSON types,
// missing keys, array order, or ambiguous duplicate keys to obtain proof.
func TestBatchProofExactInput(t *testing.T) {
	for _, tc := range []struct {
		name, a, b string
		equal      bool
	}{
		{"key order", `{"a":[1,true,null],"b":{}}`, ` { "b":{}, "a":[1,true,null] }`, true},
		{"large integers", `{"a":9007199254740992}`, `{"a":9007199254740993}`, false},
		{"decimal spelling", `{"a":1}`, `{"a":1.0}`, false},
		{"exponent spelling", `{"a":1}`, `{"a":1e0}`, false},
		{"same number spelling", `{"a":1.0}`, ` { "a":1.0 } `, true},
		{"string number", `{"a":"1"}`, `{"a":1}`, false},
		{"missing null", `{}`, `{"a":null}`, false},
		{"null empty object", `null`, `{}`, false},
		{"empty object array", `{}`, `[]`, false},
		{"array order", `[1,2]`, `[2,1]`, false},
		{"nested duplicate", `{"a":{"b":1,"b":2}}`, `{"a":{"b":2}}`, false},
		{"malformed", `{`, `{}`, false},
		{"absent input", ``, `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := equalBatchInput([]byte(tc.a), []byte(tc.b)); got != tc.equal {
				t.Errorf("input equality = %v; want %v", got, tc.equal)
			}
		})
	}
}
