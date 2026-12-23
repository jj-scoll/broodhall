package main

// What a grep or rg call can read, for the secret-file guard: only the files it names or its
// stdin (nothing to look for), or a directory tree, and whether plain rg's habit of skipping
// hidden files holds in that tree. Anything this file cannot tell is taken to reach the tree
// and its hidden files.

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Whether rg's skipping of hidden files, or the reading of named files only, can be relied on
// depends on every word reaching the tool as written. The shell turns a variable, a command
// substitution, a brace or a dotted glob into words this guard cannot see, which may be a
// hidden file or a flag.

// shellStateRE are the settings that change what a word expands to, or what rg opens.
var shellStateRE = regexp.MustCompile(`(?i)dot_?glob|glob_?dots|GLOBIGNORE|RIPGREP_CONFIG_PATH`)

// stateCmds run code or change settings that a later rg in the same command obeys.
var stateCmds = map[string]bool{"source": true, ".": true, "eval": true, "alias": true, "shopt": true, "setopt": true, "emulate": true}

// opaqueState reports whether the command may change what its grep and rg calls do: a
// sourced or evaluated file, an alias, a function, or a glob or rg setting.
func opaqueState(cmd string, f *syntax.File) bool {
	found := shellStateRE.MatchString(cmd)
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.FuncDecl:
			found = true
		case *syntax.DeclClause: // export $(cat vars) may set anything
			for _, a := range n.Args {
				if a.Name == nil && a.Value != nil {
					_, ok := literalArg(a.Value)
					found = found || !ok
				}
			}
		case *syntax.CallExpr:
			for i, a := range n.Args {
				w := wordText(a)
				found = found || stateCmds[w]
				if i > 0 || w != "command" && w != "builtin" {
					break
				}
			}
		}
		return !found
	})
	return found
}

// knownCall reports whether every argument of a grep or rg reaches it as written. A quoted
// expansion right after -e or --regexp is one word that can only be a pattern.
func (g *secretGuard) knownCall(name string, args []*syntax.Word) bool {
	for i, w := range args {
		if g.knownWord(name, w) || i > 0 && quotedWord(w) && !slices.ContainsFunc(args[:i], func(a *syntax.Word) bool { return wordText(a) == "--" }) && (wordText(args[i-1]) == "-e" || wordText(args[i-1]) == "--regexp") {
			continue
		}
		return false
	}
	return true
}

// quotedWord reports whether w is one double-quoted string that the shell cannot split.
func quotedWord(w *syntax.Word) bool {
	if len(w.Parts) != 1 {
		return false
	}
	q, ok := w.Parts[0].(*syntax.DblQuoted)
	if !ok {
		return false
	}
	one := true
	syntax.Walk(q, func(n syntax.Node) bool {
		if p, ok := n.(*syntax.ParamExp); ok {
			one = one && p.Index == nil && p.Param != nil && p.Param.Value != "@"
		}
		return one
	})
	return one
}

