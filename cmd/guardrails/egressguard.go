package main

// Egress payload scan. A command that sends data off the machine (gh writes and api calls,
// curl, wget, aws s3 uploads) asks when what it sends holds an outside email address, a
// phone number or a secret: in the command text (heredoc bodies included) or in a local
// file it uploads. Data the guard can't read asks too: stdin fed by a pipe, a directory, a
// file over egressMaxFile, or a file that doesn't exist yet, unless the same command writes
// it from a heredoc, echo or printf (whose text is part of the scanned command).
//
// It replaced "session taint -> ask on egress": over 2026-08-19..10-28 that gate would have
// asked 532 times in 15 sessions, nearly all routine gh writes and pushes. The same history
// puts this scan at about 30 asks in 2,865 egress calls (20 inline addresses, 21 of them at
// the user's own domain and so allowed here; 16 uploads of files made by another command; 10 piped stdin).
//
// Tools: every MCP call and the outbound built-ins are scanned for secrets, whatever they are
// called; email and phone findings, where the noise is, only for MCP tools with a write verb.
//
// Limits: git push is not scanned (it sends commits, reviewed as diffs); aws s3api and sends
// hidden in bash -c or a script are not parsed; only emails and phone numbers count as PII here.

import (
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// egressOwn returns the allowed addresses (piiAllow: git user.email plus GUARDRAILS_PII_ALLOW,
// where an "@domain" entry allows that whole domain) and the git user.email domain. Tests
// replace it.
var egressOwn = func() ([]string, string) {
	out, _ := exec.Command("git", "config", "--global", "user.email").Output()
	_, domain, _ := strings.Cut(strings.TrimSpace(string(out)), "@")
	return piiAllow(), strings.ToLower(domain)
}

const egressMaxFile = 4 << 20

// egressMaxTotal bounds the bytes one call scans, files and tool input together. The scan
// takes about a second per MB, and a hook that overruns its timeout guards nothing.
var egressMaxTotal int64 = 4 << 20

// egressBudget is what one call may still scan, and the files it already has.
type egressBudget struct {
	left int64
	seen map[string]bool
}

func newEgressBudget() *egressBudget { return &egressBudget{egressMaxTotal, map[string]bool{}} }

// file scans the regular file at p, once, and asks when it cannot be read within the limits.
func (b *egressBudget) file(p string, fi os.FileInfo, scan func(text, where string) decision) decision {
	if b.seen[p] {
		return decision{}
	}
	b.seen[p] = true
	if isImage(p) {
		return decision{}
	}
	switch {
	case fi.Size() > egressMaxFile:
		return egressAsk("unscanned", "uploads "+p+", which is too large for the guard to scan.")
	case fi.Size() > b.left:
		return egressAsk("unscanned", "uploads "+p+", which takes the call past what the guard scans at once.")
	}
	b.left -= fi.Size()
	data, err := os.ReadFile(p)
	if err != nil {
		return egressAsk("unscanned", "uploads "+p+", which the guard can't read.")
	}
	return scan(string(data), "the file "+p)
}

// isImage reports whether p starts as a PNG, JPEG, GIF or WebP does. The text scan finds
// nothing in compressed pixels, and reading them would spend the budget.
func isImage(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 12)
	n, _ := io.ReadFull(f, b)
	s := string(b[:n])
	return strings.HasPrefix(s, "\x89PNG") || strings.HasPrefix(s, "\xff\xd8\xff") || strings.HasPrefix(s, "GIF87a") ||
		strings.HasPrefix(s, "GIF89a") || len(s) == 12 && s[:4] == "RIFF" && s[8:] == "WEBP"
}

// egressLocal is this marketplace's memory server: it reads files and keeps what it is told
// on this machine.
const egressLocal = "mcp__plugin_memory_memory__"

var egressFallback = regexp.MustCompile(`(?:^|[;&|(\s])(?:gh|curl|wget)\s|aws\s.*\bs3\s+(?:cp|mv|sync)\s`)

// egressSend is one upload source: a resolved local path, or stdin.
type egressSend struct {
	path  string
	stdin bool
}

