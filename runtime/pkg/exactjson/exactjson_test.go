package exactjson

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestObject_KeepsTheDigitsOfALongId(t *testing.T) {
	const in = `{"id":1234567890123456789,"n":3,"ratio":0.1234567890123456789,"card":"4111111111111111","deep":[{"id":-9007199254740993}]}`
	got, err := Object([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if got["n"] != float64(3) || got["ratio"] != 0.1234567890123456789 || got["card"] != "4111111111111111" {
		t.Fatalf("the other values are those of encoding/json: %#v", got)
	}
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var ids struct {
		ID   json.Number
		Deep []struct{ ID json.Number }
	}
	if err := json.Unmarshal(out, &ids); err != nil {
		t.Fatal(err)
	}
	if ids.ID != "1234567890123456789" || ids.Deep[0].ID != "-9007199254740993" {
		t.Fatalf("an id lost digits: %s", out)
	}
}

func TestValue_AgreesWithTheStandardDecoder(t *testing.T) {
	for _, in := range []string{
		`null`, `{}`, `[1,"a",true]`, `{"a":1}`, `{"a":`, `{} trailing 1234567890123456`, `{"a":9007199254740992}`,
		`{"a":1234567890123456.5}`, `{"a":"1234567890123456789"}`, `1e400`,
	} {
		var want any
		wantErr := json.Unmarshal([]byte(in), &want)
		got, err := Value([]byte(in))
		if (err == nil) != (wantErr == nil) {
			t.Fatalf("%s: error %v, encoding/json says %v", in, err, wantErr)
		}
		if err == nil && !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %#v, encoding/json gives %#v", in, got, want)
		}
	}
	if got, err := Object([]byte(`null`)); got != nil || err != nil {
		t.Fatalf("null is no object: %v %v", got, err)
	}
}
