package secretmask

import (
	"encoding/json"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
)

const diffA, diffB = "Kx9aaQ4Zw", "7tRmP2vLd" // synthetic halves of a planted secret

// leaked is the first 6-character piece of the planted secret that old hid and got shows.
func leaked(old, got string) string {
	for _, half := range []string{diffA, diffB} {
		for i := 0; i+6 <= len(half); i++ {
			if p := half[i : i+6]; strings.Contains(got, p) && !strings.Contains(old, p) {
				return p
			}
		}
	}
	return ""
}

func checkAgainstOld(t *testing.T, m Masker, in string, failures *int) {
	t.Helper()
	for _, narrow := range []bool{false, true} {
		got := m.mask(in, narrow)
		// The added rules may only add to what the older steps hide without them.
		for name, old := range map[string]string{"old": m.oldMask(in, narrow), "alone": m.stepsAlone(in, narrow)} {
			if p := leaked(old, got); p != "" {
				if *failures++; *failures <= 25 {
					t.Errorf("narrow=%v %q\n %s %q\n new %q", narrow, in, name, old, got)
				}
			}
		}
	}
}

// stepsAlone is the shape masking and the key walk with none of the added rules.
func (x Masker) stepsAlone(s string, narrow bool) string {
	lines := strings.Split(x.MaskShapes(s), "\n")
	for i, l := range lines {
		if narrow && goTestLineRE.MatchString(l) {
			continue
		}
		lines[i] = x.walkKeyValues(l, narrow)
	}
	return strings.Join(lines, "\n")
}

