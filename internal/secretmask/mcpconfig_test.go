package secretmask

import (
	"strings"
	"testing"
)

// An MCP server entry (.mcp.json, ~/.claude.json) holds credentials in headers and args.
// Values are split so scanners pass this file.
func TestMaskMCPConfigCredentials(t *testing.T) {
	m := New([]byte("k"))
	v := "qZ7mN2pL" + "9xR4tW8vK1bD"
	for name, tc := range map[string]struct{ in, keep string }{
		"authorization bearer":  {`"headers": {"Authorization": "Bearer ` + v + `"}`, `"Authorization": "Bearer [`},
		"authorization bare":    {`"headers": {"Authorization": "` + v + `"}`, `"Authorization": "[`},
		"authorization header":  {"Authorization: Bearer " + v, "Authorization: Bearer ["},
		"header in an arg":      {`"args": ["--header", "Authorization: Bearer ` + v + `", "--quiet"]`, `", "--quiet"]`},
		"proxy authorization":   {`"Proxy-Authorization": "Basic ` + v + `"`, "Basic ["},
		"x-api-key":             {`"headers": {"X-Api-Key": "` + v + `"}`, `"X-Api-Key": "[`},
		"x-apikey":              {`"X-Apikey": "` + v + `"`, `"X-Apikey": "[`},
		"flag with equals":      {`"command": "npx", "args": ["-y", "server", "--api-key=` + v + `", "--port=8080"]`, `"--port=8080"]`},
		"flag, two elements":    {`"args": ["--api-key", "` + v + `", "--verbose"]`, `["--api-key", "[`},
		"token flag":            {`"args": ["--auth-token", "` + v + `"]`, `"--auth-token", "[`},
		"apikey flag":           {`"args": ["--apikey=` + v + `"]`, `"--apikey=[`},
		"two elements, wrapped": {"\"args\": [\n  \"--client-secret\",\n  \"" + v + "\"\n]", "\"--client-secret\",\n  \"["},
	} {
		for mode, got := range map[string]string{"Mask": m.Mask(tc.in), "MaskNarrow": m.MaskNarrow(tc.in)} {
			if strings.Contains(got, v) || !strings.Contains(got, tc.keep) {
				t.Errorf("%s, %s: %q (want the value gone and %q kept)", name, mode, got, tc.keep)
			}
			again := m.Mask(got)
			if mode == "MaskNarrow" {
				again = m.MaskNarrow(got)
			}
			if again != got {
				t.Errorf("%s, %s: second pass changed %q to %q", name, mode, got, again)
			}
		}
	}
}

func TestMaskMCPConfigKeepsTheRest(t *testing.T) {
	m := New([]byte("k"))
	for _, s := range []string{
		`"command": "/usr/local/bin/my-server", "args": ["--port", "8080", "--api-version=2"]`,
		`"args": ["--token-limit", "4000", "--sort-key", "name", "--auth", "oauth2"]`,
		`"args": ["--api-key", "--verbose"]`,
		`"args": ["--api-key", "${API_KEY}", "--private-key", "/home/u/.keys/server.pem"]`,
		`"headers": {"Authorization": "Bearer ${MCP_TOKEN}", "Accept": "application/json"}`,
		`"headers": {"Authorization": "Bearer <your-token>"}`,
		"tool --api-version=2 --token-limit 4000",
		"## Authorization\n\nAuthorization: required for every endpoint.",
		"Authorization: Bearer tokens are described below.",
		"See the Authorization section for details.",
	} {
		for mode, got := range map[string]string{"Mask": m.Mask(s), "MaskNarrow": m.MaskNarrow(s)} {
			if got != s {
				t.Errorf("%s changed %q to %q", mode, s, got)
			}
		}
	}
}
