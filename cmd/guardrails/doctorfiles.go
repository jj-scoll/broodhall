package main

// The plugin files doctor compares with the copies this binary was released with. A hook entry
// removed from hooks.json or an edited launcher switches guards off with nothing else to say so.
// When either file changes, run `go generate ./cmd/guardrails`; a test fails until you do.
//
//go:generate go test -count=1 -run TestPluginFileHashes . -args -update-plugin-hashes

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

var pluginFiles = []string{"hooks/hooks.json", "scripts/run.sh"}

func fileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// checkPluginFiles names the plugin files under root that differ from the recorded ones. It is
// meaningful only when the binary and the plugin are the same version.
func checkPluginFiles(root string) string {
	var changed []string
	for _, name := range pluginFiles {
		sum, err := fileSHA256(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || sum != pluginFileHashes[name] {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return ""
	}
	return strings.Join(changed, " and ") + " in " + root + " differ from this release: an edit, or plugin files newer than the binary. Guards may be off; update or reinstall the plugin if you did not change them."
}
