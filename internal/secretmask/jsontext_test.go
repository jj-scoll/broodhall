package secretmask

import (
	"encoding/json"
	"strings"
	"testing"
)

// inJSON is text as a string in an object, as an encoder that escapes &, < and > writes it, or
// one that does not.
func inJSON(t *testing.T, text string, html bool) string {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(html)
	if err := enc.Encode(map[string]string{"content": text, "file_path": "/work/app/x"}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(b.String())
}

// What is hidden in plain text is hidden in the same text held in JSON, up to JSON inside JSON
// inside JSON, and the JSON stays valid.
func TestMaskTextInJSON(t *testing.T) {
	m := New([]byte("k"))
	v := diffA + diffB
	bodies := []string{
		"password: " + v,
		`password: "` + v + `"`,
		`password = "two ` + v + `"`,
		"password: 'two " + v + "'",
		`"password" = "` + v + `"`,
		"secret=" + v,
		"token:\t" + v,
		"password=ab12&" + v,
		"password=<" + v + ">",
		`password: CORP\bob` + v,
		`C:\new\token=` + v,
		`{"password": 48151623}`,
		`{"token": "` + v + `"}`,
		`{"tokens": ["a"], "password": "` + v + `"}`,
		"Authorization: Bearer " + v,
		"Authorization: Bearer " + v + "\nHost: h",
		"Authorization: Bearer " + v + "\r\nHost: h",
		"Authorization: Basic " + v + "==\nAccept: */*",
		`Authorization: "Bearer ` + v + `"`,
		"X-Api-Key: " + v + "\nHost: h",
		"Cookie: session=" + v + "\nHost: h",
		`Cookie: "session=` + v + `"`,
		"--token " + v + "\n--quiet",
		"curl https://h -u bob:" + v,
		`"--token", "` + v + `"`,
		"GH_PAT=" + v,
		`GH_PAT="` + v + `"`,
		"https://user:" + v + "@h/x",
		"ghp_" + strings.Repeat(v, 2),
		"AKIAQ4ZWKX9A7TRMP2VL",
		`"SecretAccessKey": "` + strings.Repeat(v+"/+", 2) + `"`,
	}
	leads := []string{"", "user: bob\n", "user: bob\r\n", "user: bob\n\t", "bob\t", "GET / HTTP/1.1\n\n", `path: C:\new` + "\n"}
	readable := func(s string) bool {
		for _, part := range []string{diffA, diffB, "Q4ZWKX9A7", "48151623"} {
			if strings.Contains(s, part) {
				return true
			}
		}
		return false
	}
	for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
		for _, body := range bodies {
			for _, lead := range leads {
				for _, plain := range []string{lead + body + "\nnext: line\n", lead + body} {
					if got := mask(plain); readable(got) {
						t.Errorf("%s plain: %q gives %q", mode, plain, got)
					}
					for _, html := range []bool{true, false} {
						in := plain
						for depth := 1; depth <= 3; depth++ {
							in = inJSON(t, in, html)
							got := mask(in)
							if readable(got) || !json.Valid([]byte(got)) {
								t.Errorf("%s depth %d:\n in  %s\n got %s", mode, depth, in, got)
							}
							if again := mask(got); readable(again) || !json.Valid([]byte(again)) {
								t.Errorf("%s depth %d, second pass: %s", mode, depth, again)
							}
						}
					}
				}
			}
		}
	}
}

// A value under a secret key keeps its JSON whole whatever escapes it holds.
func TestMaskEscapesInValue(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		`{"password":"` + diffA + `\n","n":1}`, `{"key":"` + diffA + ` one\nline two"}`, `{"key":"C:\\new\\` + diffA + `","n":1}`,
		`{"token":"\n","n":1}`, `{"token":"\u0022","n":1}`, `{"a":"password=\n","n":1}`, `{"a":"token: \"","n":1}`, `{"a":"Cookie: \t","n":1}`,
		`{"private_key":"-----BEGIN PRIVATE KEY-----\n` + diffA + diffB + `\n-----END PRIVATE KEY-----\n","n":1}`,
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			got := mask(in)
			if strings.Contains(got, diffA) || !json.Valid([]byte(got)) || !json.Valid([]byte(mask(got))) {
				t.Errorf("%s(%s) = %s", mode, in, got)
			}
		}
	}
}
