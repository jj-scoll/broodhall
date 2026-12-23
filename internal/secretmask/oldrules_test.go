package secretmask

import "strings"

// oldMask is the key=value walk as it was at 30471fa, the fixture for the differential test:
// whatever it hid must stay hidden. The helpers it uses are unchanged since then.
func (x Masker) oldMask(s string, narrow bool) string {
	lines := strings.Split(x.MaskShapes(s), "\n")
	for i, l := range lines {
		if narrow && goTestLineRE.MatchString(l) {
			continue
		}
		lines[i] = x.oldWalk(l, narrow)
	}
	return strings.Join(lines, "\n")
}

func (x Masker) oldWalk(line string, narrow bool) string {
	var b strings.Builder
	for {
		m := keyCandRE.FindStringSubmatchIndex(line)
		if m == nil {
			break
		}
		b.WriteString(line[:m[1]])
		key, rest := line[m[2]:m[3]], line[m[1]:]
		line = rest
		if !isSecretKey(key) {
			continue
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
