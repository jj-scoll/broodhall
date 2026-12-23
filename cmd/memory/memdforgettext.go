package main

// Finding a text however it was stored: as typed, or escaped inside JSON, inside a JSON
// string, and so on. Columns, backups, spool files, logs and the rewritten file all use this.

import (
	"strconv"
	"strings"
	"unicode/utf16"
)

// jsonUnescape undoes one level of JSON string escaping wherever it finds it.
func jsonUnescape(s string) string {
	i := strings.IndexByte(s, '\\')
	if i < 0 {
		return s
	}
	hex := func(at int) (rune, bool) {
		if at+6 > len(s) || s[at] != '\\' || s[at+1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(s[at+2:at+6], 16, 32)
		return rune(n), err == nil
	}
	var b strings.Builder
	b.Grow(len(s))
	b.WriteString(s[:i])
	for i < len(s) {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			i++
			continue
		}
		if r, ok := hex(i); ok {
			i += 6
			if utf16.IsSurrogate(r) {
				if low, ok := hex(i); ok {
					r = utf16.DecodeRune(r, low)
					i += 6
				}
			}
			b.WriteRune(r)
			continue
		}
		if k := strings.IndexByte(`ntrbf"\/`, s[i+1]); k >= 0 {
			b.WriteByte("\n\t\r\b\f\"\\/"[k])
			i += 2
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// textCount counts term, in any case, in s and in every level of unescaping it.
func textCount(s, term string) int {
	term = strings.ToLower(term)
	n := 0
	for {
		n += strings.Count(strings.ToLower(s), term)
		next := jsonUnescape(s)
		if next == s {
			return n
		}
		s = next
	}
}

func holdsText(s, term string) bool { return textCount(s, term) > 0 }