// egressUnwritten sends a payload the guard cannot read yet back to Claude, who can write it
// to a file first and send that in the next call, where it is scanned.
func egressUnwritten(what string) decision {
	return decision{Exit: 2, Rule: "egress:unwritten", Msg: "BLOCKED: " + what + ", so the guard can't check what leaves the machine. " +
		"Write it to a file in one call and send that file, by its full path, in the next call: the guard reads it then. No need to ask the user."}
}

func egressAsk(rule, why string) decision {
	return decision{Ask: true, Rule: "egress:" + rule,
		Msg: "ASK: this call sends data off the machine and " + why + " Confirm with the user before running it."}
}

func egressRule(env *guardEnv, cmd string) decision {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		if egressFallback.MatchString(cmd) {
			return egressScan(cmd, "the command text")
		}
		return decision{}
	}
	// piped holds the statements whose stdin is the previous stage of a pipe.
	piped := map[*syntax.Stmt]bool{}
	syntax.Walk(f, func(n syntax.Node) bool {
		if b, ok := n.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) {
			s := b.Y
			for {
				bb, ok := s.Cmd.(*syntax.BinaryCmd)
				if !ok || bb.Op != syntax.Pipe && bb.Op != syntax.PipeAll {
					break
				}
				s = bb.X
			}
			piped[s] = true
		}
		return true
	})
	// written maps a path the command writes to whether every write came from text it holds.
	written := map[string]bool{}
	// vars holds what the command assigns (S=/tmp/x; export S=...), so $S/body.md resolves;
	// any other expansion stays literal and its path won't be found.
	vars := map[string]string{"HOME": env.Home}
	expand := func(w *syntax.Word) string {
		if w == nil {
			return ""
		}
		return os.Expand(wordText(w), func(k string) string {
			if v, ok := vars[k]; ok {
				return v
			}
			return "${" + k + "}"
		})
	}
	var sends []egressSend
	var ask decision
	egress := false
	dir := env.Cwd
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		var assigns []*syntax.Assign
		var words []string
		switch c := st.Cmd.(type) {
		case *syntax.CallExpr:
			if len(c.Args) == 0 {
				assigns = c.Assigns
			}
			for _, a := range c.Args {
				words = append(words, expand(a))
			}
		case *syntax.DeclClause:
			assigns = c.Args
		}
		for _, as := range assigns {
			if as.Name != nil && as.Value != nil {
				vars[as.Name.Value] = expand(as.Value)
			}
		}
		words = peelWrappers(words)
		name := ""
		if len(words) > 0 {
			name = path.Base(words[0])
		}
		textIn, fileIn := false, ""
		for _, r := range st.Redirs {
			switch r.Op {
			case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
				textIn = true
			case syntax.RdrIn:
				fileIn = resolveDir(dir, expand(r.Word), env.Home)
			}
		}
		fromText := textIn && name == "cat" || name == "echo" || name == "printf"
		for _, r := range st.Redirs {
			switch r.Op {
			case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.AppClob, syntax.RdrAll, syntax.AppAll:
				if r.N == nil || r.N.Value == "1" || r.Op == syntax.RdrAll || r.Op == syntax.AppAll {
					p := resolveDir(dir, expand(r.Word), env.Home)
					if v, seen := written[p]; !seen || v {
						written[p] = fromText
					}
				}
			}
		}
		if name == "cd" && len(words) > 1 {
			dir = resolveDir(dir, words[1], env.Home)
			return true
		}
		if name == "" {
			return true
		}
		ss, ok := egressSends(name, words[1:], dir, env.Home)
		if !ok {
			return true
		}
		egress = true
		for _, s := range ss {
			switch {
			case !s.stdin:
				sends = append(sends, s)
			case piped[st]:
				if !ask.Ask {
					ask = egressUnwritten(name + " uploads its stdin, fed by a pipe")
				}
			case fileIn != "":
				sends = append(sends, egressSend{path: fileIn})
			}
		}
		return true
	})
	if !egress {
		return decision{}
	}
	if d := egressScan(cmd, "the command text"); d.Ask {
		return d
	}
	if ask.Rule != "" {
		return ask
	}
	budget := newEgressBudget()
	for _, s := range sends {
		fi, err := os.Stat(s.path)
		switch {
		case err != nil && written[s.path]:
			continue // written from text in this command, which was scanned above
		case err != nil && !strings.Contains(s.path, "${"):
			return egressUnwritten("this uploads " + s.path + ", which doesn't exist yet")
		case err != nil: // a variable the command does not set: which file it is cannot be told
			return egressAsk("unscanned", "uploads "+s.path+", which doesn't exist yet and isn't written from text in this command, so the guard can't read it.")
		case fi.IsDir():
			return egressAsk("unscanned", "uploads the directory "+s.path+", which the guard doesn't scan.")
		case !fi.Mode().IsRegular(): // a device or FIFO could block the hook forever
			return egressAsk("unscanned", "uploads "+s.path+", which is not a regular file the guard can scan.")
		}
		if d := budget.file(s.path, fi, egressScan); d.Ask {
			return d
		}
	}
	return decision{}
}

