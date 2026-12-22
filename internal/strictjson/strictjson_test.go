package strictjson

import "testing"

func TestUnmarshal(t *testing.T) {
	for doc, ok := range map[string]bool{
		`{"a":1}`:            true,
		`{}`:                 true,
		" {\"a\":1}\n":       true,
		`{"a":1,"b":2}`:      false,
		`{"a":1}{"a":2}`:     false,
		`{"a":1} x`:          false,
		`{"a":"text"}`:       false,
		`{"a":1`:             false,
		``:                   false,
		`{"a":1}` + "\x00":   false,
		`{"nested":{"a":1}}`: false,
	} {
		var v struct {
			A int `json:"a"`
		}
		if err := Unmarshal([]byte(doc), &v); (err == nil) != ok {
			t.Errorf("%q: %v", doc, err)
		}
	}
}
