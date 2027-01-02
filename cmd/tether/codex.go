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
	tty := term.IsTerminal(int(os.Stdin.Fd()))
	if len(args) == 2 && args[0] == "resume" {
		if name := liveCodexThread(args[1]); name != "" {
			if tty {
				return execAttach(name)
			}
			fmt.Println(name)
			return nil
		}
	}
	argv, err := codexPaneArgv(bin, args...)
	if err != nil {
		return err
	}
	return launchSession("codex", cwd, argv, tty)
}

func isCodexTranscript(path string) bool {
	return filepath.Dir(path) == codexLogDir() && uuidRe.MatchString(strings.TrimSuffix(filepath.Base(path), ".jsonl"))
}

func liveCodexThread(id string) string {
	if !uuidRe.MatchString(id) {
		return ""
	}
	live, err := listSessions()
	if err != nil {
		return ""
	}
	states := readStates()
	for _, pane := range live {
		if !isCodex(pane.Name) {
			continue
		}
		if st := states[pane.Name]; st.SessionID == id {
			return pane.Name
		} else if st.SessionID != "" {
			continue
		}
		// A resume is already on its way while the TUI is starting.
		argv, _ := sessionArgv(pane.Name)
		if len(argv) == 5 && argv[1] == "codex-pane" && argv[3] == "resume" && argv[4] == id {
			return pane.Name
		}
	}
	return ""
}
