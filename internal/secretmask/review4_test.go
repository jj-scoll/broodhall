package secretmask

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func maskNoPanic(t *testing.T, m Masker, in string) (full, narrow string, ok bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("panic on %q: %v", in, r)
			ok = false
		}
	}()
	return m.Mask(in), m.MaskNarrow(in), true
}

// A header value that runs past the next header's start must not slice backwards.
func TestMaskOverlappingHeaders(t *testing.T) {
	m := New([]byte("k"))
	for in, secrets := range map[string][]string{
		`X-Api-Key: "Kq7Lm2Zx9\" Authorization: Bearer Wd4Rt8Hn3"`:   {"Kq7Lm2Zx9", "Wd4Rt8Hn3"},
		`{"pattern":"Authorization: \"?Bearer|x-api-key: test1234"}`: {"test1234"},
	} {
		full, narrow, ok := maskNoPanic(t, m, in)
		for _, s := range secrets {
			if ok && (strings.Contains(full, s) || strings.Contains(narrow, s)) {
				t.Errorf("%q\n full %q\n narrow %q", in, full, narrow)
			}
		}
	}
	r := rand.New(rand.NewPCG(4, 1))
	parts := []string{"X-Api-Key:", "Authorization:", `"x-api-key": `, " ", `"`, `\"`, `\\"`, `\`, "'", "Bearer ", "Token ",
		"token=", diffA, diffB, "|", "?", "}", "{", ",", "\n", "Cookie: a=", "--api-key ", `\"password\": \"`}
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := 3 + r.IntN(10); n > 0; n-- {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		if _, _, ok := maskNoPanic(t, m, b.String()); !ok {
			return
		}
	}
}

// name="value" after a header is a key and its value, not a credential called name=.
func TestMaskHeaderParameterKeepsItsKey(t *testing.T) {
	m := New([]byte("k"))
	v := diffA + diffB
	for _, in := range []string{
		`curl -H "Authorization: Token token="` + v + `"" https://h/x`,
		`curl -H "Authorization: Token api_key="` + v + `"" https://h/x`,
		`Authorization: Token api_key2="` + v + `"`,
		`Authorization: Token auth.token='` + v + `'`,
		`Authorization: api_key2="` + v + `"`,
		`{"command":"curl -H 'Authorization: Token api_key2=\"` + v + `\"' u"}`,
		`Authorization: Token api_key2= "` + v + `"`,
		`X-Api-Key: api_key2="` + v + `"`,
	} {
		full, narrow, ok := maskNoPanic(t, m, in)
		if ok && (strings.Contains(full, v) || strings.Contains(narrow, v)) {
			t.Errorf("%q\n full %q\n narrow %q", in, full, narrow)
		}
	}
	// Padded base64 before a closing quote is still a credential.
	for _, in := range []string{`{"Authorization": "Basic dXNlcjpwYXNzMTIzNA="}`, `-H 'Authorization: Bearer abc123Key=' u`} {
		if got := m.Mask(in); strings.Contains(got, "dXNlcjpwYXNz") || strings.Contains(got, "abc123Key=") {
			t.Errorf("%q\n got %q", in, got)
		}
	}
}

// The credential before a secret name= is still the header rule's to mask.
func TestMaskCredentialBeforeAParameter(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		"https://h/x?authorization=" + diffA + diffB + "&api_key=abc123def",
		"Authorization: " + diffA + diffB + "|password=x",
		"Authorization=Bearer " + diffA + diffB + `&token="abc123def"`,
	} {
		full, narrow, ok := maskNoPanic(t, m, in)
		if ok && (strings.Contains(full, diffA) || strings.Contains(narrow, diffA)) {
			t.Errorf("%q\n full %q\n narrow %q", in, full, narrow)
		}
	}
}