// secretScanAsk asks when text holds a secret.
func secretScanAsk(text, where string) decision {
	if m := scanSecrets(text); len(m) > 0 {
		return egressAsk("secret", where+" holds a secret ("+m[0].Pattern+" "+m[0].Redacted+").")
	}
	return decision{}
}

// notMailRE matches the "domain" of logo@2x.png or getty@tty1.service: an image or systemd
// unit suffix that is no top-level domain.
var notMailRE = regexp.MustCompile(`\.(?:png|jpe?g|gif|svg|webp|avif|ico|service|socket|timer|mount|automount|target|slice|scope|device|swap)$`)

// egressScan asks when text holds a secret, an outside email address or a phone number.
// The reason names the address's domain only, so it carries no PII itself.
func egressScan(text, where string) decision {
	if d := secretScanAsk(text, where); d.Ask {
		return d
	}
	var own []string
	domain, looked := "", false
	for _, e := range emailRE.FindAllString(text, -1) {
		e = strings.ToLower(e)
		local, d, _ := strings.Cut(e, "@")
		// unq.gbl.spaces is a Teams chat-thread id (19:...@unq.gbl.spaces), not a person.
		if strings.Contains(e, "noreply") || local == "git" || d == "example.com" || d == "example.org" || d == "example.net" || d == "unq.gbl.spaces" || notMailRE.MatchString(d) {
			continue
		}
		if !looked {
			own, domain = egressOwn()
			looked = true
		}
		inDomain := func(dom string) bool { return dom != "" && (d == dom || strings.HasSuffix(d, "."+dom)) }
		if inDomain(domain) || slices.ContainsFunc(own, func(o string) bool {
			o = strings.ToLower(strings.TrimSpace(o))
			if dom, ok := strings.CutPrefix(o, "@"); ok {
				return inDomain(dom)
			}
			return o == e
		}) {
			continue
		}
		return egressAsk("email", where+" holds an outside email address (@"+d+").")
	}
	for _, at := range phoneRE.FindAllStringIndex(text, -1) {
		if numberList(text, at[0], at[1]) {
			continue
		}
		if !looked {
			own, domain = egressOwn()
			looked = true
		}
		number := phoneDigits(text[at[0]:at[1]])
		if !slices.ContainsFunc(own, func(o string) bool { return !strings.Contains(o, "@") && phoneDigits(o) == number }) {
			return egressAsk("phone", where+" holds a phone number.")
		}
	}
	return decision{}
}

// phoneDigits is the last ten digits of s, so +1 (555) 123-4567 and 555.123.4567 compare equal.
func phoneDigits(s string) string {
	d := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, s)
	return d[max(0, len(d)-10):]
}

// numberList reports whether the phone-shaped text[start:end] is part of a longer list of
// numbers, as in `for n in 288 653 1225 1273`: only spaces inside, and a number beside it.
func numberList(text string, start, end int) bool {
	if strings.ContainsAny(text[start:end], "+().-") {
		return false
	}
	digit := func(i int) bool { return i >= 0 && i < len(text) && text[i] >= '0' && text[i] <= '9' }
	return digit(start-1) || start > 0 && text[start-1] == ' ' && digit(start-2) || end < len(text) && text[end] == ' ' && digit(end+1)
}