// knownWord reports whether w can be read as written: literal text, or a glob that can name
// neither a hidden file nor a file that rg would take as a flag opening one.
func (g *secretGuard) knownWord(name string, w *syntax.Word) bool {
	glob := false
	for _, p := range w.Parts {
		switch p := p.(type) {
		case *syntax.Lit:
			if strings.Contains(p.Value, `\`) || p.Value != "{}" && strings.Contains(p.Value, "{") {
				return false
			}
			glob = glob || strings.ContainsAny(p.Value, secretGlobChr)
		case *syntax.SglQuoted:
			if p.Dollar {
				return false
			}
		case *syntax.DblQuoted:
			if p.Dollar || slices.ContainsFunc(p.Parts, func(p syntax.WordPart) bool { _, lit := p.(*syntax.Lit); return !lit }) {
				return false
			}
		default:
			return false
		}
	}
	text := wordText(w)
	if strings.HasPrefix(text, "~") && text != "~" && !strings.HasPrefix(text, "~/") {
		return false
	}
	if !glob {
		return true
	}
	for _, seg := range strings.Split(text, "/") {
		if strings.ContainsAny(seg, secretGlobChr) && (seg[0] == '.' || seg[0] == '[') {
			return false
		}
	}
	if !strings.ContainsAny(text[:1], secretGlobChr) {
		return true
	}
	first, _, _ := strings.Cut(text, "/")
	matches, _ := filepath.Glob(filepath.Join(g.cwd, first))
	return !slices.ContainsFunc(matches, func(m string) bool {
		base := filepath.Base(m)
		_, hidden, ok := searchArgs(name, []string{base})
		return strings.HasPrefix(base, "-") && (hidden || !ok)
	})
}

// searchFlags are the flags searchArgs knows, per tool: short and long ones that take no
// value, and those that take one. A flag in neither makes the operands unreadable.
var searchFlags = map[string]struct {
	short, shortValued string
	long, longValued   map[string]bool
}{
	"rg": {
		short: ".abcFHhiIlLnNopPqsSuUvVwxz0", shortValued: "ABCEefgjMmrtTd",
		long: wordSet("hidden line-number ignore-case smart-case case-sensitive fixed-strings word-regexp line-regexp invert-match " +
			"count count-matches files files-with-matches files-without-match only-matching heading with-filename multiline " +
			"multiline-dotall pcre2 follow trim column vimgrep quiet stats text binary null null-data crlf unrestricted " +
			"sort-files search-zip passthru passthrough byte-offset include-zero max-columns-preview one-file-system " +
			"block-buffered line-buffered mmap json pretty"),
		longValued: wordSet("after-context before-context context regexp file glob iglob type type-not type-add type-clear " +
			"max-count max-depth maxdepth max-filesize max-columns color colors sort sortr threads replace encoding engine " +
			"context-separator field-context-separator field-match-separator path-separator pre pre-glob ignore-file " +
			"dfa-size-limit regex-size-limit hostname-bin hyperlink-format"),
	},
	"grep": {
		short: "abcEFGhHiIlLnoPqrRsTUvVwxyzZ0123456789", shortValued: "efmABCdD",
		long: wordSet("recursive dereference-recursive line-number ignore-case no-ignore-case fixed-strings extended-regexp " +
			"basic-regexp perl-regexp word-regexp line-regexp invert-match count files-with-matches files-without-match quiet " +
			"silent no-messages with-filename no-filename only-matching text null null-data color colour byte-offset " +
			"initial-tab line-buffered"),
		longValued: wordSet("regexp file max-count after-context before-context context include exclude exclude-dir " +
			"exclude-from directories devices label binary-files group-separator"),
	},
}

// searchArgs reads the arguments of a grep or rg: the path operands, and whether a flag lets
// rg open hidden files (--hidden, -uu, and any -g or -t, which override the hidden filter for
// what they match). ok is false when a flag it does not know hides where the operands are.
func searchArgs(name string, args []string) (paths []string, hidden, ok bool) {
	flags, ok := searchFlags[name]
	if !ok {
		return nil, true, false
	}
	var pos []string
	pattern, unrestricted, stdinTaken := false, 0, false
	see := func(flag, value string) {
		switch flag {
		case "e", "regexp":
			pattern = true
		case "f", "file": // patterns read from stdin leave the search to the tree
			pattern = true
			stdinTaken = stdinTaken || value == "-" || value == "/dev/stdin"
		case ".", "t", "hidden", "type", "type-add", "ignore-file":
			hidden = true
		case "u", "unrestricted": // the first only drops ignore files; the second opens hidden files
			unrestricted++
			hidden = hidden || unrestricted > 1
		case "g", "glob", "iglob":
			hidden = hidden || !strings.HasPrefix(value, "!")
		}
	}
	next := func(i *int) string {
		if *i+1 < len(args) {
			*i++
			return args[*i]
		}
		return ""
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case a == "-" || !strings.HasPrefix(a, "-"):
			pos = append(pos, a)
		case strings.HasPrefix(a, "--"):
			long, value, inline := strings.Cut(a[2:], "=")
			switch {
			case flags.longValued[long]:
				if !inline {
					value = next(&i)
				}
			case flags.long[long], name == "rg" && strings.HasPrefix(long, "no-"):
			default:
				return nil, true, false
			}
			see(long, value)
		default:
			for j := 1; j < len(a); j++ {
				c := a[j : j+1]
				if strings.Contains(flags.shortValued, c) {
					value := a[j+1:]
					if value == "" {
						value = next(&i)
					}
					see(c, value)
					break
				}
				if !strings.Contains(flags.short, c) {
					return nil, true, false
				}
				see(c, "")
			}
		}
	}
	if !pattern && len(pos) > 0 {
		pos = pos[1:]
	}
	if stdinTaken && len(pos) == 0 {
		pos = []string{"."}
	}
	return pos, hidden, true
}

// searchConfined reports whether a grep -r or rg call reads only the files it names, or, for
// rg with no path, its own stdin.
func (g *secretGuard) searchConfined(name string, args []string, stdin bool) bool {
	paths, _, ok := searchArgs(name, args)
	if !ok {
		return false
	}
	if len(paths) == 0 {
		return name == "rg" && stdin // grep -r searches the cwd even when stdin is a pipe
	}
	return !slices.ContainsFunc(paths, func(p string) bool { return p != "-" && !g.isFileOperand(p) })
}

// isFileOperand reports whether the path word can only name regular files: one that exists,
// one this command writes by redirect or tee before the search, or a glob matching files only.
func (g *secretGuard) isFileOperand(p string) bool {
	fs := g.files(p)
	if len(fs) == 0 || g.lost && !filepath.IsAbs(expandHome(expandPathVars(p, g.home), g.home)) {
		return false
	}
	regular := func(f string) bool { fi, err := os.Stat(f); return err == nil && fi.Mode().IsRegular() }
	if regular(fs[0]) {
		return true
	}
	if !strings.ContainsAny(p, secretGlobChr) {
		_, err := os.Stat(fs[0])
		return os.IsNotExist(err) && g.written[fs[0]]
	}
	// "**" recurses in zsh and not in filepath.Glob, so its matches are unknown.
	return !strings.Contains(p, "**") && len(fs) > 1 && !slices.ContainsFunc(fs[1:], func(f string) bool { return !regular(f) })
}

// ownStdin reports whether st reads a pipe, heredoc, here-string or file on stdin. An input
// redirect wins over the pipe: </dev/null leaves rg searching the cwd.
func (g *secretGuard) ownStdin(st stmtInput) bool {
	if st.redirect == "" {
		return st.piped
	}
	if st.redirect == stdinText {
		return true
	}
	fs := g.files(st.redirect)
	if len(fs) != 1 {
		return false
	}
	fi, err := os.Stat(fs[0])
	return err == nil && fi.Mode().IsRegular()
}

// stmtInput is what feeds one statement: a pipe, and its last redirect of stdin (a file
// word, or stdinText for a heredoc or here-string).
type stmtInput struct {
	piped    bool
	redirect string
	unknown  bool // the redirect's file word cannot be read as written
}

const stdinText = "<<"

// rgOpensHidden reports whether ripgrep's own settings may make this call open hidden files:
// a config file named by RIPGREP_CONFIG_PATH (one the command sets itself is not read, so it
// counts). A shell alias that adds --hidden is not seen.
func (g *secretGuard) rgOpensHidden(args []string) bool {
	if slices.Contains(args, "--no-config") {
		return false
	}
	if strings.Contains(g.cmd, "RIPGREP_CONFIG_PATH") {
		return true
	}
	p := os.Getenv("RIPGREP_CONFIG_PATH")
	if p == "" {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	_, hidden, ok := searchArgs("rg", lines)
	return hidden || !ok
}

// ignoreFiles hold the rules rg reads; a "!" line in one also lets it open a hidden file.
var ignoreFiles = []string{".gitignore", ".ignore", ".rgignore", filepath.Join(".git", "info", "exclude")}

// whitelisted is the last path segment of every "!" line of dir's ignore files.
func whitelisted(dir string) []string {
	var out []string
	for _, name := range ignoreFiles {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
			continue
		}
		b, _ := os.ReadFile(p)
		for _, l := range strings.Split(string(b), "\n") {
			if pat, ok := strings.CutPrefix(strings.TrimSpace(l), "!"); ok {
				out = append(out, filepath.Base(pat))
			}
		}
	}
	return out
}

// revealed reports whether one of the whitelist patterns may match name. Braces and escapes,
// which filepath.Match reads differently from rg, count as a match.
func revealed(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		ok, err := filepath.Match(p, name)
		return ok || err != nil || strings.ContainsAny(p, `{\`)
	})
}
