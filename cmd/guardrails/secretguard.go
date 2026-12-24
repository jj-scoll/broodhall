package main

// Secret-file guard (pre-tool-use). The protected files are secretPathsDefault, the Claude
// credentials in each config directory (claudeConfigDirs), the PII key, project files by name
// (.env, *.tfvars, *.pem, ... in any directory), plus the
// lines of ~/.config/guardrails/secret-paths and ~/.config/claude-tools/secret-paths (a path or
// glob per line, ~ allowed, # comments). Each list adds to the defaults and is protected
// itself. Claude sees the
// contents masked:
//
//   - Bash: a plain reader of a protected file (cat, head, tail, grep, rg, sed -n 'Np',
//     jq ., yq .), or a recursive grep/rg of a directory holding one, is rewritten to
//     `guardrails redact --secrets -- <reader ...>`. Only flags that print whole lines
//     pass, because key-name masking needs the key on the line. A recursive grep/rg/git grep
//     of a directory that holds a file protected by name only runs under `--by-file`, which
//     masks the lines whose file name is protected. Metadata commands (ls,
//     stat, test, wc, ...) pass. Any other command naming a protected file asks: base64,
//     xxd, cp or python would get past the mask. So does a protected path anywhere else in
//     the text (bash -c, python -c, X=path), and a secret-shaped value in the command.
//   - Read: blocked, pointing at cat. Edit/Write: ask.
//
// Like the PII rules guard this is a speed bump, not a wall: the model runs as the user, and a
// script written earlier or a path built from variables gets past it.

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jj-scoll/broodhall/cmd/guardrails/secretfiles"
	"mvdan.cc/sh/v3/syntax"
)

// secretPathsDefault is the fixed part of the list. secretPaths adds the Claude credentials in
// each config directory and the PII key under XDG_STATE_HOME. ~/.config/mark.toml is the
// config of mark (github.com/kovetskiy/mark, Markdown to Confluence), which holds an
// Atlassian API token in plain text. No broodhall code reads it; it stays as a well-known
// tool's credentials file, like gh's hosts.yml.
var secretPathsDefault = secretfiles.Paths

// secretNamesDefault are file names protected in any directory (filepath.Match on the base
// name), and secretNamesSkip the templates among them that hold no secret. Only the defaults
// use names: the lines of a secret-paths file stay absolute paths. The lists live in
// cmd/guardrails/secretfiles so the memory daemon shares them.
var (
	secretNamesDefault = secretfiles.Names
	secretNamesSkip    = secretfiles.Skip
)

// secretNamed reports whether a file's base name is one of secretNamesDefault.
func secretNamed(base string) bool { return secretfiles.Named(base) }

// namedSecret is secretNamed for the file at p: a committed .mcp.json counts only when it
// holds a credential, or when an unknown cd leaves open which file p is.
func (g *secretGuard) namedSecret(p string) bool {
	base := filepath.Base(p)
	return secretNamed(base) && (base != mcpConfigName || g.lost || holdsCredential(p))
}

const secretMaskNote = "pre-tool-use masked this read of a protected secret file (`guardrails redact --secrets`): " +
	"token shapes show as [kind:tag] and values under secret-looking keys as [secret:tag]; equal values share a tag. " +
	"The real values stay in the file: run the tool that uses it rather than copying values."

var (
	secretMeta    = map[string]bool{"ls": true, "stat": true, "test": true, "[": true, "wc": true, "du": true, "file": true, "realpath": true, "readlink": true, "dirname": true, "basename": true}
	sedPrintRE    = regexp.MustCompile(`^(?:\d+|\$|/[^/\n]*/)(?:,(?:\d+|\$|/[^/\n]*/))?p$`)
	headTailOK    = regexp.MustCompile(`^(?:-\d+|-n\d*|-q|-v|--lines(?:=.*)?|--quiet|--silent|--verbose)$`)
	jqFlagsOK     = map[string]bool{"-c": true, "-r": true, "-S": true, "-M": true, "-P": true, "--tab": true, "--compact-output": true, "--raw-output": true, "--sort-keys": true, "--monochrome-output": true, "--no-colors": true, "--prettyPrint": true}
	findRunsRE    = regexp.MustCompile(`^-(?:exec|execdir|ok|okdir|delete|fprint|fprint0|fprintf|fls)$`)
	secretGlobChr = "*?["
)

