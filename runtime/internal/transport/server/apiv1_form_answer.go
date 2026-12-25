package server

import (
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func v1FormValueEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	}
	return false
}

func v1FormNumber(v any) (float64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, false
		}
		n = f
	default:
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}

func v1FormBound(field map[string]any, key string) (float64, bool) {
	if raw, ok := field[key]; ok {
		return v1FormNumber(raw)
	}
	return 0, false
}

func v1FormFormat(n float64) string {
	return strconv.FormatFloat(n, 'f', -1, 64)
}

func v1FormBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "yes", "1", "on", "y", "false", "no", "0", "off", "n":
			return true
		}
	}
	return false
}

func v1FormCustomRefused(field map[string]any) bool {
	allow, ok := field["allow_custom"].(bool)
	return ok && !allow
}

func v1FormFieldFits(field map[string]any, v any) string {
	kind, _ := field["type"].(string)
	options := v1Strings(field["options"])
	if kind == "" && len(options) > 0 {
		kind = "select"
	}
	switch kind {
	case "number", "integer", "range", "rating":
		n, ok := v1FormNumber(v)
		if !ok {
			return "a number"
		}
		if kind == "integer" && n != math.Trunc(n) {
			return "a whole number"
		}
		if lo, ok := v1FormBound(field, "min"); ok && n < lo {
			return "at least " + v1FormFormat(lo)
		}
		if hi, ok := v1FormBound(field, "max"); ok && n > hi {
			return "at most " + v1FormFormat(hi)
		}
		return ""
	case "boolean":
		if !v1FormBool(v) {
			return "true or false"
		}
		return ""
	case "select":
		s, ok := v.(string)
		if !ok {
			return "one of the options, as a string"
		}
		if v1FormCustomRefused(field) && !slices.Contains(options, s) {
			return strconv.Quote(s) + " is not one of the options"
		}
		return ""
	case "multiselect":
		list, ok := v.([]any)
		if !ok {
			return "an array of strings"
		}
		for _, it := range list {
			s, ok := it.(string)
			if !ok {
				return "an array of strings"
			}
			if v1FormCustomRefused(field) && !slices.Contains(options, s) {
				return strconv.Quote(s) + " is not one of the options"
			}
		}
		return ""
	}
	s, isText := v.(string)
	switch kind {
	case "text", "textarea", "email", "url", "date", "time", "password":
		if !isText {
			return "a string"
		}
	}
	if !isText {
		return ""
	}
	switch kind {
	case "email":
		if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
			return "an email address"
		}
	case "url":
		if u, err := url.Parse(s); err != nil || u.Scheme == "" || (u.Host == "" && u.Opaque == "") {
			return "an absolute URL, such as https://example.com"
		}
	case "date":
		if _, err := time.Parse(time.DateOnly, s); err != nil {
			return "a date as YYYY-MM-DD"
		}
	case "time":
		if _, err := time.Parse("15:04", s); err != nil {
			if _, err := time.Parse(time.TimeOnly, s); err != nil {
				return "a time as HH:MM or HH:MM:SS"
			}
		}
	}
	if lo, ok := v1FormBound(field, "min_length"); ok && float64(utf8.RuneCountInString(s)) < lo {
		return "at least " + v1FormFormat(lo) + " characters"
	}
	if hi, ok := v1FormBound(field, "max_length"); ok && float64(utf8.RuneCountInString(s)) > hi {
		return "at most " + v1FormFormat(hi) + " characters"
	}
	if p, _ := field["pattern"].(string); p != "" {
		if re, err := regexp.Compile("^(?:" + p + ")$"); err == nil && !re.MatchString(s) {
			return "must match the pattern " + p
		}
	}
	return ""
}
