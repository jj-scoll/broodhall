package main

// .mcp.json is the one protected name that projects commit, mostly holding no secret. The
// Bash, Read and Edit guard passes it only when it parses and every value in it is on a short
// list of harmless ones; anything else counts as a credential, since a printed key cannot be
// taken back. The memory daemon still goes by the name (secretfiles.Match).

import (
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jj-scoll/broodhall/internal/secretmask"
)

const mcpConfigName = ".mcp.json"

var (
	// mcpSecretKeyRE are the key names, besides secretmask's, that hold a credential in a
	// server's env, headers or arguments (secretmask.NormKey form).
	mcpSecretKeyRE = regexp.MustCompile(`(?:^|_)(?:AUTHORIZATION|COOKIE|PAT|BOT|SESSION|BEARER|PWD|PW)(?:_|$)|(?:APIKEY|ACCESSKEY|SECRETKEY|APPKEY)(?:_|$)`)
	// mcpArgFlagRE is an argument that carries or announces a credential.
	mcpArgFlagRE = regexp.MustCompile(`(?i)^--?[a-z0-9-]*(?:token|key|secret|password|passwd|pass|pwd|auth|cookie|pat)(?:=(.*))?$`)
	mcpHeaderRE  = regexp.MustCompile(`(?i)^(?:authorization|cookie|x-api-key|[a-z-]*token)\s*[:=]\s*(.*)$`)
	// mcpRefRE is a value that only names where the credential comes from.
	mcpRefRE    = regexp.MustCompile(`^(?:\$\{[A-Za-z_]\w*(?::-)?\}|\$[A-Za-z_]\w*)$`)
	mcpVarRE    = regexp.MustCompile(`\$\{[A-Za-z_]\w*(?::-)?\}|\$[A-Za-z_]\w*`)
	mcpSchemeRE = regexp.MustCompile(`(?i)^(?:bearer|basic|token)\s+`)
	// mcpSepRE parts a command, path, package or host name into its words.
	mcpSepRE = regexp.MustCompile(`[\s/\\\-_.:@,;|&()'"\[\]<>*?#%!~]+`)
)

// holdsCredential reports whether the file at p may have a credential written out in it. A
// file that is not there holds none; one that cannot be read or parsed counts.
func holdsCredential(p string) bool {
	fi, err := os.Stat(p)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return true
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	var v any
	return len(scanSecrets(string(b))) > 0 || json.Unmarshal(b, &v) != nil || !harmlessConfig("", v)
}

func literalCredential(v string) bool {
	v = mcpSchemeRE.ReplaceAllString(strings.TrimSpace(v), "")
	return secretmask.Maskable(v) && !mcpRefRE.MatchString(v)
}

func credentialKey(key string) bool {
	k := secretmask.NormKey(strings.TrimLeft(key, "-"))
	return secretmask.IsSecretKey(k) || mcpSecretKeyRE.MatchString(k)
}

// harmlessConfig walks a parsed config: under a secret key name only a reference passes, and
// every other string must be harmless text.
func harmlessConfig(key string, v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if !harmlessConfig(k, e) {
				return false
			}
		}
	case []any:
		var args []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				args = append(args, s)
			} else if !harmlessConfig(key, e) {
				return false
			}
		}
		return harmlessArgs(args)
	case string:
		return !(credentialKey(key) && literalCredential(v)) && harmlessText(v)
	}
	return true
}

func harmlessArgs(args []string) bool {
	flagged := false
	for _, a := range args {
		if flagged && literalCredential(a) {
			return false
		}
		flagged = false
		if m := mcpArgFlagRE.FindStringSubmatch(a); m != nil {
			if !strings.Contains(a, "=") {
				flagged = true
			} else if literalCredential(m[1]) {
				return false
			}
		}
		if !harmlessText(a) {
			return false
		}
	}
	return true
}

// harmlessText reports whether s is a reference, or a plain command, flag, path, package
// name or URL without query or password, or several of these.
func harmlessText(s string) bool {
	s = strings.TrimSpace(s)
	if m := mcpHeaderRE.FindStringSubmatch(s); m != nil && literalCredential(m[1]) {
		return false
	}
	// "==" pins a package version and names no value.
	f := strings.Fields(strings.ReplaceAll(mcpVarRE.ReplaceAllString(s, ""), "==", " "))
	switch {
	case len(f) == 0:
		return true
	case len(f) > 1:
		return harmlessArgs(f)
	}
	w := f[0]
	if strings.Contains(w, "://") {
		u, err := url.Parse(w)
		if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return false
		}
		if pw, _ := u.User.Password(); pw != "" {
			return false
		}
		return plainWords(u.Scheme + " " + u.User.Username() + " " + u.Host + " " + u.Path + " " + u.Opaque)
	}
	if name, val, ok := strings.Cut(w, "="); ok {
		return !(credentialKey(name) && literalCredential(val)) && harmlessText(name) && harmlessText(val)
	}
	return plainWords(w)
}

// plainWords reports whether no part of s looks generated: a part with letters and digits is
// short, and one of letters alone is no longer than a long word.
func plainWords(s string) bool {
	return !slices.ContainsFunc(mcpSepRE.Split(s, -1), func(w string) bool {
		letters, digits := false, false
		for _, r := range w {
			switch {
			case unicode.IsLetter(r):
				letters = true
			case unicode.IsDigit(r):
				digits = true
			default:
				return true
			}
		}
		return letters && digits && len(w) >= 12 || letters && len(w) > 24
	})
}