// secretPaths is every protected path pattern, absolute and cleaned.
func secretPaths(home, xdg string) []string {
	ps := append([]string{}, secretPathsDefault...)
	for _, d := range claudeConfigDirs(home) {
		ps = append(ps, filepath.Join(d, ".credentials.json"), filepath.Join(d, ".claude.json"))
	}
	if st := os.Getenv("XDG_STATE_HOME"); st != "" { // where redact keeps the key (stateBase)
		ps = append(ps, userPaths(st, "pii-key")...)
	}
	if base := configBase(xdg, home); base != "" {
		for _, list := range userPaths(base, "secret-paths") {
			ps = append(ps, list)
			if b, err := os.ReadFile(list); err == nil {
				for _, l := range strings.Split(string(b), "\n") {
					if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
						ps = append(ps, l)
					}
				}
			}
		}
	}
	var out []string
	for _, p := range ps {
		if p = filepath.Clean(expandHome(p, home)); filepath.IsAbs(p) { // a relative line names no one file
			out = append(out, p)
		}
	}
	return out
}

type secretGuard struct {
	home, cwd string
	self      string   // the guardrails binary whose wrapper counts as masked ("" for none)
	paths     []string // as written, then with symlinks resolved

	// Set by scan: the command, the files it writes, and whether a cd it makes is unknown.
	cmd     string
	written map[string]bool
	lost    bool
	opaque  bool // the command may change what its words or rg mean

	deadline time.Time // of the walks, set by the first
}

func newSecretGuard(home, xdg, cwd string) *secretGuard {
	g := &secretGuard{home: home, cwd: cwd}
	ps := secretPaths(home, xdg)
	for _, p := range ps {
		dir, base := filepath.Split(p)
		g.paths = append(g.paths, filepath.Join(resolveForCompare(dir, "/"), base))
	}
	g.paths = append(ps, g.paths...)
	return g
}

// files is what a path word may name: ~, $HOME and $CLAUDE_CONFIG_DIR expanded, made absolute, globs expanded
// (dot files only for a dotted pattern, as the shell does). Nil when it holds other
// expansions.
func (g *secretGuard) files(w string) []string {
	w = expandHome(expandPathVars(w, g.home), g.home)
	if w == "" || strings.ContainsAny(w, "$`") {
		return nil
	}
	if !filepath.IsAbs(w) {
		w = filepath.Join(g.cwd, w)
	}
	w = filepath.Clean(w)
	if !strings.ContainsAny(w, secretGlobChr) {
		return []string{w}
	}
	ms, _ := filepath.Glob(w)
	out := []string{w}
	for _, m := range ms {
		if !strings.HasPrefix(filepath.Base(m), ".") || strings.HasPrefix(filepath.Base(w), ".") {
			out = append(out, m)
		}
	}
	return out
}

// protected reports whether word names a protected file; under reports whether it names a
// directory holding one.
func (g *secretGuard) protected(word string) (file, under bool) {
	for _, f := range g.files(word) {
		for _, c := range []string{f, resolveForCompare(f, "/")} {
			for _, p := range g.paths {
				ok, _ := filepath.Match(p, c)
				file = file || ok
				// A ~/.claude* dir that does not exist yet is not in g.paths.
				file = file || g.namedSecret(c)
				base := filepath.Base(c)
				file = file || (base == ".credentials.json" || base == ".claude.json") && isClaudeConfigDir(filepath.Dir(c), g.home)
				under = under || strings.HasPrefix(p, strings.TrimSuffix(c, "/")+"/")
			}
		}
	}
	return file, under
}

// ownWrapper reports whether words are the command secretRewrite emits: this very binary,
// `redact --secrets --`, then a reader whose flags the mask accepts. Another binary, another
// flag or a non-reader is judged as if the wrapper were not there. A pipeline stage after the
// wrapper, or a command chained to it, is a statement of its own and is scanned on its own.
func (g *secretGuard) ownWrapper(words []string) bool {
	if g.self == "" || len(words) < 5 || words[0] != g.self || words[1] != "redact" || words[2] != "--secrets" || words[3] != "--" {
		return false
	}
	name := path.Base(words[4])
	return secretReaders[name] && readerOK(name, words[5:])
}

// readerOK reports whether a reader's flags keep each output line whole, key included.
func readerOK(name string, args []string) bool {
	var plain []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			plain = append(plain, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			plain = append(plain, a)
			continue
		}
		short := !strings.HasPrefix(a, "--")
		switch name {
		case "cat":
			if !short || strings.Trim(a[1:], "nbsu") != "" {
				return false
			}
		case "head", "tail":
			if !headTailOK.MatchString(a) {
				return false
			}
			if a == "-n" || a == "--lines" {
				i++
			}
		case "grep", "rg":
			bad := "of"
			if name == "rg" {
				bad = "ofrp"
			}
			for _, p := range []string{"--only-matching", "--file", "--color=always", "--colour=always", "--json", "--replace", "--pretty", "--pre"} {
				if !short && strings.HasPrefix(a, p) {
					return false
				}
			}
			if short && strings.ContainsAny(shortLetters(name, a), bad) {
				return false
			}
		case "sed":
			if a != "-n" && a != "--quiet" && a != "--silent" && a != "-E" && a != "-r" {
				return false
			}
		case "jq", "yq":
			if !jqFlagsOK[a] {
				return false
			}
		}
	}
	switch name {
	case "sed":
		return len(plain) > 0 && sedPrintRE.MatchString(plain[0]) && (slices.Contains(args, "-n") || slices.Contains(args, "--quiet") || slices.Contains(args, "--silent"))
	case "yq":
		if len(plain) > 0 && (plain[0] == "e" || plain[0] == "eval") {
			plain = plain[1:]
		}
		fallthrough
	case "jq":
		return len(plain) > 0 && plain[0] == "."
	}
	return true
}