// egressSends reports whether name with args sends data off the machine, and the local
// files or stdin it uploads.
func egressSends(name string, args []string, dir, home string) ([]egressSend, bool) {
	file := func(p string) egressSend {
		if p == "-" {
			return egressSend{stdin: true}
		}
		return egressSend{path: resolveDir(dir, p, home)}
	}
	var out []egressSend
	switch name {
	case "gh":
		i := 0
		for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
			if args[i] == "-R" || args[i] == "--repo" {
				i++
			}
		}
		if i >= len(args) {
			return nil, false
		}
		sub, verb, rest := args[i], "", args[i+1:]
		if sub == "api" {
			for _, v := range flagValues(rest, "--input") {
				out = append(out, file(v))
			}
			for _, v := range flagValues(rest, "-F", "--field") {
				if _, f, ok := strings.Cut(v, "=@"); ok {
					out = append(out, file(f))
				}
			}
			return out, true
		}
		if len(rest) > 0 {
			verb, rest = rest[0], rest[1:]
		}
		switch {
		case sub == "pr" && slices.Contains([]string{"create", "comment", "edit", "review"}, verb),
			sub == "issue" && slices.Contains([]string{"create", "comment", "edit"}, verb):
			for _, v := range flagValues(rest, "--body-file", "-F") {
				out = append(out, file(v))
			}
		case sub == "release" && slices.Contains([]string{"create", "edit", "upload"}, verb):
			for _, v := range flagValues(rest, "--notes-file", "-F") {
				out = append(out, file(v))
			}
			if verb != "edit" {
				pos := positionals(rest, "-n", "--notes", "-t", "--title", "--target", "--notes-start-tag", "--discussion-category", "-F", "--notes-file", "-R", "--repo")
				for j := 1; j < len(pos); j++ { // pos[0] is the tag
					p, _, _ := strings.Cut(pos[j], "#")
					out = append(out, file(p))
				}
			}
		case sub == "gist" && verb == "create":
			for _, p := range positionals(rest, "-d", "--desc", "-f", "--filename") {
				out = append(out, file(p))
			}
		case sub == "gist" && verb == "edit":
			for _, v := range flagValues(rest, "-a", "--add") {
				out = append(out, file(v))
			}
		default:
			return nil, false
		}
		return out, true
	case "curl":
		for _, v := range flagValues(args, "-d", "--data", "--data-binary", "--data-ascii", "--data-urlencode", "--json") {
			if f, ok := strings.CutPrefix(v, "@"); ok {
				out = append(out, file(f))
			}
		}
		for _, v := range flagValues(args, "-F", "--form") {
			if i := strings.IndexAny(v, "@<"); i > 0 && v[i-1] == '=' {
				f, _, _ := strings.Cut(v[i+1:], ";")
				out = append(out, file(f))
			}
		}
		for _, v := range flagValues(args, "-T", "--upload-file") {
			if v == "." {
				v = "-"
			}
			out = append(out, file(v))
		}
		return out, true
	case "wget":
		for _, v := range flagValues(args, "--post-file", "--body-file") {
			out = append(out, file(v))
		}
		return out, true
	case "aws":
		i := slices.Index(args, "s3")
		if i < 0 || i+1 >= len(args) || !slices.Contains([]string{"cp", "mv", "sync"}, args[i+1]) {
			return nil, false
		}
		// aws options take a value unless they are one of the switches below.
		var pos []string
		rest := args[i+2:]
		for j := 0; j < len(rest); j++ {
			a := rest[j]
			switch {
			case a == "-" || !strings.HasPrefix(a, "-"):
				pos = append(pos, a)
			case !strings.Contains(a, "=") && !awsS3Switches[a]:
				j++
			}
		}
		if len(pos) >= 2 && strings.HasPrefix(pos[1], "s3://") && !strings.HasPrefix(pos[0], "s3://") {
			return []egressSend{file(pos[0])}, true
		}
		return nil, false
	}
	return nil, false
}

var awsS3Switches = map[string]bool{
	"--recursive": true, "--dryrun": true, "--quiet": true, "--no-progress": true, "--only-show-errors": true,
	"--follow-symlinks": true, "--no-follow-symlinks": true, "--delete": true, "--exact-timestamps": true,
	"--size-only": true, "--no-guess-mime-type": true, "--no-sign-request": true, "--debug": true,
	"--no-verify-ssl": true, "--no-paginate": true, "--force-glacier-transfer": true, "--ignore-glacier-warnings": true,
}

