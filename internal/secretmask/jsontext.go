package secretmask

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Text in JSON is one long line in which a line break is \n, a quote is \" and the text ends at
// a quote, so rules that look for the start or end of a line or word, or for a quote, miss there
// what they find in plain text. stringTexts undoes the escapes, the same rules read the result,
// and back carries what they mark to the original. A mark covers whole escapes and never leaves
// its string, so valid JSON stays valid.

// jsonText is the contents of the strings of some JSON with the escapes undone, a line break
// after each.
type jsonText struct {
	text string
	pos  []int // for each byte of text, the offset in the original of the character it is from
	ends []int // the offset in text of the line break after each string
}

// maxStringDepth is how deep in JSON inside JSON text is read. Each level doubles the
// backslashes, so real text stops long before it.
const maxStringDepth = 8

// stringTexts is the text of the strings in s, then of the strings in that text, and so on.
func stringTexts(s string) (out []jsonText) {
	t := jsonText{text: s}
	for range maxStringDepth {
		if t = t.strings(); t.text == "" {
			break
		}
		out = append(out, t)
	}
	return out
}

// strings is the text one level further in. Any two quotes with no line break between them
// count as a string, whichever of them opens one: a log prefix with a stray quote or JSON
// that was cut off then does no harm.
func (t jsonText) strings() (in jsonText) {
	if !strings.ContainsAny(t.text, `\"`) {
		return in
	}
	at := func(i int) int {
		if t.pos == nil {
			return i
		}
		return t.pos[i]
	}
	var b []byte
	for from, s := 0, t.text; from < len(s); {
		end, escaped := from, false
		for end < len(s) && s[end] != '"' && s[end] != '\n' {
			_, n := unescape(s[end:])
			escaped = escaped || n > 1
			end += n
		}
		if quoted := end < len(s) && s[end] == '"'; escaped || quoted && end > from {
			for i := from; i < end; {
				r, n := unescape(s[i:])
				if n > 1 {
					b = utf8.AppendRune(b, r)
				} else {
					b = append(b, s[i])
				}
				for len(in.pos) < len(b) {
					in.pos = append(in.pos, at(i))
				}
				i += n
			}
			in.ends = append(in.ends, len(b))
			b, in.pos = append(b, '\n'), append(in.pos, at(end))
		}
		from = end + 1
	}
	in.text = string(b)
	return in
}

// unescape is the escape that s starts with and its length, or a length of 1 for a byte that
// starts none: the escapes of JSON, and of shells and programming languages \', \xHH and the two
// ways to write a single quote inside a single-quoted shell word. Valid JSON has none of these
// outside an escape of its own.
func unescape(s string) (r rune, n int) {
	if n := shellQuote(s); n > 0 {
		return '\'', n
	}
	if len(s) < 2 || s[0] != '\\' {
		return 0, 1
	}
	if i := strings.IndexByte(`nrtbf"\/'`, s[1]); i >= 0 {
		return rune("\n\r\t\b\f\"\\/'"[i]), 2
	}
	if s[1] == 'x' && len(s) >= 4 {
		if v, err := strconv.ParseUint(s[2:4], 16, 8); err == nil {
			return rune(v), 4
		}
	}
	if s[1] == 'u' && len(s) >= 6 {
		if v, err := strconv.ParseUint(s[2:6], 16, 16); err == nil {
			return rune(v), 6
		}
	}
	return 0, 1
}

// shellQuote is the length of the single quote that s starts with when it is written the way a
// single-quoted shell word needs (see the two forms below), or 0.
func shellQuote(s string) int {
	for _, q := range []string{`'\''`, `'"'"'`} {
		if strings.HasPrefix(s, q) {
			return len(q)
		}
	}
	return 0
}

// back is spans of t.text as spans of the original, one for each string that a span touches.
func (t jsonText) back(spans []Span) (out []Span) {
	for _, sp := range spans {
		for i := sort.SearchInts(t.ends, sp.Start); sp.Start < sp.End; i++ {
			// The last character may be several bytes of text from one escape.
			end := min(sp.End, t.ends[i])
			for end > sp.Start && end < t.ends[i] && t.pos[end] == t.pos[end-1] {
				end++
			}
			if end > sp.Start {
				out = append(out, Span{sp.Pattern, t.pos[sp.Start], t.pos[end]})
			}
			sp.Start = t.ends[i] + 1
		}
	}
	return out
}