// The walk of searchHoldsNamed stops after searchWalkCap entries, or searchWalkDirCap
// directories (each costs a read of its own), and reports "holds one" (fail closed: the search
// is masked), so the answer depends on the tree and not on how busy the machine is.
// searchWalkBudget, shared by all walks of one command, is only a backstop for a filesystem
// that stalls: it is far above what the caps cost, and it is the longest the walks can hold up
// a command. searchWalkNow is the clock, replaced in tests.
const (
	searchWalkCap    = 20000
	searchWalkDirCap = 5000
)

var (
	searchWalkBudget = 10 * time.Second
	searchWalkNow    = time.Now
	// searchWalkSkip are dependency, vendor and tool-cache directories: large, rarely hold
	// a project's own .env, and a hit there is a third party's file. A .env inside one is
	// not masked by name.
	searchWalkSkip = map[string]bool{".git": true, "node_modules": true, "vendor": true, ".direnv": true, ".terraform": true, ".venv": true}
)

// searchHoldsNamed reports whether a recursive search can open a file protected by name
// (.env, *.tfvars, ...) in the trees it searches: the directories among its path operands,
// or the cwd when it names none (rg, git grep, grep -r) or one that cannot be resolved. Plain
// rg skips hidden files, so for it those count only where an ignore rule or a setting
// reveals them, and only when every word of the call is known. Only searches that can print such a file are wrapped, so an ordinary search
// keeps its output (and rtk's compression of it) as typed.
func (g *secretGuard) searchHoldsNamed(name string, args []string, gitGrep, known bool) bool {
	paths, hidden, ok := searchArgs(name, args)
	var roots []string
	cwd := false
	if !ok { // unreadable flags: every directory word, and the cwd as well
		paths, cwd = args, true
	}
	for _, w := range paths {
		if gitGrep || strings.HasPrefix(w, "-") {
			continue
		}
		fs := g.files(w)
		// Under a setting such as dotglob a glob also takes the hidden files beside its matches.
		cwd = cwd || len(fs) == 0 || strings.ContainsAny(w, secretGlobChr) && shellStateRE.MatchString(g.cmd)
		for i, f := range fs {
			fi, err := os.Stat(f)
			switch {
			case err == nil && fi.IsDir():
				roots = append(roots, f)
			case err != nil && i == 0 && len(fs) == 1:
				cwd = true
			}
		}
	}
	if len(roots) == 0 || cwd {
		roots = append(roots, g.cwd)
	}
	visibleOnly := name == "rg" && !gitGrep && known && ok && !hidden && !g.rgOpensHidden(args)
	for _, r := range roots {
		k := walkKey{r, visibleOnly}
		found, seen := searchWalkMemo[k]
		if !seen {
			found = g.walkHoldsNamed(k)
		}
		if found {
			return true
		}
	}
	return false
}

type walkKey struct {
	root        string
	visibleOnly bool // hidden files and directories are skipped unless an ignore rule reveals them
}

// searchWalkMemo remembers each walk for the life of the process: pre-tool-use scans a
// command twice (the rule, then the rewrite) and the answer cannot change in between, so the
// budget is paid once per call. Tests reset it.
var searchWalkMemo = map[walkKey]bool{}

