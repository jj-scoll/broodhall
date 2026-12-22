// Package secretmask is the one secret masker, shared by guardrails (command output) and
// memory (everything it captures). Masked values become [class:tag], where tag is a keyed
// hash of the value, so equal values keep equal tags.
//
// Mask: every Spans hit becomes [pattern-slug:tag], and values under secret-looking key names
// (password, api_token, clientSecret, ...) in toml, ini, env, yaml and json become
// [secret:tag], also after a grep or cat -n prefix. Not caught: values on the lines after a
// YAML block scalar (key: |) or inside a multi-line JSON array, and a value printed without
// its key (grep -o, jq -r .password), which is why guardrails' pre-tool-use only masks
// readers that print whole lines.
package secretmask

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Masker masks secrets with one tag key.
type Masker struct{ key []byte }

// New is a Masker whose tags are keyed by key.
func New(key []byte) Masker { return Masker{key: key} }

// Tag is [category:6 hex of sha256(hex(key) US category US value)], US = \x1f. A keyed hash
// DuckDB's sha256() can compute too, so copies made by a separate masking tool carry the same tags.
func (x Masker) Tag(category, value string) string {
	sum := sha256.Sum256([]byte(hex.EncodeToString(x.key) + "\x1f" + category + "\x1f" + value))
	return "[" + category + ":" + hex.EncodeToString(sum[:3]) + "]"
}

// Mask masks every secret shape and every value under a secret-looking key; an unquoted
// value is masked to the end of its line.
func (x Masker) Mask(s string) string { return x.mask(s, false) }

// MaskNarrow is Mask with an unquoted value cut to its first word (see narrowToken), for
// stored prose and tool output (memory).
func (x Masker) MaskNarrow(s string) string { return x.mask(s, true) }

