package secretmask

import (
	"encoding/json"
	"strings"
	"testing"
)

// A key after a header value keeps its own value hidden.
func TestMaskKeyAfterHeaderValue(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		"{\"new_string\":\"x-api-key: \\\"" + diffA + "\\\"\\n  password: " + diffB + "\\n\"}",
		"x-api-key: \"" + diffA + "\"\n  password: " + diffB + "\n",
		"x-api-key: \\\"" + diffA + "\\\" password: " + diffB,
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			got := mask(in)
			if strings.Contains(got, diffA) || strings.Contains(got, diffB) || mask(got) != got ||
				json.Valid([]byte(in)) && !json.Valid([]byte(got)) {
				t.Errorf("%s %q\n got %q", mode, in, got)
			}
		}
	}
}

// Masking stored text again leaves a key name and its tag as they are.
func TestMaskAgainKeepsNamedTag(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		"Authorization: Bearer auth.token=\\\"" + diffA + diffB + "\\\" --port=1",
		"Authorization: Bearer auth.token=\"" + diffA + diffB + "\" --port=1",
		"X-Api-Key: oauth_token=" + diffA,
	} {
		once := m.MaskNarrow(in)
		if twice := m.MaskNarrow(once); twice != once {
			t.Errorf("%q\n once  %q\n twice %q", in, once, twice)
		}
	}
}

// A value glued in front of a token is not a key name: it is hidden with the token.
func TestMaskCredentialGluedToAToken(t *testing.T) {
	m := New([]byte("k"))
	token := "ghp_" + strings.Repeat("a1B2c3D4", 5)[:36]
	for _, sep := range []string{":", "=", "&x="} {
		in := "Authorization: Bearer " + diffA + sep + token
		if got := m.MaskNarrow(in); strings.Contains(got, diffA) || strings.Contains(got, token) {
			t.Errorf("%q\n got %q", in, got)
		}
	}
}