// walkHoldsNamed walks k.root within the entry cap and the time backstop and memoizes the answer.
func (g *secretGuard) walkHoldsNamed(k walkKey) bool {
	n, dirs, found := 0, 0, false
	if g.deadline.IsZero() {
		g.deadline = searchWalkNow().Add(searchWalkBudget)
	}
	var reveals []string
	if k.visibleOnly {
		for d := filepath.Dir(k.root); ; d = filepath.Dir(d) {
			reveals = append(reveals, whitelisted(d)...)
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	filepath.WalkDir(k.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			dirs++
		}
		if n++; n > searchWalkCap || dirs > searchWalkDirCap || n%16 == 0 && searchWalkNow().After(g.deadline) {
			found = true
			return filepath.SkipAll
		}
		skipped := k.visibleOnly && p != k.root && strings.HasPrefix(d.Name(), ".") && !revealed(reveals, d.Name())
		switch {
		case d.IsDir() && (skipped || searchWalkSkip[d.Name()]):
			return filepath.SkipDir
		case d.IsDir():
			if k.visibleOnly {
				reveals = append(reveals, whitelisted(p)...)
			}
		case !skipped && secretNamed(d.Name()) && (d.Name() != mcpConfigName || holdsCredential(p)):
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	searchWalkMemo[k] = found
	return found
}

// namesFiles reports whether a grep or rg prints the file name on every line (path:text), as
// by-file masking reads it: not with -h/--no-filename/-I, rg --heading (the name is its own
// line), or -Z/-0/--null (a NUL replaces the colon).
func namesFiles(name string, args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if slices.Contains([]string{"--no-filename", "--heading", "--null", "--null-data"}, a) {
			return false
		}
		bad := "hZz"
		if name == "rg" {
			bad = "I0"
		}
		if strings.ContainsAny(shortLetters(name, a), bad) && !strings.HasPrefix(a, "--") {
			return false
		}
	}
	return true
}

// grepValueFlags are the short grep and rg flags that take a value: in a cluster, the
// letters after one are its value.
var grepValueFlags = map[string]string{"grep": "efmABCdD", "rg": "efgmMrtTjABCE"}

// shortLetters is the flags of a short cluster (-rn) up to and including the first one that
// takes a value, "" for anything else.
func shortLetters(name, a string) string {
	if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") {
		return ""
	}
	if i := strings.IndexAny(a[1:], grepValueFlags[name]); i >= 0 {
		return a[1 : i+2]
	}
	return a[1:]
}

// printsNoLines: grep or rg printing file names, counts or nothing (rg -L follows links).
func printsNoLines(name string, args []string) bool {
	quiet := "lcq"
	if name == "grep" {
		quiet = "lcqL"
	}
	return slices.ContainsFunc(args, func(a string) bool {
		return strings.ContainsAny(shortLetters(name, a), quiet) ||
			slices.Contains([]string{"--files-with-matches", "--files-without-match", "--count", "--count-matches", "--files", "--quiet", "--silent"}, a)
	})
}

var secretReaders = map[string]bool{"cat": true, "head": true, "tail": true, "grep": true, "rg": true, "sed": true, "jq": true, "yq": true}

// secretScan is the Bash analysis: wrap holds the offsets of readers to run under redact,
// ask the command that must be confirmed ("" when none).
type secretScan struct {
	wrap []int
	// byFile holds the offsets of recursive searches of a directory that no listed path is
	// under: they run under `redact --secrets --by-file`, which masks the lines that name a
	// protected file by its name (.env, *.tfvars, ...).
	byFile []int
	from   map[int]int // where the rtk before a wrapped reader starts: the mask replaces it
	ask    string
}

func (g *secretGuard) scan(cmd string) secretScan {
	var s secretScan
	g.cmd, g.written, g.lost, g.deadline = cmd, map[string]bool{}, false, time.Time{}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		if g.unaccounted(cmd, nil) {
			s.ask = "text"
		}
		return s
	}
	g.opaque = opaqueState(cmd, f)
	var covered [][2]int
	cover := func(n syntax.Node) { covered = append(covered, [2]int{int(n.Pos().Offset()), int(n.End().Offset())}) }
	askOnce := func(name string) {
		if s.ask == "" {
			s.ask = name
		}
	}
	// T=$(...): output captured into a variable is used, not shown.
	// Variables holding a captured secret are tainted: they may feed a consumer, never a
	// command that shows or copies them (G2).
	var captured [][2]int
	tainted := map[string]bool{}
	piped := map[*syntax.Stmt]bool{} // statements fed by the previous stage of a pipe
	used := usedOutput(f)
	syntax.Walk(f, func(n syntax.Node) bool {
		if b, ok := n.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) {
			piped[b.Y] = true
		}
		if as, ok := n.(*syntax.Assign); ok && as.Value != nil && as.Name != nil {
			for _, p := range as.Value.Parts {
				if dq, ok := p.(*syntax.DblQuoted); ok && len(dq.Parts) == 1 {
					p = dq.Parts[0]
				}
				if cs, ok := p.(*syntax.CmdSubst); ok {
					captured = append(captured, [2]int{int(cs.Pos().Offset()), int(cs.End().Offset())})
					if g.unaccounted(cmd[cs.Pos().Offset():cs.End().Offset()], nil) {
						tainted[as.Name.Value] = true
					}
				}
			}
			if usesVar(as.Value, tainted) {
				tainted[as.Name.Value] = true
			}
		}
		return true
	})
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		var in, out bool
		input := stmtInput{piped: piped[st]}
		shown := false // output goes to a file, not the capturing variable
		for _, r := range st.Redirs {
			if r.Word == nil {
				continue
			}
			switch r.Op {
			case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
				shown = shown || wordText(r.Word) != "/dev/null"
				g.wrote(wordText(r.Word))
			case syntax.RdrIn:
				if r.N == nil || r.N.Value == "0" {
					input.redirect = wordText(r.Word)
					input.unknown = !g.knownWord("", r.Word)
				}
			case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
				if r.N == nil || r.N.Value == "0" {
					input.redirect = stdinText
				}
			}
			if file, _ := g.protected(wordText(r.Word)); file {
				if r.Op == syntax.RdrIn {
					in = true
				} else {
					out = true
				}
			}
		}
		if !shown && slices.ContainsFunc(captured, func(c [2]int) bool {
			return int(st.Pos().Offset()) >= c[0] && int(st.End().Offset()) <= c[1]
		}) {
			cover(st)
			return true
		}
		ce, _ := st.Cmd.(*syntax.CallExpr)
		var words []string
		var args []*syntax.Word // words and args start at the command that runs
		skip := 0
		if ce != nil && len(ce.Args) > 0 {
			for _, a := range ce.Args {
				words = append(words, wordText(a))
			}
			skip = runnerWords(words)
			words, args = words[skip:], ce.Args[skip:]
		}
		if len(tainted) > 0 && len(args) > 0 && displayCmds[path.Base(words[0])] {
			shows := slices.ContainsFunc(args[1:], func(a *syntax.Word) bool { return usesVar(a, tainted) })
			for _, r := range st.Redirs {
				shows = shows || r.Hdoc != nil && usesVar(r.Hdoc, tainted) || r.Op == syntax.WordHdoc && usesVar(r.Word, tainted)
			}
			if shows {
				askOnce("capture")
			}
		}
		if len(args) == 0 {
			if in || out {
				askOnce("redirect")
			}
			return true
		}
		name := path.Base(words[0])
		if name == "tee" {
			for _, w := range words[1:] {
				g.wrote(w)
			}
		}
		var file, under bool
		keys := identityArgs(words)
		for i, w := range words[1:] {
			if keys[i+1] {
				cover(args[i+1])
				continue
			}
			if path.Base(w) == mcpConfigName {
				// Names handed on to be read: which file that is cannot be told.
				if used[st] && (name == "find" || name == "fd" || name == "fdfind") {
					file = true
					continue
				}
				if namesOnly(name, words[1:], i) {
					continue
				}
			}
			f, u := g.protected(w)
			file, under = file || f, under || u
		}
		if name == "git" {
			file = g.gitFile(words[1:], file)
		}
		// git grep searches the tracked tree: recursive without a flag.
		reader, rargs := name, words[1:]
		if i := gitGrepAt(words); i > 0 {
			reader, rargs = "grep", words[i+1:]
		}
		gitGrep := reader != name
		recursive := gitGrep || name == "rg" || name == "grep" && slices.ContainsFunc(words[1:], func(a string) bool {
			return a == "--recursive" || a == "--dereference-recursive" || strings.ContainsAny(shortLetters("grep", a), "rR")
		})
		known := !g.opaque && !g.lost && !input.unknown && g.knownCall(reader, args[1:])
		if recursive && !gitGrep && known && g.searchConfined(name, words[1:], g.ownStdin(input)) {
			recursive = false
		}
		switch {
		case out:
			askOnce(name)
		case g.ownWrapper(words):
			cover(st) // already masked: not wrapped again, not asked
		case name == "cd" || name == "pushd" || name == "popd":
			fs := g.files(words[len(words)-1])
			if len(words) > 1 && len(fs) == 1 {
				g.cwd = fs[0]
			}
			if fi, err := os.Stat(g.cwd); name == "popd" || len(words) == 1 || len(fs) != 1 || err != nil || !fi.IsDir() {
				g.lost = true
			}
			cover(st)
		case secretMeta[name], (name == "grep" || name == "rg") && printsNoLines(name, words[1:]):
			cover(st)
		case file || in || under && recursive:
			if secretReaders[reader] && readerOK(reader, rargs) && !(gitGrep && opensPager(rargs)) {
				at := int(args[0].Pos().Offset())
				s.wrap = append(s.wrap, at)
				if skip == 1 { // rtk cannot run the mask, so the plain command does
					if s.from == nil {
						s.from = map[int]int{}
					}
					s.from[at] = int(ce.Args[0].Pos().Offset())
				}
				cover(st)
			} else {
				askOnce(name)
			}
		case recursive && skip == 0 && (!gitGrep || words[1] == "grep") && (reader == "grep" || reader == "rg") && readerOK(reader, rargs) && namesFiles(reader, rargs) && g.searchHoldsNamed(reader, rargs, gitGrep, known):
			s.byFile = append(s.byFile, int(args[0].Pos().Offset()))
			cover(st)
		case under && name == "find" && slices.ContainsFunc(words[1:], findRunsRE.MatchString):
			askOnce(name)
		}
		return true
	})
	if s.ask == "" && g.unaccounted(cmd, covered) {
		s.ask = "text"
	}
	return s
}

