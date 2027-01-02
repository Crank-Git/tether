// tether - Developed by acidvegas in Go (https://github.com/acidvegas)
// cmd/tether/codex.go

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

func isCodex(name string) bool { return strings.HasPrefix(name, "codex-") }

func codexPath() (string, error) {
	bin := os.Getenv("TETHER_CODEX")
	if bin == "" {
		bin = "codex"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("cannot run Codex (%s): %w", bin, err)
	}
	return filepath.Abs(path)
}

// cmdCodex passes arguments to Codex itself, including its native resume picker.
func cmdCodex(args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	bin, err := codexPath()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	argv, err := codexPaneArgv(bin, args...)
	if err != nil {
		return err
	}
	return launchSession("codex", cwd, argv, term.IsTerminal(int(os.Stdin.Fd())))
}

func isCodexTranscript(path string) bool {
	return filepath.Dir(path) == codexLogDir() && uuidRe.MatchString(strings.TrimSuffix(filepath.Base(path), ".jsonl"))
}
