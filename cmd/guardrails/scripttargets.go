package main

// Which file a script writes. A script that only names a protected file (in text it edits
// elsewhere, or a path it reads) should pass, so where every write goes to a plain string
// literal, only those literals are judged. Anything less certain falls back to the names in
// the script.

import (
	"regexp"
	"slices"
	"strings"
)

var (
	scriptCallRE = regexp.MustCompile(`\b(open|fopen|openSync|write|writelines|write_text|write_bytes|dump|safe_dump|` +
		`writeFile(?:Sync)?|appendFile(?:Sync)?|createWriteStream|copyFile(?:Sync)?|truncate(?:Sync)?|unlink(?:Sync)?|` +
		`rename(?:Sync)?|rmtree(?:Sync)?|rm(?:Sync)?|remove|replace|move|copy\w*|chmod|rm\w*|mv|cp\w*|file_put_contents)\s*\(`)
	// Another program or directory, a link, or a name reached at run time: the targets found
	// are not all there is.
	beyondRE = regexp.MustCompile(`\b(?:chdir|subprocess|system|popen|child_process|execSync|execFileSync|spawnSync|eval|exec|` +
		`symlink(?:Sync)?|symlink_to|hardlink_to|linkSync|cpSync|unpack_archive|make_archive|__import__|importlib|getattr|globals|locals)\b` +
		`|\bos\.link\b|\bFile\.(?:delete|unlink)\b|\bFileUtils\.install\b|\$[A-Za-z_]\w*\s*\(` +
		`|=[ \t]*(?:io\.)?open[ \t]*(?:[;\n]|$)`) // f = open
	chdirRE      = regexp.MustCompile(`\bchdir\b`)
	readModeRE   = regexp.MustCompile(`^(?:mode\s*=\s*)?['"]r[bt]?['"]$`)
	literalRE    = regexp.MustCompile("^(?:[rRbBuU]{0,2}(?:'([^'\\\\\\n]*)'|\"([^\"\\\\\\n]*)\")|`([^`$\\\\\\n]*)`)$")
	pathWrapRE   = regexp.MustCompile(`^(?:(?:pathlib\.)?Path|os\.path\.expanduser)\(([^()]*)\)$`)
	identRE      = regexp.MustCompile(`^[A-Za-z_]\w*$`)
	identsRE     = regexp.MustCompile(`\b[A-Za-z_]\w*\b`)
	commentRE    = regexp.MustCompile(`(?m)^[ \t]*(?:#|//).*$`)
	modules      = []string{"", "fs", "fsp", "fs.promises", "os", "shutil", "io", "codecs", "gzip", "bz2", "lzma", "FileUtils", "File", "IO"}
	twoTargetOps = regexp.MustCompile(`^(?:rename(?:Sync)?|replace|move|mv)$`)
)

// writeTargets is what a script writes, removes or renames.
type writeTargets struct {
	exprs    []string // the target expressions that were found
	lits     []string // the ones that come down to plain string literals
	computed []string // the ones that do not
	known    bool     // every write was found and every target is literal
	gaveUp   bool     // too much to read: judge by what the script names, never pass it
}

// The limits of reading a script for targets. Past any of them the names in it are judged
// instead. Following a name looks through the whole script again, so maxTargetScan caps the
// bytes looked through over all of one command's scripts.
const (
	maxTargetScript = 64 << 10
	maxTargetCalls  = 200
	maxTargetScan   = 2 << 20
)

// scriptReader follows the names in one script, looking each one up once.
type scriptReader struct {
	s       string
	budget  *int // bytes left to look through, shared by a command's scripts
	sets    map[string][]string
	params  map[string]bool
	handles map[string]bool // the names the script opens a file as, read on first use
}

func newScriptReader(s string, budget *int) *scriptReader {
	return &scriptReader{s: s, budget: budget, sets: map[string][]string{}, params: map[string]bool{}}
}

// spend takes n bytes from the budget and reports whether any is left.
func (r *scriptReader) spend(n int) bool {
	*r.budget -= n
	return *r.budget >= 0
}