// rtkSame are the commands `rtk NAME` runs as NAME itself. Others are rtk's own (read, json) or
// run a further command (test, err, summary, run), so they are judged as rtk.
var rtkSame = map[string]bool{"ls": true, "wc": true, "grep": true, "rg": true, "find": true, "git": true, "stat": true, "du": true,
	"cat": true, "head": true, "tail": true, "sed": true, "jq": true}

var timeoutRE = regexp.MustCompile(`^[0-9.]+[smhd]?$`)

// runnerWords is how many leading words only run the rest: rtk, `rtk proxy`, `rtk bypass` and
// `timeout N`, without options.
func runnerWords(words []string) int {
	n := 0
	for {
		w := words[n:]
		switch {
		case len(w) > 2 && w[0] == "rtk" && (w[1] == "proxy" || w[1] == "bypass") && !strings.HasPrefix(w[2], "-"):
			n += 2
		case len(w) > 1 && w[0] == "rtk" && n == 0 && rtkSame[w[1]]:
			return 1
		case len(w) > 2 && w[0] == "timeout" && timeoutRE.MatchString(w[1]) && !strings.HasPrefix(w[2], "-"):
			n += 2
		default:
			return n
		}
	}
}

// gitGrepAt is the index of "grep" in a git grep call, after git's own options; 0 if it is not one.
func gitGrepAt(words []string) int {
	if path.Base(words[0]) != "git" {
		return 0
	}
	for i := 1; i < len(words); i++ {
		switch words[i] {
		case "grep":
			return i
		case "-C":
			i++
		case "--no-pager":
		default:
			return 0
		}
	}
	return 0
}

