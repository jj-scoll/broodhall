package secretmask

import (
	"encoding/json"
	"strings"
	"testing"
)

// layers is s as typed, as the argument of a JSON tool call, and as that call inside another,
// with < > & as they are, the way Claude Code writes JSON.
func layers(s string) []string {
	wrap := func(key, s string) string {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]string{key: s})
		return strings.TrimSuffix(b.String(), "\n")
	}
	once := wrap("command", s)
	return []string{s, once, wrap("input", once)}
}

// Releases before 1.12.16 took a quote written for a shell for the whole value: they stored a tag of
// it and left the secret behind it readable. Masking such text again hides the secret.
func TestRestoreQuotesThenMask(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		`printf 'password='\''` + diffA + `'\''\n' > f`,
		`printf 'password='\''` + diffA + ` ` + diffB + `'\''\n' > f`,
		`printf 'user: bob\napi_key='"'"'` + diffA + `'"'"'\n' > f`,
		`curl -d '{"content":"x\npassword: '\''` + diffA + `'\''","n":1}' https://h`,
	} {
		for _, in := range layers(in) {
			stored := m.oldMask(in, true)
			if !strings.Contains(stored, diffA) {
				t.Fatalf("not a damaged text:\n in     %s\n stored %s", in, stored)
			}
			got := m.MaskNarrow(m.RestoreQuotes(stored))
			if strings.Contains(got, diffA) || strings.Contains(got, diffB) {
				t.Errorf("readable\n stored %s\n got    %s", stored, got)
			}
			if want := m.MaskNarrow(in); got != want {
				t.Errorf("differs from masking the original\n got  %s\n want %s", got, want)
			}
			if again := m.MaskNarrow(m.RestoreQuotes(got)); again != got {
				t.Errorf("a second pass changes the text\n once  %s\n twice %s", got, again)
			}
		}
	}
}

// Only the tag of a quote or a backslash is undone.
func TestRestoreQuotesLeavesOtherTags(t *testing.T) {
	m := New([]byte("k"))
	in := `password=` + m.Tag("secret", diffA) + ` key=` + m.Tag("secret", "x") + ` u=` + m.Tag("url-password", `\`)
	if got := m.RestoreQuotes(in); got != in {
		t.Errorf("\n got %s\nwant %s", got, in)
	}
}

// In a shell, text glued to a closing quote belongs to the same word, so to the same value.
func TestMaskTextGluedToAQuotedValue(t *testing.T) {
	m := New([]byte("k"))
	tag := m.Tag("secret", diffA)
	for _, in := range []string{
		`password='` + diffA + `'` + diffB,
		`export DB_PASSWORD="` + diffA + `"` + diffB + ` && run`,
		`password='` + tag + `'` + diffB, // as an earlier release stored it
		`password='` + diffA + `'\''` + diffB + `'`,
	} {
		for _, in := range layers(in) {
			for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
				got := mask(in)
				if strings.Contains(got, diffA) || strings.Contains(got, diffB) {
					t.Errorf("%s: readable\n in  %s\n got %s", mode, in, got)
				}
				if again := mask(got); again != got {
					t.Errorf("%s: a second pass changes the text\n once  %s\n twice %s", mode, got, again)
				}
				if json.Valid([]byte(in)) && !json.Valid([]byte(got)) {
					t.Errorf("%s: no longer JSON\n in  %s\n got %s", mode, in, got)
				}
			}
		}
	}
}

// What follows a quoted value without being glued to it stays as written.
func TestMaskLeavesWhatFollowsAQuotedValue(t *testing.T) {
	m := New([]byte("k"))
	tag := m.Tag("secret", diffA)
	for _, in := range []string{
		`connect(password='` + tag + `').strip()`,
		`connect(password='` + tag + `', user='bob')`,
		`sh -c "password='` + tag + `'" && echo "hello there"`,
		`{"password":"` + tag + `","user":"bob"}`,
		`password='` + tag + `'; echo done`,
		`password='` + tag + `'&user=bob`,
		`password='` + tag + `' user=bob`,
	} {
		for _, in := range layers(in) {
			if got := m.MaskNarrow(in); got != in {
				t.Errorf("\n in  %s\n got %s", in, got)
			}
		}
	}
}