// targets reads the script's write calls.
func (r *scriptReader) targets() writeTargets {
	s, gaveUp := r.s, writeTargets{gaveUp: true}
	if len(s) > maxTargetScript {
		return gaveUp
	}
	t := writeTargets{known: !beyondRE.MatchString(s) && importsUnderstood(s)}
	var spans [][2]int
	calls := scriptCallRE.FindAllStringSubmatchIndex(s, maxTargetCalls+1)
	if len(calls) > maxTargetCalls {
		return gaveUp
	}
	for _, m := range calls {
		name, open := s[m[2]:m[3]], m[1]-1
		args, end, ok := splitArgs(s, open)
		if !ok {
			continue
		}
		recv := receiver(s, m[2])
		exprs, write := callTargets(name, recv, args)
		if handle := handleOf(name, recv, args); handle != "" && !r.isHandle(handle) {
			t.known = false // a handle from somewhere else: what it writes is not known
		}
		if !write {
			continue
		}
		spans = append(spans, [2]int{m[2] - len(recv) - 1, end})
		t.exprs = append(t.exprs, exprs...)
	}
	// A write the call list does not account for (ruby or perl without brackets, inplace=True).
	for _, w := range scriptWriteRE.FindAllStringIndex(s, -1) {
		if !slices.ContainsFunc(spans, func(sp [2]int) bool { return w[0] >= sp[0] && w[0] <= sp[1] }) {
			t.known = false
		}
	}
	seen := map[string]bool{}
	for _, e := range t.exprs {
		if seen[e] {
			continue
		}
		seen[e] = true
		lits, ok := r.literalsOf(e)
		t.lits = append(t.lits, lits...)
		if !ok {
			t.known = false
			t.computed = append(t.computed, e)
		}
	}
	if *r.budget < 0 {
		return gaveUp
	}
	t.known = t.known && len(t.exprs) > 0
	return t
}

// callTargets is what one call writes. write is false for a call that writes nothing; a
// write through an already open handle has no target of its own.
func callTargets(name, recv string, args []string) (exprs []string, write bool) {
	module := slices.Contains(modules, recv) || strings.HasPrefix(recv, "require(")
	first := func(n int) []string { return args[:min(n, len(args))] }
	switch name {
	case "open", "fopen", "openSync":
		mode, target := 1, ""
		switch {
		case recv == "os": // os.open(path, flags)
			if len(args) < 2 || !strings.Contains(args[1], "O_") || args[1] == "os.O_RDONLY" {
				return nil, false
			}
			return first(1), true
		case !module: // path.open("w")
			mode, target = 0, recv
		}
		for i, a := range args {
			if strings.HasPrefix(strings.ReplaceAll(a, " ", ""), "mode=") {
				mode = i
			}
		}
		if mode >= len(args) || readModeRE.MatchString(args[mode]) || mode == 1 && strings.Contains(args[1], "=") && !strings.HasPrefix(args[1], "mode") {
			return nil, false
		}
		if target != "" {
			return []string{target}, true
		}
		return first(1), true
	case "write", "writelines":
		if recv == "File" || recv == "IO" {
			return first(1), true
		}
		return nil, true
	case "write_text", "write_bytes":
		return []string{recv}, true
	case "dump", "safe_dump":
		return nil, true
	case "replace":
		// Path.replace(target) has one argument; str.replace has two.
		if !module && len(args) == 1 && !strings.ContainsAny(args[0], "={") {
			break
		}
		fallthrough
	case "remove", "move", "chmod", "mv":
		if recv == "os" || recv == "shutil" || recv == "FileUtils" {
			break
		}
		return nil, false // list.remove, str.replace
	case "truncate":
		if !module {
			return nil, true
		}
	}
	n := 1
	if strings.HasPrefix(name, "copy") || strings.HasPrefix(name, "cp") {
		if !module || len(args) == 0 {
			return nil, false // dict.copy()
		}
		return args[min(1, len(args)-1):min(2, len(args))], true // the source is only read
	}
	if twoTargetOps.MatchString(name) {
		n = 2
	}
	if !module { // a path object: path.unlink(), path.rename(to)
		return append([]string{recv}, first(1)...), true
	}
	return first(n), true
}

// handleOf is the handle a call writes through, "" when it writes to a path.
func handleOf(name, recv string, args []string) string {
	switch name {
	case "write", "writelines":
		switch {
		case recv == "File" || recv == "IO":
			return ""
		case recv == "os" && len(args) > 0: // os.write(fd, data)
			return args[0]
		}
		return recv
	case "dump", "safe_dump":
		if len(args) > 1 {
			return args[1]
		}
	}
	return ""
}

var openedRE = regexp.MustCompile(`\b(?:open|fopen|openSync|fdopen)\(`)

var (
	openedAsRE = regexp.MustCompile(`\b([A-Za-z_]\w*)\s*=\s*(?:[\w.]*[.(])?(?:open|fopen|openSync|fdopen)\(`)
	withAsRE   = regexp.MustCompile(`\bas\s+([A-Za-z_]\w*)`)
)

// isHandle reports whether expr is a file that the script opens itself, so the open is judged.
func (r *scriptReader) isHandle(expr string) bool {
	if openedRE.MatchString(expr) {
		return true
	}
	if r.handles == nil {
		r.handles = map[string]bool{}
		for _, m := range openedAsRE.FindAllStringSubmatch(r.s, -1) {
			r.handles[m[1]] = true
		}
		for _, line := range strings.Split(r.s, "\n") {
			if at := openedRE.FindStringIndex(line); at != nil {
				for _, m := range withAsRE.FindAllStringSubmatch(line[at[1]:], -1) {
					r.handles[m[1]] = true
				}
			}
		}
	}
	return r.handles[expr]
}

