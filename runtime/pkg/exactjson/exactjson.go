// Package exactjson decodes JSON as encoding/json does, and keeps whole numbers that a float64 cannot hold: the ids of
// many services have 18 digits or more, and one digit changed names another record.
package exactjson

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// maxExact is the largest whole number up to which a float64 holds every one.
const maxExact = 1 << 53

// Object decodes an object. Its numbers are float64, except the whole ones too large for it, which are json.Number.
func Object(data []byte) (map[string]any, error) {
	var out map[string]any
	err := decode(data, &out)
	return out, err
}

// Value decodes any value, with the numbers of Object.
func Value(data []byte) (any, error) {
	var out any
	err := decode(data, &out)
	return out, err
}

func decode[T any](data []byte, out *T) error {
	if !hasLongNumber(data) {
		return json.Unmarshal(data, out)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		var none T
		*out = none
		return json.Unmarshal(data, out)
	}
	if whole, ok := numbers(any(*out)).(T); ok {
		*out = whole
	}
	return nil
}

// hasLongNumber says whether 16 digits follow one another: a shorter number needs no care.
func hasLongNumber(data []byte) bool {
	run := 0
	for _, c := range data {
		if c < '0' || c > '9' {
			run = 0
			continue
		}
		if run++; run >= 16 {
			return true
		}
	}
	return false
}

func numbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			val[k] = numbers(item)
		}
	case []any:
		for i, item := range val {
			val[i] = numbers(item)
		}
	case json.Number:
		return number(val)
	}
	return v
}

func number(n json.Number) any {
	if !strings.ContainsAny(string(n), ".eE") {
		if i, err := n.Int64(); err != nil || i < -maxExact || i > maxExact {
			return n
		}
	}
	if f, err := n.Float64(); err == nil {
		return f
	}
	return n
}
