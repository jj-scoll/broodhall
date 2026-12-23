package main

// Writes made by a whole interpreter script (python -c, node -e, a heredoc fed to python...).
// The settings-file and PII-rules guards cut a command at ; and newlines, so in a script of
// several statements the interpreter, the path and the write land in different pieces. Here
// the script is judged as one piece: it names a protected file and holds a write.

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// inlineFlags is, for each interpreter, the short option that takes the script, alone or
// last in a cluster (-Ic, -pe). Letters that carry their own value are left out, so ruby's
// -rjson is not read as ending in -e.
var inlineFlags = map[string]*regexp.Regexp{
	"python": regexp.MustCompile(`^-[bBdEiIOPqRsSuvx]*c`), "pypy": regexp.MustCompile(`^-[bBdEiIOPqRsSuvx]*c`),
	"node": nodeFlagRE, "nodejs": nodeFlagRE, "bun": nodeFlagRE, "deno": regexp.MustCompile(`^$`),
	"ruby": regexp.MustCompile(`^-[acdlnpsvwy]*e`), "perl": regexp.MustCompile(`^-[acdlnpstTuUwWX0-9]*[eE]`),
	"php": regexp.MustCompile(`^-[naq]*r`), "lua": regexp.MustCompile(`^-e`),
}

var nodeFlagRE = regexp.MustCompile(`^-[pe]+`)

// varFlagRE is the script option of an interpreter named by a variable ("$PY" -c).
var varFlagRE = regexp.MustCompile(`^-[A-Za-z]*[ce]$`)

// scriptFileRE is an argument that names a script file rather than an option's value.
var scriptFileRE = regexp.MustCompile(`\.(?:py|pyw|js|mjs|cjs|ts|rb|pl|pm|php|lua)$`)

var (
	// stdStreamRE is a write to the terminal, which changes no file.
	stdStreamRE = regexp.MustCompile(`\b(?:sys\.std(?:out|err)(?:\.buffer)?|process\.std(?:out|err)|\$std(?:out|err)|STD(?:OUT|ERR))\.write`)
	// scriptWriteRE is a call that writes, removes or renames a file. It is narrower than
	// writeMarkerRE: over a whole script, "replace", "dumps" or a lone 'a' mean nothing.
	scriptWriteRE = regexp.MustCompile(`\b(?:open|fopen|openSync)\b[^\n]*,\s*(?:mode\s*=\s*)?['"](?:[wax][bt]?\+?|r[bt]?\+[bt]?)['"]` + // open(p, 'w')
		`|\bmode\s*=\s*['"][wax]|\.open\(\s*['"][wax]` + // Path.open('w')
		`|\.write_(?:text|bytes)\b|\.write(?:lines)?\s*\(|\bFile\.write\b|\bIO\.write\b|\bfile_put_contents\b` +
		`|\b(?:json|yaml|toml|tomlkit|pickle)\.(?:safe_)?dump\s*\(|\binplace\s*=\s*True\b|\bO_(?:WRONLY|RDWR|CREAT|TRUNC|APPEND)\b` +
		`|\b(?:writeFile|appendFile|createWriteStream|copyFile|truncate|unlink|rename|rmtree)(?:Sync)?\b|\brm(?:Sync)?\s*\(` +
		`|\b(?:os|shutil|FileUtils)\.(?:remove|unlink|rename|replace|move|copy\w*|chmod|rm\w*|mv|cp\w*)\b` +
		`|\bopen\b[^\n;]*['"]\s*>`) // perl open(F, ">", p)
	// scriptStringRE is a string literal with no blank in it, which is what a path is written
	// as. A file name inside a sentence, such as in the new text of a docs edit, is not one.
	scriptStringRE = regexp.MustCompile(`"([^"'\s\x60]+)"|'([^"'\s\x60]+)'|\x60([^"'\s\x60]*\$\{[^"'\s\x60]*)\x60`)
	scriptTokRE    = regexp.MustCompile(`[<>=(),{};|&\[\]+:]+`)
)