// opensPager reports whether git grep hands the matching files to a program (-O, -Oless).
func opensPager(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return strings.HasPrefix(a, "--open") || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "O")
	})
}

// nameFilters only reorder, count or pick lines, so names piped into them stay names.
var nameFilters = map[string]bool{"wc": true, "sort": true, "uniq": true, "head": true, "tail": true, "grep": true, "rg": true}

// usedOutput is the statements whose output something else may act on: substituted, written
// to a file, in a function, or piped into more than a filter of lines.
func usedOutput(f *syntax.File) map[*syntax.Stmt]bool {
	used := map[*syntax.Stmt]bool{}
	mark := func(n syntax.Node) {
		syntax.Walk(n, func(n syntax.Node) bool {
			if s, ok := n.(*syntax.Stmt); ok {
				used[s] = true
			}
			return true
		})
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			mark(n)
		case *syntax.ProcSubst:
			mark(n)
		case *syntax.FuncDecl:
			mark(n.Body)
		case *syntax.BinaryCmd:
			c, ok := n.Y.Cmd.(*syntax.CallExpr)
			if (n.Op == syntax.Pipe || n.Op == syntax.PipeAll) && !(ok && len(c.Args) > 0 && nameFilters[path.Base(wordText(c.Args[0]))]) {
				mark(n.X)
			}
		case *syntax.Stmt:
			if slices.ContainsFunc(n.Redirs, keepsOutput) {
				mark(n)
			}
		}
		return true
	})
	return used
}

// keepsOutput reports whether a redirect saves standard output to a file.
func keepsOutput(r *syntax.Redirect) bool {
	switch r.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll:
		return (r.N == nil || r.N.Value == "1") && wordText(r.Word) != "/dev/null"
	}
	return false
}

// namesOnly reports whether args[i] names a file without the command showing it: what find
// matches by name (when it runs nothing), and the server list claude is started with.
func namesOnly(name string, args []string, i int) bool {
	if i == 0 {
		return false
	}
	switch name {
	case "find":
		return (args[i-1] == "-name" || args[i-1] == "-iname") && !slices.ContainsFunc(args, findRunsRE.MatchString)
	case "claude":
		return args[i-1] == "--mcp-config"
	}
	return false
}

// wrote records a file the command writes, so a later search of it is one of a named file.
func (g *secretGuard) wrote(w string) {
	if fs := g.files(w); len(fs) == 1 {
		g.written[fs[0]] = true
	}
}