// receiver is the expression before the "." in front of position i, "" when there is none.
func receiver(s string, i int) string {
	if i == 0 || s[i-1] != '.' {
		return ""
	}
	j, depth := i-1, 0
	for j > 0 {
		switch c := s[j-1]; {
		case c == ')' || c == ']':
			depth++
		case c == '(' || c == '[':
			if depth == 0 {
				return s[j : i-1]
			}
			depth--
		case depth > 0 || c == '.' || c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		default:
			return s[j : i-1]
		}
		j--
	}
	return s[:i-1]
}

// splitArgs splits the arguments of the call whose "(" is at open, and returns where it ends.
func splitArgs(s string, open int) (args []string, end int, ok bool) {
	depth, start := 0, open+1
	add := func(to int) {
		if a := strings.TrimSpace(s[start:to]); a != "" {
			args = append(args, a)
		}
		start = to + 1
	}
	for i := open; i < len(s); i++ {
		switch c := s[i]; c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth--; depth == 0 {
				add(i)
				return args, i, true
			}
		case ',':
			if depth == 1 {
				add(i)
			}
		case '\'', '"', '`':
			q := s[i : i+1]
			if triple := strings.Repeat(q, 3); strings.HasPrefix(s[i:], triple) {
				q = triple
			}
			for i += len(q); i < len(s) && !strings.HasPrefix(s[i:], q); i++ {
				if s[i] == '\\' {
					i++
				}
			}
			i += len(q) - 1
		}
	}
	return nil, 0, false
}

// literalsOf gives the strings a target expression can be: a literal, or a name that is
// only ever assigned literals.
func (r *scriptReader) literalsOf(expr string) ([]string, bool) {
	if lit, ok := literal(expr); ok {
		return []string{lit}, true
	}
	if !identRE.MatchString(expr) || !r.spend(len(r.s)) || rebound(expr, r.s) {
		return nil, false
	}
	var lits []string
	ok := true
	for _, rhs := range r.setFrom(expr) {
		lit, is := literal(rhs)
		if is {
			lits = append(lits, lit)
		}
		ok = ok && is
	}
	return lits, ok && len(lits) > 0
}

func literal(expr string) (string, bool) {
	expr = strings.TrimSpace(expr)
	if m := pathWrapRE.FindStringSubmatch(expr); m != nil {
		expr = strings.TrimSpace(m[1])
	}
	m := literalRE.FindStringSubmatch(expr)
	if m == nil {
		return "", false
	}
	return m[1] + m[2] + m[3], true
}

// setFrom is what name is set from: the right side of every `name = ...`, and what a loop
// draws it from.
func (r *scriptReader) setFrom(name string) []string {
	if out, ok := r.sets[name]; ok || !r.spend(2*len(r.s)) {
		return out
	}
	var out []string
	re := regexp.MustCompile(`(?:^|[^\w.])` + name + `[ \t]*=([^=\n;][^\n;]*)`)
	for _, m := range re.FindAllStringSubmatch(r.s, -1) {
		out = append(out, strings.TrimSpace(m[1]))
	}
	r.sets[name] = out
	return out
}

// loopedOver is what the loops that bind name go over.
func (r *scriptReader) loopedOver(name string) []string {
	if !r.spend(len(r.s)) {
		return nil
	}
	var out []string
	re := regexp.MustCompile(`\bfor\b[^\n:]*\b` + name + `\b[^\n:]*\b(?:in|of)\b([^\n]*)`)
	for _, m := range re.FindAllStringSubmatch(r.s, -1) {
		out = append(out, m[1])
	}
	return out
}

// takesParameter reports whether expr uses a function's parameter, whose value comes from
// the callers.
func (r *scriptReader) takesParameter(expr string) bool {
	for _, id := range identsRE.FindAllString(expr, -1) {
		is, seen := r.params[id]
		if !seen {
			if !r.spend(len(r.s)) {
				return true
			}
			n := `\b` + id + `\b`
			is = regexp.MustCompile(`\b(?:def|function)\b[^(\n]*\([^)]*` + n +
				`|` + n + `\s*=>|\([^()\n]*` + n + `[^()\n]*\)\s*=>` +
				`|\blambda\b[^:\n]*` + n +
				`|\|[^|\n]*` + n + `[^|\n]*\|`).MatchString(r.s)
			r.params[id] = is
		}
		if is {
			return true
		}
	}
	return false
}

