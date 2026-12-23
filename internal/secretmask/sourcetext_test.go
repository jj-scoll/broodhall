package secretmask

import (
	"encoding/json"
	"strings"
	"testing"
)

// A quoted value stays hidden when a shell or a programming language escapes its quotes, in plain
// text and as the text of a JSON tool call.
func TestMaskQuotedValueInShellAndSource(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		// A single quote inside a single-quoted shell word.
		`printf 'password='\''` + diffA + `'\''\n' > f`,
		`printf 'password: '\''` + diffA + ` ` + diffB + `'\''\n' > f`,
		`printf 'user: bob\napi_key='"'"'` + diffA + `'"'"'\n' > f`,
		`curl -d '{"content":"x\npassword: '\''` + diffA + `'\''","n":1}' https://h`,
		`printf 'password='\''` + diffA, // cut off
		// Escaped single quotes: $'...' in the shell, a Python repr.
		`echo $'{\'password\': \'` + diffA + `\', \'user\': \'bob\'}\r\n' > f`,
		`'{\'api_key\': \'` + diffA + `\'}'`,
		// A \x escape right before the key.
		`got "\x00password = \"` + diffA + `\"", want ""`,
		// An environment variable set or read with a default in source code.
		`os.environ["DB_PASSWORD"] = "` + diffA + `"`,
		`os.environ['DB_PASSWORD']='` + diffA + `'`,
		`t.Setenv("DB_PASSWORD", "` + diffA + `")`,
		`url = os.getenv('API_TOKEN', '` + diffA + `')`,
	} {
		wrapped, _ := json.Marshal(map[string]string{"command": in})
		twice, _ := json.Marshal(map[string]string{"input": string(wrapped)})
		for _, in := range []string{in, string(wrapped), string(twice)} {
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

// The quotes around a masked shell value stay, so the command still reads as one.
func TestMaskShellQuotesStay(t *testing.T) {
	m := New([]byte("k"))
	in := `printf 'password='\''` + diffA + `'\''\n' > f`
	want := `printf 'password='\''` + m.Tag("secret", diffA) + `'\''\n' > f`
	if got := m.MaskNarrow(in); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// Source code that names a secret without holding one stays as written.
func TestMaskLeavesSourceWithoutSecrets(t *testing.T) {
	m := New([]byte("k"))
	for _, in := range []string{
		`if os.environ["DB_PASSWORD"] == "" {`,
		`os.environ["DB_PASSWORD"] = ""`,
		`os.environ["DB_PASSWORD"] = "$DB_PASSWORD"`,
		`os.environ["USER_NAME"] = "bob"`,
		`fields = ["password", "username"]`,
		`token("KEY", "VALUE")`,
		`os.getenv("DB_PASSWORD")`,
		`os.getenv("API_TOKEN", "")`,
		`monkeypatch.setenv("BOT_SECRET_ARN", "arn:aws:sns:ca-central-1:1:bot")`,
		`monkeypatch.setenv("DAILY_TOKEN_CAP", "5000")`,
		`os.environ.get("JIRA_PROJECT_KEY", "SEC")`,
		`os.environ.get("TLS_PRIVATE_KEY", "/etc/certs/admin-key.pem")`,
		`labels["key"] = "name"`,
		`echo 'it'\''s done'`,
		`path = "C:\xampp\apache"`,
	} {
		wrapped, _ := json.Marshal(map[string]string{"command": in})
		for _, in := range []string{in, string(wrapped)} {
			if got := m.MaskNarrow(in); got != in {
				t.Errorf("\n in  %s\n got %s", in, got)
			}
		}
	}
}