// flagValues returns the values of the named flags: "--x v", "--x=v", and for a one-letter
// flag also "-xv".
func flagValues(args []string, names ...string) []string {
	var out []string
	for j := 0; j < len(args); j++ {
		a := args[j]
		for _, n := range names {
			switch {
			case a == n && j+1 < len(args):
				out = append(out, args[j+1])
				j++
			case strings.HasPrefix(a, n+"="):
				out = append(out, a[len(n)+1:])
			case len(n) == 2 && len(a) > 2 && strings.HasPrefix(a, n) && a[1] != '-':
				out = append(out, a[2:])
			default:
				continue
			}
			break
		}
	}
	return out
}

// positionals returns the non-flag arguments, skipping the values of valueFlags; "-" counts
// as a positional (stdin).
func positionals(args []string, valueFlags ...string) []string {
	var out []string
	for j := 0; j < len(args); j++ {
		a := args[j]
		switch {
		case a == "-" || !strings.HasPrefix(a, "-"):
			out = append(out, a)
		case slices.Contains(valueFlags, a):
			j++
		}
	}
	return out
}

// egressToolVerb picks the MCP tools whose input is also scanned for email addresses and
// phone numbers, by their name's last part.
var egressToolVerb = regexp.MustCompile(`(?i)send|create|update|add|reply|forward|upload|comment|post|edit|transition|batch|draft`)

// egressBuiltins are the built-in tools that send data off the machine, besides WebFetch and
// WebSearch. They reach this rule only where the hook matcher names them.
var egressBuiltins = map[string]bool{"Artifact": true, "SendUserFile": true, "RemoteTrigger": true}

// egressToolDecision scans what a tool sends off the machine. For WebFetch that is the url,
// for WebSearch the query (secrets only). For an MCP call or an outbound built-in it is every
// string in the input (nested included) and any existing regular local file named under a
// key holding "path" or "file". ok=false when the rule doesn't apply.
func egressToolDecision(tool string, input map[string]any, cwd string) (decision, bool) {
	switch tool {
	case "WebFetch":
		// The URL goes to the site: a secret, outside address or phone number in it leaves
		// the machine. The prompt stays local, so it is not scanned.
		url, _ := input["url"].(string)
		return egressScan(url, "the WebFetch url"), true
	case "WebSearch":
		// The query goes to a search provider. Only a secret counts: people search for
		// names and addresses all the time, and a prompt on each would be noise.
		q, _ := input["query"].(string)
		return secretScanAsk(q, "the WebSearch query"), true
	}
	mcp := strings.HasPrefix(tool, "mcp__")
	if !mcp && !egressBuiltins[tool] || strings.HasPrefix(tool, egressLocal) {
		return decision{}, false
	}
	scan := secretScanAsk
	if i := strings.LastIndex(tool, "__"); mcp && egressToolVerb.MatchString(tool[i+2:]) {
		scan = egressScan
	}
	var texts, files []string
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
			if k := strings.ToLower(key); strings.Contains(k, "path") || strings.Contains(k, "file") {
				files = append(files, resolveDir(cwd, v, ""))
			}
		case []any:
			for _, e := range v {
				walk(key, e)
			}
		case map[string]any:
			for k, e := range v {
				walk(k, e)
			}
		}
	}
	walk("", input)
	budget := newEgressBudget()
	text := strings.Join(texts, "\n")
	if budget.left -= int64(len(text)); budget.left < 0 {
		return egressAsk("unscanned", "the "+tool+" input is larger than the guard scans at once."), true
	}
	if d := scan(text, "the "+tool+" input"); d.Ask {
		return d, true
	}
	for _, p := range files {
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue // not a local file: a remote path, a name
		}
		if d := budget.file(p, fi, scan); d.Ask {
			// A tool handed a path may not upload it.
			d.Msg = strings.Replace(d.Msg, "and uploads ", "and is handed ", 1)
			return d, true
		}
	}
	return decision{}, true
}