// interpreterAt is where the interpreter word of an argv is: first, or after `uv run` and the
// like. -1 when there is none.
func interpreterAt(w []string) int {
	if len(w) == 0 {
		return -1
	}
	if len(w) > 2 && w[1] == "run" && (runnerName(w[0]) == "uv" || runnerName(w[0]) == "poetry" || runnerName(w[0]) == "pipx") {
		for i := 2; i < len(w); i++ {
			if inlineFlags[runnerName(w[i])] != nil {
				return i
			}
		}
		return -1
	}
	if inlineFlags[runnerName(w[0])] != nil {
		return 0
	}
	return -1
}

// scriptArg reads an interpreter's arguments. script is the one given inline; file reports
// that a script file or module was named instead, so nothing it reads is code. An argument
// after an option may be that option's value (-W ignore, -r module).
func scriptArg(name string, flag *regexp.Regexp, args []string) (script string, inline, file bool) {
	next := func(i int) (string, bool) {
		if i+1 < len(args) {
			return args[i+1], true
		}
		return "", false
	}
	afterOption, ran := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
		case a == "-m" && (name == "python" || name == "pypy"):
			return "", false, true
		case strings.HasPrefix(a, "--"):
			opt, val, has := strings.Cut(a, "=")
			if opt == "--eval" || opt == "--print" {
				if !has {
					val, has = next(i)
				}
				return val, has, false
			}
			afterOption = !has
			continue
		case strings.HasPrefix(a, "-"):
			if m := flag.FindString(a); m != "" {
				if rest := a[len(m):]; rest != "" && flag != varFlagRE {
					return rest, true, false
				}
				v, ok := next(i)
				return v, ok, false
			}
			afterOption = true
			continue
		case name == "deno" && a == "eval":
			v, ok := next(i)
			return v, ok, false
		case (name == "deno" || name == "bun") && a == "run" && !ran:
			ran = true
		case !afterOption || scriptFileRE.MatchString(a):
			return "", false, true
		}
		afterOption = false
	}
	return "", false, false
}

// inlineScripts lists the script text cmd hands to an interpreter: the -c or -e argument, a
// heredoc or here-string it reads, or, when it reads a pipe, the whole command.
func inlineScripts(cmd string) []string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		if slices.ContainsFunc(tokSplitRE.Split(cmd, -1), func(t string) bool { return inlineFlags[runnerName(t)] != nil }) {
			return []string{cmd}
		}
		return nil
	}
	var out []string
	var walk func(node syntax.Node, depth int)
	walk = func(node syntax.Node, depth int) {
		piped := map[*syntax.Stmt]bool{}
		syntax.Walk(node, func(n syntax.Node) bool {
			if b, ok := n.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) {
				piped[b.Y] = true
			}
			st, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			call, ok := st.Cmd.(*syntax.CallExpr)
			if !ok {
				return true
			}
			words := make([]string, len(call.Args))
			for i, a := range call.Args {
				words[i] = wordText(a)
			}
			words = peelWrappers(words)
			var feeds []string
			for _, r := range st.Redirs {
				switch {
				case r.Word == nil:
				case (r.Op == syntax.Hdoc || r.Op == syntax.DashHdoc) && r.Hdoc != nil:
					feeds = append(feeds, heredocBody(r))
				case r.Op == syntax.WordHdoc:
					feeds = append(feeds, wordText(r.Word))
				}
			}
			// A shell's own script (bash -c, bash <<EOF) may run an interpreter.
			if len(words) > 0 && shellNames[runnerName(words[0])] && depth < maxShellDepth {
				for _, s := range append(feeds, dashC(words[1:])) {
					if inner, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(s), ""); err == nil && s != "" {
						walk(inner, depth+1)
					}
				}
				return true
			}
			var name string
			var flag *regexp.Regexp
			var args []string
			switch at := interpreterAt(words); {
			case at >= 0:
				name = runnerName(words[at])
				flag, args = inlineFlags[name], words[at+1:]
			case len(words) > 0 && dynamicWord(call.Args[len(call.Args)-len(words)]):
				flag, args = varFlagRE, words[1:]
			case len(words) > 2 && runnerName(words[0]) == "uv" && words[1] == "run" && slices.Contains(words[2:], "-"):
				name, flag = "python", inlineFlags["python"] // uv run - reads a Python script
			default:
				return true
			}
			script, inline, file := scriptArg(name, flag, args)
			switch {
			case inline:
				out = append(out, script)
				return true
			case file:
				return true // a script file or a module: its text is not here
			}
			out = append(out, feeds...)
			if len(feeds) == 0 && piped[st] {
				out = append(out, cmd)
			}
			return true
		})
	}
	walk(f, 0)
	return out
}

