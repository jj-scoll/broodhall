package main

import (
	"path"
	"strings"
)

// publicRepoRule asks before `gh repo edit --visibility public`. No option turns it off.
func publicRepoRule(cmd string) decision {
	cmds, ok := parseShell(cmd)
	if !ok {
		return decision{}
	}
	for _, c := range cmds {
		w := peelWrappers(c.Words)
		if len(w) < 4 || path.Base(w[0]) != "gh" || w[1] != "repo" || w[2] != "edit" {
			continue
		}
		for i, a := range w[3:] {
			if strings.EqualFold(a, "--visibility=public") || a == "--visibility" && i+4 < len(w) && strings.EqualFold(w[i+4], "public") {
				return decision{Ask: true, Rule: "gh-public",
					Msg: "ASK: gh repo edit --visibility public lets anyone read and copy the repository and its history. Confirm with the user before running it."}
			}
		}
	}
	return decision{}
}
