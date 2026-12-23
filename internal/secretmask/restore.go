package secretmask

import "strings"

// RestoreQuotes undoes what releases before 1.12.16 did to a quote written the way a single-quoted
// shell word needs it (see shellQuote): under a secret key they took the backslash or double quote
// in it for the value, stored its tag and left the real value readable. With the quote back,
// masking the text again finds the value.
func (x Masker) RestoreQuotes(s string) string {
	if !strings.Contains(s, "[secret:") {
		return s
	}
	for _, v := range []string{`\`, `"`} {
		for range maxStringDepth {
			s = strings.ReplaceAll(s, x.Tag("secret", v), v)
			v = jsonEscaper.Replace(v) // as JSON one level further in holds it
		}
	}
	return s
}

var jsonEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
