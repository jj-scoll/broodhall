package secretmask

import (
	"encoding/json"
	"strings"
	"testing"
)

// A header value with an escaped quote ends at the quote that closes it.
func TestMaskHeaderValueWithEscapedQuote(t *testing.T) {
	m := New([]byte("k"))
	q := diffA + `\"` + diffB
	for _, in := range []string{
		`{"x-api-key": "` + q + `"}`, `X-Api-Key: "` + q + `"`, `{"env":{"X-Api-Key":"` + q + `"}}`,
		`{"Authorization": "Bearer ` + q + `"}`, `{"args":["--header","Authorization: Bearer ` + q + `"],"command":"x"}`,
		`{"command":"curl -H \"Authorization: Bearer ` + diffA + diffB + `\" u","n":1}`,
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			got := mask(in)
			if strings.Contains(got, diffA) || strings.Contains(got, diffB) || json.Valid([]byte(in)) && !json.Valid([]byte(got)) {
				t.Errorf("%s %q\n got %q", mode, in, got)
			}
		}
	}
	// An unterminated value stays unterminated, so all of it is masked.
	in := "\"Password\":\t\"{" + diffA + " Authorization: Bearer abcd1234efgh\\\" --port=1"
	if got := m.Mask(in); strings.Contains(got, diffA) {
		t.Errorf("unterminated: %q", got)
	}
}

// An escaped key with no closing partner stays inside its JSON string.
func TestMaskEscapedKeyStaysInItsString(t *testing.T) {
	m := New([]byte("k"))
	for _, tc := range [][2]string{
		{`{"command":"grep -n '\"token\": \"' a.json | head","description":"find"}`, `","description":"find"}`},
		{`{"old_string":"\"api_key\": \"","new_string":"x"}`, `{"old_string":"\"api_key\": \"","new_string":"x"}`},
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			if got := mask(tc[0]); !strings.HasSuffix(got, tc[1]) || !json.Valid([]byte(got)) {
				t.Errorf("%s %q\n got %q", mode, tc[0], got)
			}
		}
	}
}

func TestMaskOneWordKeyNames(t *testing.T) {
	m := New([]byte("k"))
	v := diffA + diffB
	for _, in := range []string{`{"env":{"APIKEY":"` + v + `"}}`, "apikey=" + v, "ACCESSKEY: " + v, `secretkey = "` + v + `"`, "MY_APIKEY=" + v} {
		if got := m.MaskNarrow(in); strings.Contains(got, v) {
			t.Errorf("readable: %q", got)
		}
	}
}

// The quote that closes the header's own name does not open a string around the value.
func TestMaskBareHeaderValueBeforeEscapedQuote(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{`"Authorization":Bearer ` + diffA + diffB + `\",`, "\"Authorization\":\t12}" + diffA + diffB + `\"'`} {
		if got := m.Mask(in); strings.Contains(got, diffA) {
			t.Errorf("%q\n got %q", in, got)
		}
	}
}