var (
	secretKeyRE = regexp.MustCompile(`(?:^|_)(?:TOKENS?|KEYS?|SECRETS?|PASSWORDS?|PASSWD|PASS|CREDENTIALS?|AUTH|API)(?:_|$)`)
	// keyCandRE is a key and its separator (password =, "apiKey":, DB_PASSWORD=). The key may
	// not follow "[", so the slug of a tag is never taken for a key.
	keyCandRE = regexp.MustCompile(`(?:^|[^\[A-Za-z0-9_.-])([A-Za-z0-9_.-]+)["']?[ \t]*[=:][ \t]*`)
	onlyTagRE = regexp.MustCompile(`^\[[a-z0-9-]+:[0-9a-f]{6}\]$`)
	// leadingTagRE is a value that was masked already.
	leadingTagRE = regexp.MustCompile(`^\[[a-z0-9-]+:[0-9a-f]{6}\]`)
	// urlCredRE is scheme://user:PASS@ and scheme://:PASS@ (group 2 is the password). The
	// user and password stop at "/" and "@", so a port (host:8080/x) or a path (/a:b@c) is no
	// credential, and a URL with no password never matches.
	urlCredRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s:/@]*:)([^\s/@]+)@`)
	camelRE   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

func (x Masker) mask(s string, narrow bool) string {
	lines := strings.Split(x.maskArgFlags(x.maskHeaders(x.MaskShapes(s))), "\n")
	for i, l := range lines {
		if narrow && goTestLineRE.MatchString(l) {
			continue
		}
		lines[i] = x.walkKeyValues(l, narrow)
	}
	return strings.Join(lines, "\n")
}

// MaskPair masks a value that was given apart from its key, as in a JSON field. Under a
// secret-looking key the whole value becomes one tag when the key names a password or secret,
// or the value is under three words; longer text under the other words (auth, api, key,
// token) is prose and is masked like any text.
func (x Masker) MaskPair(key, value string) string {
	masked := x.MaskNarrow(value)
	if !isSecretKey(key) || !maskable(masked) {
		return masked
	}
	if _, keep := narrowToken(key, value); keep && numericRE.MatchString(value) {
		return value
	}
	if strongKeyRE.MatchString(normKey(key)) || len(strings.Fields(value)) < 3 {
		return x.Tag("secret", value)
	}
	return masked
}

// MaskName masks a name, such as a JSON key: secret shapes and URL passwords, and key=value
// pairs only in a name without spaces, so that "auth: follow-ups" stays as written.
func (x Masker) MaskName(s string) string {
	s = x.MaskShapes(s)
	if !strings.ContainsAny(s, " \t\r\n") {
		s = x.MaskNarrow(s)
	}
	return s
}

var (
	// strongKeyRE is a secret word whose value is never prose.
	strongKeyRE = regexp.MustCompile(`(?:^|_)(?:SECRETS?|PASSWORDS?|PASSWD|CREDENTIALS?)(?:_|$)`)
	numericRE   = regexp.MustCompile(`^[0-9][0-9_.,]*$`)
	// secretWordRE is one "_"-separated segment of a normalized key that is a secret word
	// other than the plural count words TOKENS and KEYS.
	secretWordRE = regexp.MustCompile(`^(?:TOKEN|KEY|SECRETS?|PASSWORDS?|PASSWD|PASS|CREDENTIALS?|AUTH|API)$`)
	// goTestLineRE is a Go test result line (--- PASS: TestX (0.01s)); MaskNarrow skips key-value
	// masking on it, shapes still apply.
	goTestLineRE = regexp.MustCompile(`^\s*--- (?:PASS|FAIL|SKIP): (?:Test|Benchmark|Example|Fuzz)\S* \([0-9.]+s\)\s*$`)
)

// narrowToken is the unquoted value of narrow mode: the first whitespace-delimited token of
// rest, minus one trailing "," or ";" so the mask never swallows a separator. keep reports a
// purely numeric token under a count word (input_tokens: 1994, KEYS: 12), which holds no
// secret; a numeric value under any other secret word is masked (password=12345678).
func narrowToken(key, rest string) (tok string, keep bool) {
	if i := strings.IndexAny(rest, " \t\r"); i >= 0 {
		tok = rest[:i]
	} else {
		tok = rest
	}
	tok = strings.TrimSuffix(strings.TrimSuffix(tok, ","), ";")
	if !numericRE.MatchString(tok) {
		return tok, false
	}
	for _, seg := range strings.Split(normKey(key), "_") {
		if secretWordRE.MatchString(seg) {
			return tok, false
		}
	}
	return tok, true
}

// MaskShapes replaces every Spans hit, merging overlapping spans, and URL passwords. It does
// not look at key names.
func (x Masker) MaskShapes(s string) string {
	spans := Spans(s)
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].Start != spans[j].Start {
			return spans[i].Start < spans[j].Start
		}
		return spans[i].End > spans[j].End
	})
	var b strings.Builder
	at := 0
	for i := 0; i < len(spans); {
		sp, end := spans[i], spans[i].End
		for i++; i < len(spans) && spans[i].Start < end; i++ {
			end = max(end, spans[i].End)
		}
		b.WriteString(s[at:sp.Start])
		b.WriteString(x.Tag(strings.ToLower(strings.ReplaceAll(sp.Pattern, " ", "-")), s[sp.Start:end]))
		at = end
	}
	return x.maskURLPasswords(b.String() + s[at:])
}

// maskURLPasswords masks the password of scheme://user:pass@host, keeping scheme, user and
// host readable. A password that is already a tag stays as it is.
func (x Masker) maskURLPasswords(s string) string {
	return urlCredRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := urlCredRE.FindStringSubmatch(m)
		if !maskable(sub[2]) {
			return m
		}
		return sub[1] + x.Tag("url-password", sub[2]) + "@"
	})
}

// maskKeyValues walks the key candidates of one line left to right. A quoted value under a
// secret key is masked up to its closing quote and the walk goes on after it; an unquoted
// one is masked to the end of the line.
func (x Masker) maskKeyValues(line string) string { return x.walkKeyValues(line, false) }

// walkKeyValues is the shared walk. With narrow set (memory only) an unquoted value is just
// its first whitespace-delimited token (see narrowToken) and the walk goes on after it.
func (x Masker) walkKeyValues(line string, narrow bool) string {
	var b strings.Builder
	for {
		m := keyCandRE.FindStringSubmatchIndex(line)
		if m == nil {
			break
		}
		b.WriteString(line[:m[1]])
		key, rest := line[m[2]:m[3]], line[m[1]:]
		// A "--flag=value" string, as in a JSON args array, ends at its closing quote.
		quotedFlag := key[0] == '-' && m[2] > 0 && line[m[2]-1] == '"' && line[m[3]:m[1]] == "="
		bound := valueBound(line, m)
		line = rest
		if flag := key[0] == '-'; flag && quietFlagRE.MatchString(normKey(key)) ||
			!isSecretKey(key) && !(flag && secretFlagRE.MatchString(strings.TrimLeft(normKey(key), "_"))) {
			continue
		}
		if quotedFlag {
			if end := closingQuote(`"`+rest) - 1; end > 0 {
				if v := rest[:end]; maskable(v) {
					b.WriteString(x.Tag("secret", v))
					line = rest[end:]
				}
				continue
			}
		}
		if q := rest[:min(1, len(rest))]; q == `"` || q == "'" {
			if end := closingQuote(rest); end > 0 {
				if v := rest[1:end]; maskable(v) {
					b.WriteString(q + x.Tag("secret", v))
					line = rest[end:]
				}
				continue
			}
		}
		if bound != "" {
			// A tag from an earlier pass is part of the value: its "]" does not end it.
			v, from := rest, len(leadingTagRE.FindString(rest))
			if i := strings.IndexAny(rest[from:], bound); i >= 0 {
				v = rest[:from+i]
			}
			if v, keep := narrowToken(key, strings.TrimRight(v, `\`)); !keep && maskable(v) {
				b.WriteString(x.Tag("secret", v))
				line = rest[len(v):]
			}
			continue
		}
		if narrow {
			if v, keep := narrowToken(key, rest); !keep && maskable(v) {
				b.WriteString(x.Tag("secret", v))
				line = rest[len(v):]
			}
			continue
		}
		if v := strings.TrimRight(rest, " \t\r"); maskable(v) {
			b.WriteString(x.Tag("secret", v))
			line = rest[len(v):]
			break
		}
	}
	return b.String() + line
}

// valueBound is the characters that end the unquoted value of the key matched at m, when the
// value has an end of its own: a JSON scalar, a query parameter or a --flag=value. It is ""
// for other text, where the value runs on to the end of the line (or word, in narrow mode).
func valueBound(line string, m []int) string {
	before := byte(0)
	if m[2] > 0 {
		before = line[m[2]-1]
	}
	rest := line[m[1]:]
	switch {
	case rest == "" || rest[0] == '{' || rest[0] == '[' && !leadingTagRE.MatchString(rest):
		return ""
	case before == '"' && line[m[3]] == '"':
		return ",}] \t\r"
	case line[m[3]:m[1]] == "=" && (before == '?' || before == '&' || line[m[2]] == '-'):
		return "& \t\r\"'"
	}
	return ""
}

// isSecretKey: password, api_token, clientSecret, secret-key, --password, AUTH, ...
func isSecretKey(key string) bool { return secretKeyRE.MatchString(normKey(key)) }

func normKey(key string) string {
	return strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToUpper(camelRE.ReplaceAllString(key, "${1}_$2")))
}

// maskable is false for values that hold no secret: empty, booleans, nulls, the opening of
// a nested block, and values already masked by shape.
func maskable(v string) bool {
	switch strings.ToLower(v) {
	case "", "true", "false", "null", "none", "~", "[", "|", ">":
		return false
	}
	return !strings.HasPrefix(v, "{") && !onlyTagRE.MatchString(v)
}

// closingQuote is the index of the quote that closes s[0], or -1. Backslash escapes count
// inside double quotes only.
func closingQuote(s string) int {
	for i := 1; i < len(s); i++ {
		switch {
		case s[0] == '"' && s[i] == '\\':
			i++
		case s[i] == s[0]:
			return i
		}
	}
	return -1
}

var (
	// authHeaderRE is an Authorization or X-Api-Key header and its credential: 1 the name and
	// separator, 2 the quote that opens the value, 3 the scheme word, 4 the credential.
	authHeaderRE = regexp.MustCompile(`(?i)(\b(?:(?:proxy-)?authorization|x-api-?key)["']?[ \t]*[:=][ \t]*)(["']?)((?:bearer|basic|token|apikey|api-key|bot)[ \t]+)?([^\s"',;()]+)`)
	// argPairRE is a flag and its value as two strings of an array: "--api-key", "value".
	argPairRE = regexp.MustCompile(`("(--?[A-Za-z][A-Za-z0-9_.-]*)"\s*,\s*")((?:[^"\\\n]|\\.)*)"`)
	// secretFlagRE is a normalized flag name whose value is a credential.
	secretFlagRE = regexp.MustCompile(`(?:^|_)(?:TOKEN|SECRET|PASSWORD|PASSWD|PASS|CREDENTIALS?|APIKEY|(?:API|ACCESS|SECRET|PRIVATE|AUTH)_KEY)$`)
	// spaceFlagRE is a flag and its value as two words: --token value.
	spaceFlagRE = regexp.MustCompile(`(?:^|[\s"'])(--[A-Za-z][A-Za-z0-9_-]*)[ \t]+([^\s"'\\;|&<>()]+)`)
	// patVarRE is an upper-case variable ending in PAT or BOT with a long token as its value.
	patVarRE = regexp.MustCompile(`\b((?:[A-Z0-9]+_)*(?:PAT|BOT)["']?[ \t]*[=:][ \t]*["']?)([A-Za-z0-9_-]{16,})`)
	// cookieRE is a Cookie or Set-Cookie header, cookiePairRE one name=value of it.
	cookieRE     = regexp.MustCompile(`(?i)\bcookie["']?[ \t]*:[ \t]*["']?`)
	cookiePairRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+=([^;\s"'\\]*)(?:;[ \t]*)?`)
	// quietFlagRE is a flag about a secret-sounding thing that holds no secret.
	quietFlagRE = regexp.MustCompile(`_(?:VERSION|LIMIT)$`)
)

// maskAuthHeaders masks the credential of an Authorization or X-Api-Key header, keeping the
// scheme word. A value that is a whole quoted string is masked whatever it looks like; in
// other text it must look opaque, so that "Authorization: required" stays.
func (x Masker) maskAuthHeaders(s string) string {
	var b strings.Builder
	at := 0
	for _, m := range authHeaderRE.FindAllStringSubmatchIndex(s, -1) {
		from, to := m[8], m[9]
		cred, quote := s[from:to], s[m[4]:m[5]]
		// "Authorization: Bearer X" as one string, as in an args array.
		inString := quote == "" && m[6] >= 0 && m[2] > 0 && (s[m[2]-1] == '"' || s[m[2]-1] == '\'') &&
			to < len(s) && s[to] == s[m[2]-1]
		wholeString := inString || quote != "" && strings.HasPrefix(s[to:], quote) &&
			(m[6] >= 0 || len(cred) >= 8 && strings.ContainsAny(cred, "0123456789"))
		opaque := len(cred) >= 8 && strings.ContainsAny(cred, "0123456789") && !strings.HasPrefix(s[to:], "(")
		if !maskable(cred) || placeholder(cred) || !wholeString && !opaque {
			continue
		}
		b.WriteString(s[at:from])
		b.WriteString(x.Tag("secret", cred))
		at = to
	}
	return b.String() + s[at:]
}

// maskHeaders masks Authorization, X-Api-Key and Cookie credentials, and the values of
// variables named for a token (PAT, BOT).
func (x Masker) maskHeaders(s string) string {
	// Each rule runs only on text that holds its word: this runs on every captured tool call.
	lower := strings.ToLower(s)
	if strings.Contains(lower, "authorization") || strings.Contains(lower, "api-key") || strings.Contains(lower, "apikey") {
		s = x.maskAuthHeaders(s)
	}
	if strings.Contains(lower, "cookie") {
		s = x.maskCookies(s)
	}
	if strings.Contains(s, "PAT") || strings.Contains(s, "BOT") {
		s = x.maskGroup(patVarRE, s, func(string) bool { return true })
	}
	return s
}

// maskGroup masks the second group of each match of re when it looks opaque and want accepts
// the first.
func (x Masker) maskGroup(re *regexp.Regexp, s string, want func(string) bool) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		sub := re.FindStringSubmatch(m)
		if !opaqueToken(sub[2]) || !want(sub[1]) {
			return m
		}
		return strings.TrimSuffix(m, sub[2]) + x.Tag("secret", sub[2])
	})
}