// gitFile corrects the "a protected file is among the words" answer for git: show and
// cat-file also name one as REV:path, and the subcommands that print no file content do not
// read .mcp.json, which projects commit.
func (g *secretGuard) gitFile(args []string, file bool) bool {
	sub, rest := "", args
	for i := 0; i < len(args) && sub == ""; i++ {
		switch a := args[i]; {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree":
			i++
		case !strings.HasPrefix(a, "-"):
			sub, rest = a, args[i+1:]
		}
	}
	switch sub {
	case "show", "cat-file":
		for _, w := range rest {
			if _, p, ok := strings.Cut(w, ":"); ok && !strings.HasPrefix(w, "-") {
				f, _ := g.protected(p)
				file = file || f
			}
		}
	case "add", "status", "rm", "mv", "check-ignore", "ls-files":
		if hasShort(rest, 'v', "") || hasShort(rest, 'p', "") || hasArg(rest, "--verbose", "--patch") {
			return file // prints the changed lines
		}
		return slices.ContainsFunc(rest, func(w string) bool {
			f, _ := g.protected(w)
			return f && path.Base(w) != ".mcp.json"
		})
	}
	return file
}

// displayCmds show or copy their arguments or stdin: a captured secret must not reach them.
var displayCmds = map[string]bool{"echo": true, "printf": true, "tee": true, "cat": true, "print": true, "dd": true, "sponge": true}

// usesVar reports whether w expands one of the named variables.
func usesVar(w *syntax.Word, names map[string]bool) bool {
	found := false
	syntax.Walk(w, func(n syntax.Node) bool {
		if pe, ok := n.(*syntax.ParamExp); ok && pe.Param != nil && names[pe.Param.Value] {
			found = true
		}
		return !found
	})
	return found
}

// unaccounted reports whether cmd spells a protected path (as written, from ~, $HOME or
// $CLAUDE_CONFIG_DIR;
// a glob up to its first wildcard) outside the covered byte ranges.
func (g *secretGuard) unaccounted(cmd string, covered [][2]int) bool {
	cfg := claudeConfigEnv(g.home)
	for _, p := range g.paths {
		forms := []string{p}
		if rest, ok := strings.CutPrefix(p, g.home+"/"); ok && g.home != "" {
			forms = append(forms, "~/"+rest, "$HOME/"+rest, "${HOME}/"+rest)
		}
		if rest, ok := strings.CutPrefix(p, cfg+"/"); ok && cfg != "" {
			forms = append(forms, "$CLAUDE_CONFIG_DIR/"+rest, "${CLAUDE_CONFIG_DIR}/"+rest)
		}
		for _, n := range forms {
			exact := true
			if i := strings.IndexAny(n, secretGlobChr); i >= 0 {
				n, exact = n[:i], false
			}
			for off := 0; ; {
				i := strings.Index(cmd[off:], n)
				if i < 0 {
					break
				}
				at, end := off+i, off+i+len(n)
				off = at + 1
				if exact && end < len(cmd) && strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-", rune(cmd[end])) {
					continue
				}
				inside := false
				for _, c := range covered {
					inside = inside || at >= c[0] && end <= c[1]
				}
				if !inside {
					return true
				}
			}
		}
	}
	return false
}

func secretAsk(rule, why string) decision {
	return decision{Ask: true, Rule: rule, Msg: "ASK: " + why + " Confirm with the user before running it."}
}

// sshValueFlags are the options of the ssh family that take a value, by their letter.
var sshValueFlags = map[string]string{"ssh": "BbcDEeFIiJLlmOoPpQRSWw", "scp": "cDFiJloPSX", "sftp": "BbcDFiJloPRSsX"}

// identityArgs is the indexes of words that hand an ssh client the key to log in with: -i FILE,
// -iFILE and -o IdentityFile=FILE. The client uses the key and shows none of it. Only options
// before the first operand count: later words are files to copy or the remote command.
func identityArgs(words []string) map[int]bool {
	at := len(words) - len(peelWrappers(words))
	if at >= len(words) {
		return nil
	}
	valued, ok := sshValueFlags[path.Base(words[at])]
	if !ok {
		return nil
	}
	keys := map[int]bool{}
	for i := at + 1; i < len(words); i++ {
		w := words[i]
		if len(w) < 2 || w[0] != '-' || w == "--" {
			break
		}
		j := strings.IndexAny(w[1:], valued)
		if j < 0 {
			continue // switches only
		}
		flag, value, in := w[1+j], w[2+j:], i
		if value == "" {
			if i++; i == len(words) {
				break
			}
			value, in = words[i], i
		}
		name, _, _ := strings.Cut(value, "=")
		if flag == 'i' || flag == 'o' && strings.EqualFold(name, "IdentityFile") {
			keys[in] = true
		}
	}
	return keys
}