// dynamicWord reports whether a word is a variable, so the program it names is not fixed.
func dynamicWord(w *syntax.Word) bool {
	parts := w.Parts
	if q, ok := parts[0].(*syntax.DblQuoted); ok && len(q.Parts) > 0 {
		parts = q.Parts
	}
	_, ok := parts[0].(*syntax.ParamExp)
	return ok
}

// scriptWrites reports whether one of cmd's interpreter scripts writes and names a file
// isFile accepts. isFile also gets the script, for names that only count in its context.
func scriptWrites(cmd string, isFile func(tok, script string) bool) bool {
	budget := maxTargetScan
	for _, s := range inlineScripts(cmd) {
		body := stdStreamRE.ReplaceAllString(s, "")
		if !scriptWriteRE.MatchString(body) {
			continue
		}
		names := s
		switch t := newScriptReader(body, &budget).targets(); {
		case t.gaveUp:
		case t.known:
			if slices.ContainsFunc(t.lits, func(l string) bool { return isFile(l, s) }) {
				return true
			}
			continue
		default:
			names = commentRE.ReplaceAllString(s, "")
		}
		if namesFile(names, func(tok string) bool { return isFile(tok, s) }) {
			return true
		}
	}
	return false
}

// scriptWritesRules is scriptWrites for the PII rules file, which is blocked rather than
// asked about, so it takes more than a mention: the file's own name counts only where it is
// part of what is written to, or where that cannot be told. isRules accepts the file's path.
func scriptWritesRules(cmd string, isRules func(path string) bool) bool {
	budget := maxTargetScan
	for _, s := range inlineScripts(cmd) {
		body := stdStreamRE.ReplaceAllString(s, "")
		if !scriptWriteRE.MatchString(body) {
			continue
		}
		inDir := func(x string) bool { return strings.Contains(x, "guardrails") || strings.Contains(x, "claude-tools") }
		// named is the rule by names alone: the path, or the bare file name beside its directory.
		named := func(tok string) bool { return isRules(tok) || tok == piiRulesFile && inDir(s) }
		r := newScriptReader(body, &budget)
		t := r.targets()
		if t.gaveUp {
			if namesFile(s, named) {
				return true
			}
			continue
		}
		if slices.ContainsFunc(t.lits, isRules) {
			return true
		}
		if t.known {
			continue
		}
		// A path that carries its directory, or a target built from the parts of one.
		if namesFile(commentRE.ReplaceAllString(s, ""), func(tok string) bool { return strings.Contains(tok, "/") && isRules(tok) }) {
			return true
		}
		for _, e := range t.exprs {
			if x := r.expansion(e); inDir(x) && namesFile(x, func(tok string) bool { return path.Base(tok) == piiRulesFile || isRules(tok) }) {
				return true
			}
		}
		// A helper's parameter, or a relative name after a chdir, is not a known target.
		relative := len(t.computed) > 0 || slices.ContainsFunc(t.lits, func(l string) bool { return !strings.HasPrefix(l, "/") && !strings.HasPrefix(l, "~") })
		unfollowed := chdirRE.MatchString(body) && (relative || len(t.exprs) == 0) || slices.ContainsFunc(t.computed, r.takesParameter)
		if (unfollowed || *r.budget < 0) && namesFile(s, named) {
			return true
		}
	}
	return false
}

// namesFile reports whether one of the string literals in s holds a token match accepts.
func namesFile(s string, match func(string) bool) bool {
	seen := map[string]bool{}
	for _, m := range scriptStringRE.FindAllStringSubmatch(s, -1) {
		for _, t := range scriptTokRE.Split(m[1]+m[2]+m[3], -1) {
			if t == "" || seen[t] {
				continue
			}
			if seen[t] = true; match(t) {
				return true
			}
		}
	}
	return false
}