// opaqueToken: eight or more characters with both letters and digits.
func opaqueToken(v string) bool {
	return len(v) >= 8 && !placeholder(v) && strings.ContainsAny(v, "0123456789") &&
		strings.IndexFunc(v, unicode.IsLetter) >= 0
}

// maskCookies masks the opaque values of the name=value pairs after "Cookie:".
func (x Masker) maskCookies(s string) string {
	var b strings.Builder
	at := 0
	for _, m := range cookieRE.FindAllStringIndex(s, -1) {
		for i := max(m[1], at); ; {
			p := cookiePairRE.FindStringSubmatchIndex(s[i:])
			if p == nil {
				break
			}
			if v := s[i+p[2] : i+p[3]]; opaqueToken(v) {
				b.WriteString(s[at : i+p[2]])
				b.WriteString(x.Tag("secret", v))
				at = i + p[3]
			}
			i += p[1]
		}
	}
	return b.String() + s[at:]
}

// maskArgFlags masks the value that follows a secret-named flag in an array of arguments.
func (x Masker) maskArgFlags(s string) string {
	if !strings.Contains(s, "-") {
		return s
	}
	s = x.maskGroup(spaceFlagRE, s, func(flag string) bool {
		return secretFlagRE.MatchString(strings.TrimLeft(normKey(flag), "_"))
	})
	return argPairRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := argPairRE.FindStringSubmatch(m)
		v := sub[3]
		if !secretFlagRE.MatchString(strings.TrimLeft(normKey(sub[2]), "_")) || !maskable(v) || placeholder(v) {
			return m
		}
		return sub[1] + x.Tag("secret", v) + `"`
	})
}

// placeholder reports a value that stands for a credential without being one: a variable, a
// <name>, a tag, another flag or a file path.
func placeholder(v string) bool {
	for _, p := range []string{"$", "<", "{", "[", "*", "-", "/", "~/", "./"} {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}