func TestNothingTheOldRulesHidIsReadable(t *testing.T) {
	m := New([]byte("k"))
	failures := 0
	s := diffA + diffB
	for _, in := range []string{
		`mysql --password=\"` + s + `\"`, `{"command":"mysql --password=\"` + s + `\" db"}`,
		`--token=$'` + s + `'`, `--password="` + s, "--password='" + diffA + "\n" + diffB + "'",
		"--password=" + diffA + "&" + diffB, "--password=" + diffA + `'` + diffB, "--password=" + diffA + `"` + diffB,
		"--password=" + diffA + " " + diffB, "?password=" + diffA + "&" + diffB,
		`"password": ` + diffA + `,` + diffB, `"password": "` + diffA + `,` + diffB,
		`"password": ` + diffA + `}` + diffB, `"password": "` + diffA + `]` + diffB,
		"--secret-version=" + s, "--api-key-version=" + s, "-password-limit=" + s,
		`"--password=` + diffA + `"` + diffB, `echo "--password="` + s,
		`{"password":true,` + s, `"password": 12,` + s,
	} {
		checkAgainstOld(t, m, in, &failures)
	}
	keys := []string{"password=", "--password=", "--token=", `"password": `, `"password":`, "?password=", "&token=",
		"--api-key=", `"--api-key=`, "--secret-version=", "-password-limit=", "api_key: ", "DB_PASSWORD=", "--apikey=",
		"Authorization: Bearer ", `"api_key": `, "Cookie: session=", "--token ", `\"password\": \"`}
	opens := []string{"", "", `"`, "'", `\"`, "$'", "[", "{", "12,", "true,", "12}", "[secret:abc123]"}
	seps := []string{"", "&", `"`, "'", " ", ",", "}", "]", `\"`, `\`, "\n", ";", "%", "#", `",`, `" `, `"}`, `\n`, "=", ":"}
	closes := []string{"", "", `"`, "'", `\"`}
	tails := []string{"", " db", `"}`, `","x":1}`, "&r=1", `, "y": 2}`, `"]`, `",`, "}", " --port=1"}
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(l []string) string { return l[r.IntN(len(l))] }
	for i := 0; i < 6000; i++ {
		body := pick(keys) + pick(opens) + diffA + pick(seps) + diffB + pick(closes)
		tail := pick(tails)
		in := body + tail
		switch r.IntN(6) {
		case 0:
			b, _ := json.Marshal(map[string]any{"command": in, "n": 1})
			in = string(b)
		case 1:
			b, _ := json.MarshalIndent(map[string]any{"args": []string{body, "--quiet"}}, "", "  ")
			in = string(b)
		case 2:
			in = `{"command":"` + body + `"` + tail
		case 3:
			in = "{" + body + tail
		case 4:
			b, _ := json.Marshal(in)
			in = `{"content":` + string(b) + `}`
		}
		checkAgainstOld(t, m, in, &failures)
	}
	// Header values holding escaped quotes, tabs after the separator, and a header inside
	// another key's value.
	heads := []string{`"x-api-key":`, "X-Api-Key:", `"Authorization":`, "Authorization:", `"Password":`, "password=", "Cookie:"}
	gaps := []string{"", " ", "\t", " \t"}
	inners := []string{"", "Bearer ", "{", "{A Authorization: Bearer abcd1234efgh", "X-Api-Key: ", "[1 Authorization: Basic "}
	mids := []string{"", `\"`, `\\\"`, `\`, `"`, `\" `, " ", `\",`}
	for i := 0; i < 6000; i++ {
		in := pick(heads) + pick(gaps) + pick(opens) + pick(inners) + diffA + pick(mids) + diffB + pick(mids) + pick(closes) + pick(tails)
		if r.IntN(3) == 0 {
			in = "{" + in
		}
		checkAgainstOld(t, m, in, &failures)
	}
	// name="value" after a header, and headers that run into each other.
	names := []string{"token=", "api_key=", "api_key2=", "auth.token=", "password=", "oauth_token=", "id="}
	values := []string{`"`, `'`, `\"`, `"`, ` "`, `=$'`, ""}
	for i := 0; i < 6000; i++ {
		in := pick(heads) + pick(gaps) + pick(opens) + pick([]string{"", "Token ", "Bearer ", "OAuth "}) +
			pick(names) + pick(values) + diffA + diffB + pick(values) + pick(closes) + pick(tails)
		checkAgainstOld(t, m, in, &failures)
	}
	parts := append(append([]string{"Bearer ", "Token ", "|", "?", "\n", `\n`, `\r\n`, `\\t`, `\u0026`, diffA, diffB}, heads...), append(names, values...)...)
	for i := 0; i < 20000; i++ {
		in := ""
		for n := 3 + r.IntN(9); n > 0; n-- {
			in += pick(parts)
		}
		checkAgainstOld(t, m, in, &failures)
	}
	// A quoted header value, then another key behind an escaped or real line break.
	for _, head := range heads {
		for _, q := range []string{`"`, `\\"`, "'", ""} {
			for _, gap := range []string{" ", "\n", "\\n", "\\n  ", "; ", "# ", "("} {
				for _, key := range []string{"password: ", "api_key=", "token = ", `"secret": "`} {
					in := head + " " + q + diffA + q + gap + key + diffB
					checkAgainstOld(t, m, in, &failures)
					checkAgainstOld(t, m, `{"new_string":`+strconv.Quote(in)+`}`, &failures)
				}
			}
		}
	}
	if failures > 0 {
		t.Errorf("%d inputs show what the old rules hid", failures)
	}
}

func TestMaskVersionAndLimitFlagsOnlyExemptNumbers(t *testing.T) {
	m := New([]byte("k"))
	for _, s := range []string{
		"--api-version=2", "--secret-version=v3.1.4", "--token-limit=4000 --port=1", `{"args":["--api-version=2"],"command":"x"}`,
		`"args": ["--password-limit=8", "--quiet"]`,
	} {
		if got := m.Mask(s); got != s {
			t.Errorf("Mask changed %q to %q", s, got)
		}
	}
}

func TestMaskEscapedJSON(t *testing.T) {
	m := New([]byte("k"))
	v := diffA + diffB
	for name, tc := range map[string]struct{ in, secret, keep string }{
		"api key header":  {`{"content":"{\"X-Api-Key\": \"` + v + `\", \"a\": 1}"}`, v, `\", \"a\": 1}"}`},
		"bearer":          {`{"content":"{\"Authorization\": \"Bearer ` + v + `\"}"}`, v, `\"Bearer [`},
		"env entry":       {`{\"env\":{\"API_TOKEN\":\"` + v + `\"}}`, v, `\"}}`},
		"twice escaped":   {`{\\\"password\\\":\\\"` + diffA + `\\\\\\\"` + diffB + `\\\"}`, diffB, `\\\"}`},
		"flag, two items": {`{\"args\":[\"--token\", \"` + v + `\"]}`, v, `\"]}`},
		"unterminated":    {`{\"password\": \"` + v, v, `\"password\": \"[`},
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			got := mask(tc.in)
			if strings.Contains(got, tc.secret) || !strings.Contains(got, tc.keep) {
				t.Errorf("%s, %s: %q (want the value gone and %q kept)", name, mode, got, tc.keep)
			}
			if again := mask(got); again != got {
				t.Errorf("%s, %s: second pass changed %q to %q", name, mode, got, again)
			}
		}
	}
	for _, s := range []string{"grep '\\\"token\\\": \\\"\nthe next line", `{\"key\": \"\"}`, `{\"sort\": \"name\"}`, `{\"Authorization\": \"Bearer ${TOKEN}\"}`, `run \"--verbose\", \"` + v + `\"`} {
		if got := m.MaskNarrow(s); got != s {
			t.Errorf("changed %q to %q", s, got)
		}
	}
}

func TestMaskNameKeepsOrdinaryNames(t *testing.T) {
	m := New([]byte("k"))
	for _, s := range []string{"fix-auth:login", "api:v2", "primary_key", "sort_key", "secret_santa", "key=prod", "sort_key=name", "auth: follow-ups"} {
		if got := m.MaskName(s); got != s {
			t.Errorf("MaskName(%q) = %q", s, got)
		}
	}
	for _, s := range []string{"PASSWORD=" + diffA, "deploy token=" + diffA + diffB} {
		got := m.MaskName(s)
		if strings.Contains(got, diffA) || m.MaskName(got) != got {
			t.Errorf("MaskName(%q) = %q", s, got)
		}
	}
}