// withoutFileText is cmd with the bodies of `cat > FILE <<EOF` blanked. That is the Write
// tool's job done in Bash, and Write does not ask about the text it is given. A body that
// expands anything stays, and so does one that goes to a device or that cat prints.
func withoutFileText(cmd string) string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		return cmd
	}
	out := []byte(cmd)
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok {
			return true
		}
		ce, _ := st.Cmd.(*syntax.CallExpr)
		if ce == nil || len(ce.Args) != 1 || wordText(ce.Args[0]) != "cat" {
			return true
		}
		toFile := false
		var body *syntax.Word
		for _, r := range st.Redirs {
			switch r.Op {
			case syntax.Hdoc, syntax.DashHdoc:
				body = r.Hdoc
			case syntax.RdrOut, syntax.AppOut, syntax.RdrClob:
				if r.N == nil || r.N.Value == "1" {
					toFile = !strings.HasPrefix(path.Clean(wordText(r.Word)), "/dev/")
				}
			}
		}
		if !toFile || body == nil || slices.ContainsFunc(body.Parts, func(p syntax.WordPart) bool {
			_, lit := p.(*syntax.Lit)
			return !lit
		}) {
			return true
		}
		for i := body.Pos().Offset(); i < body.End().Offset(); i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
		return true
	})
	return string(out)
}

// secretFileRule is the decide() half: ask, the mask note, or nothing.
func secretFileRule(env *guardEnv, cmd string) decision {
	m := scanSecrets(cmd)
	if len(m) > 0 {
		m = scanSecrets(withoutFileText(cmd))
	}
	if len(m) > 0 {
		return secretAsk("secret-arg:"+strings.ToLower(strings.ReplaceAll(m[0].Pattern, " ", "-")),
			"the command holds a secret-shaped value ("+m[0].Pattern+" "+m[0].Redacted+"). Prefer a file or variable the tool reads itself.")
	}
	g := newSecretGuard(env.Home, env.XDGConfig, env.Cwd)
	g.self = env.Self
	s := g.scan(cmd)
	switch {
	case s.ask == "capture":
		return secretAsk("secret-file:capture", "a secret read from a protected file is captured into a variable that "+
			"this command then echoes, prints or writes out, which defeats the mask. Pass the variable to the tool that uses it "+
			`(PGPASSWORD=$T psql, curl -H "Authorization: $T"); to show or copy the value on purpose, ask the user first.`)
	case s.ask != "":
		return secretAsk("secret-file:"+s.ask, "it reads or writes a protected secret file in a way the mask cannot cover. "+
			"Plain cat, head, tail, grep, rg, sed -n 'Np' and jq . reads are masked; ls, stat, test and wc pass; "+
			`a value the command only passes to the tool that uses it can be captured, T=$(sed -n 's/^password = "\(.*\)"$/\1/p' FILE), `+
			"but only the user can approve showing or copying it.")
	case len(s.wrap)+len(s.byFile) > 0:
		return decision{Rule: "secret-file:mask", Context: secretMaskNote}
	}
	return decision{}
}

// secretRewrite runs every masked reader in cmd under `self redact --secrets --`.
func secretRewrite(env *guardEnv, cmd, self string) (string, bool) {
	g := newSecretGuard(env.Home, env.XDGConfig, env.Cwd)
	g.self = self
	s := g.scan(cmd)
	if s.ask != "" || len(s.wrap)+len(s.byFile) == 0 {
		return "", false
	}
	qself, err := syntax.Quote(self, syntax.LangBash)
	if err != nil {
		return "", false
	}
	type ins struct {
		at     int
		byFile bool
	}
	var all []ins
	for _, at := range s.wrap {
		all = append(all, ins{at, false})
	}
	for _, at := range s.byFile {
		all = append(all, ins{at, true})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at > all[j].at })
	for _, w := range all {
		mode := " redact --secrets -- "
		if w.byFile {
			mode = " redact --secrets --by-file -- "
		}
		from := w.at
		if f, ok := s.from[w.at]; ok {
			from = f
		}
		cmd = cmd[:from] + qself + mode + cmd[w.at:]
	}
	return cmd, true
}

// secretFileToolDecision is the non-Bash half: Read of a protected file is blocked, edits ask.
func secretFileToolDecision(tool string, input map[string]any, cwd, home, xdg string) (decision, bool) {
	p, _ := input["file_path"].(string)
	if p == "" {
		p, _ = input["notebook_path"].(string)
	}
	if p == "" {
		return decision{}, false
	}
	if file, _ := newSecretGuard(home, xdg, cwd).protected(p); !file {
		return decision{}, false
	}
	switch tool {
	case "Read":
		return decision{Exit: 2, Rule: "secret-file:Read", Msg: "BLOCKED: " + p + " is a protected secret file. Read it in Bash with `cat " + p +
			"`: pre-tool-use masks its values."}, true
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return secretAsk("secret-file:"+tool, p+" is a protected secret file."), true
	}
	return decision{}, false
}