// rebound reports whether name can get a value some other way than a plain assignment: a
// parameter, a loop or block variable, an unpacking or an augmented assignment.
func rebound(name, script string) bool {
	n := `\b` + name + `\b`
	return regexp.MustCompile(`\b(?:def|function)\b[^(\n]*\([^)]*` + n +
		`|` + n + `\s*=>|\([^()\n]*` + n + `[^()\n]*\)\s*=>` +
		`|\blambda\b[^:\n]*` + n +
		`|\bfor\b[^\n:]*` + n + `[^\n:]*\b(?:in|of)\b` +
		`|\bas\s+` + n +
		`|\|[^|\n]*` + n + `[^|\n]*\|` +
		`|` + n + `\s*,[^\n=()]*=[^=]|,\s*` + n + `[^\n=()]*=[^=]` +
		`|` + n + `\s*(?:[-+*/%|&^:]|\?\?|\|\||<<)=` +
		`|` + n + `\s*:\s*[\w.\[\], ]+=` + // name: str = ...
		`|[\[{][^\n=\[{]*` + n + `[^\n=\]}]*[\]}]\)?\s*=[^=]`).MatchString(script) // [name] = ..., {name} = ...
}

// expansion is a target expression with what the names in it are set from, three deep. It
// stops short when the budget runs out, which the caller checks.
func (r *scriptReader) expansion(expr string) string {
	var out strings.Builder
	out.WriteString(expr)
	seen := map[string]bool{}
	for names, depth := []string{expr}, 0; depth < 3; depth++ {
		var next []string
		for _, id := range identsRE.FindAllString(strings.Join(names, " "), -1) {
			if seen[id] {
				continue
			}
			seen[id] = true
			for _, from := range [][]string{r.setFrom(id), r.loopedOver(id)} {
				for _, v := range from {
					if !r.spend(len(v) + 1) {
						return out.String()
					}
					next = append(next, v)
					out.WriteString(" " + v)
				}
			}
		}
		names = next
	}
	return out.String()
}

// The modules whose writes the target reading follows, and those a script may take names
// from without renaming a writer.
var (
	knownModules = wordSet("json os sys re pathlib shutil io collections csv glob datetime time math itertools textwrap " +
		"hashlib string typing fnmatch difflib statistics functools tomllib yaml base64 random uuid codecs gzip " +
		"fs path fs/promises node:fs node:path node:fs/promises fileutils strict warnings utf8")
	pureModules = wordSet("collections datetime typing itertools functools math statistics textwrap string time " +
		"hashlib difflib uuid base64 random fnmatch")
	jsNames = wordSet("fs path os fsp fsPromises")

	fromImportRE = regexp.MustCompile(`(?m)(?:^|;)[ \t]*from[ \t]+([\w.]+)[ \t]+import\b[ \t]*([^\n;]*)`)
	importRE     = regexp.MustCompile(`(?m)(?:^|;)[ \t]*(?:import|use)[ \t]+([^\n;]+)`)
	esImportRE   = regexp.MustCompile(`^(.*?)\bfrom[ \t]*['"]([^'"]+)['"]`)
	requireRE    = regexp.MustCompile(`\brequire(?:_relative)?[ \t]*(?:\([ \t]*|[ \t])(['"]?)([^'"\n)]*)`)
	// requireAsRE is a binding of a whole module, not of something read through it.
	requireAsRE = regexp.MustCompile(`(?m)([\w$]+|\{[^}]*\})[ \t]*=[ \t]*require[ \t]*\([^)\n]*\)(?:\.promises)?[ \t]*(?:[;,]|$)`)
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// importsUnderstood reports whether everything the script brings in is a module the target
// reading follows, under its own name.
func importsUnderstood(s string) bool {
	for _, m := range fromImportRE.FindAllStringSubmatch(s, -1) {
		onlyPaths := m[1] == "pathlib" && !strings.Contains(m[2], " as ") && !strings.Contains(m[2], "*")
		if !pureModules[m[1]] && !onlyPaths {
			return false
		}
	}
	for _, m := range importRE.FindAllStringSubmatch(s, -1) {
		if es := esImportRE.FindStringSubmatch(m[1]); es != nil {
			clause := strings.TrimSpace(strings.ReplaceAll(es[1], "* as ", ""))
			if !knownModules[es[2]] || strings.Contains(clause, " as ") || !strings.HasPrefix(clause, "{") && !jsNames[clause] {
				return false
			}
			continue
		}
		for _, name := range strings.Split(m[1], ",") {
			if !knownModules[strings.TrimSpace(name)] {
				return false
			}
		}
	}
	for _, m := range requireRE.FindAllStringSubmatch(s, -1) {
		if m[1] == "" || !knownModules[m[2]] {
			return false
		}
	}
	for _, m := range requireAsRE.FindAllStringSubmatch(s, -1) {
		if strings.HasPrefix(m[1], "{") && strings.Contains(m[1], ":") || !strings.HasPrefix(m[1], "{") && !jsNames[m[1]] {
			return false
		}
	}
	return true
}
