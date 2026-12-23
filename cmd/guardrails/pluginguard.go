package main

// Plugin files (pre-tool-use, the other half of the settings-file guard). A hook or a mod
// runs on every session, so writing one changes the guards as surely as a settings file
// does. A model write asks when it targets guardrails' own installed files under a config
// directory's plugins/{cache,data}/, a mod under dev-mods/, or the hooks/ or
// .claude-plugin/ of a skills-directory plugin; and so does `claude plugin install`,
// `disable` or `uninstall`. Reading them passes. /plugin and the updater are not tool calls.

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	installAskMsg = "These are the installed files of the guardrails plugin, which runs every guard, or the record of which plugins are installed. The user confirms each change the model makes to them."
	codeAskMsg    = "Claude Code loads this as a plugin's hooks or a mod, which runs on its own and can answer permission prompts. The user confirms each such file the model writes."
	pluginCmdMsg  = "Installing, disabling or uninstalling a plugin changes which hooks and mods run. The user confirms it."
)

// compMatches reports whether a path part, which may be a glob, can name a directory
// starting with prefix.
func compMatches(comp, prefix string) bool {
	if strings.HasPrefix(comp, prefix) {
		return true
	}
	ok, _ := filepath.Match(comp, prefix)
	return ok && strings.ContainsAny(comp, secretGlobChr)
}

// underClaudeDir returns the parts of the absolute path p below the first directory named
// sub that sits right in a .claude or config directory, and whether there is one.
func underClaudeDir(p, sub, home string) (rest []string, at string, ok bool) {
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i := 1; i < len(parts); i++ {
		if parts[i] == sub && isClaudeDir(filepath.FromSlash(strings.Join(parts[:i], "/")), home) {
			return parts[i+1:], strings.Join(parts[:i+1], "/"), true
		}
	}
	return nil, "", false
}

// isGuardInstallPath reports whether p is, holds, or can glob to guardrails' installed
// plugin or its data.
func isGuardInstallPath(p, home string) bool {
	rest, at, ok := underClaudeDir(p, "plugins", home)
	switch {
	case !ok:
		return false
	case len(rest) == 0:
		return true
	case len(rest) == 1 && (compMatches(rest[0], "installed_plugins.json") || compMatches(rest[0], "known_marketplaces.json")):
		return true // which plugins are installed, and from where
	case compMatches(rest[0], "data"):
		return len(rest) == 1 || compMatches(rest[1], "guardrails")
	case !compMatches(rest[0], "cache"):
		return false
	case len(rest) == 1:
		return true
	case len(rest) == 2: // a marketplace's directory: only the one that holds guardrails
		m, _ := filepath.Glob(filepath.FromSlash(at + "/cache/" + rest[1] + "/guardrails*"))
		return len(m) > 0
	}
	return compMatches(rest[2], "guardrails")
}

// isPluginCodePath reports whether p is a mod Claude Code would load from dev-mods, or part
// of the hooks or manifest of a skills-directory plugin.
func isPluginCodePath(p, home string) bool {
	if _, _, ok := underClaudeDir(p, "dev-mods", home); ok {
		return true
	}
	rest, _, ok := underClaudeDir(p, "skills", home)
	return ok && len(rest) >= 2 && (rest[1] == "hooks" || rest[1] == ".claude-plugin")
}

// pluginVerbs are the `claude plugin` subcommands that change what runs, with their aliases.
var pluginVerbs = map[string]bool{"install": true, "i": true, "disable": true, "uninstall": true, "remove": true}

var looseClaudePluginRE = regexp.MustCompile(`(?m)(?:^|[;&|(]\s*)claude\s+plugins?\s+(?:install|i|disable|uninstall|remove)(?:\s|$)`)

// claudePluginCall reports whether cmd runs `claude plugin install|disable|uninstall`.
func claudePluginCall(cmd string) bool {
	if !strings.Contains(cmd, "plugin") {
		return false
	}
	cmds, ok := parseShell(cmd)
	if !ok {
		return looseClaudePluginRE.MatchString(cmd)
	}
	for _, c := range cmds {
		w := c.Words
		if len(w) < 3 || setupBase(w[0]) != "claude" || slices.Contains(w, "--help") || slices.Contains(w, "-h") {
			continue
		}
		var args []string
		for _, a := range w[1:] {
			if !strings.HasPrefix(a, "-") {
				args = append(args, a)
			}
		}
		if len(args) >= 2 && (args[0] == "plugin" || args[0] == "plugins") && pluginVerbs[args[1]] {
			return true
		}
	}
	return false
}

// findCopiesOut reports whether all a find segment does with what it finds is copy it
// somewhere unprotected: no -delete, and each -exec a cp, install or rsync whose destination
// isDir does not match.
func findCopiesOut(seg string, isDir func(string) bool) bool {
	toks := strings.Fields(seg)
	copies := false
	for i := 0; i < len(toks); i++ {
		switch toks[i] {
		case "-delete":
			return false
		case "-exec", "-execdir", "-ok", "-okdir":
			if i+1 >= len(toks) || !destOps[filepath.Base(toks[i+1])] || filepath.Base(toks[i+1]) == "ln" {
				return false
			}
			// {} stays: as the last argument it is the destination, and what is found is
			// overwritten. -execdir runs in the found directory, so there a relative one is too.
			inDir := strings.HasSuffix(toks[i], "dir")
			var args []string
			for i += 2; i < len(toks) && toks[i] != "+" && toks[i] != ";" && toks[i] != `\;`; i++ {
				if toks[i] != `\` {
					args = append(args, strings.Trim(toks[i], `"'`))
				}
			}
			d := destination(args)
			if d == "" || strings.Contains(d, "{}") || isDir(d) || inDir && !strings.HasPrefix(d, "/") && !strings.HasPrefix(d, "~") {
				return false
			}
			copies = true
		}
	}
	return copies
}

// protectedDirCwd reports whether the command starts inside a protected plugin directory,
// where a relative path reaches its files without naming .claude.
func protectedDirCwd(cwd, home string) bool {
	if cwd == "" {
		return false
	}
	_, _, inSkills := underClaudeDir(cwd, "skills", home) // hooks/ from a skill's own directory
	return inSkills || isGuardInstallPath(cwd, home) || isPluginCodePath(cwd, home)
}

// pluginFileToolDecision is the Edit/Write half for plugin files.
func pluginFileToolDecision(p, home string) (decision, bool) {
	switch {
	case isGuardInstallPath(p, home):
		return decision{Ask: true, Rule: "settings:guardrails-files", Msg: installAskMsg}, true
	case isPluginCodePath(p, home):
		return decision{Ask: true, Rule: "settings:plugin-code", Msg: codeAskMsg}, true
	}
	return decision{}, false
}
