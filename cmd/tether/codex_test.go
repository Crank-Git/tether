package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestHandleNewCodex(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "custom codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TETHER_CODEX", bin)
	s := &server{newRoot: root, claude: []string{"claude", "--dangerously-skip-permissions"}}
	var launched []string
	s.startFn = func(agent, dir string, argv []string) (string, error) {
		launched = append([]string{agent, dir}, argv...)
		return agent + "-test-1", nil
	}
	for _, tt := range []struct {
		name, agent, dir string
		resume           bool
		status           int
		want             []string
	}{
		{"legacy Claude", "", root, false, 200, []string{"claude", root, "claude", "--dangerously-skip-permissions"}},
		{"Codex", "codex", root, false, 200, []string{"codex", root, bin}},
		{"Codex picker", "codex", root, true, 200, []string{"codex", root, bin, "resume"}},
		{"outside root", "codex", "/", false, 400, nil},
		{"unknown agent", "other", root, false, 400, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			launched = nil
			body, _ := json.Marshal(map[string]any{"dir": tt.dir, "agent": tt.agent, "resume": tt.resume})
			w := postJSON(s.handleNew, string(body))
			if w.Code != tt.status || !slices.Equal(launched, tt.want) {
				t.Fatalf("status = %d, launch = %q, body = %s", w.Code, launched, w.Body)
			}
		})
	}
	t.Setenv("TETHER_CODEX", filepath.Join(root, "missing"))
	launched = nil
	body, _ := json.Marshal(map[string]string{"dir": root, "agent": "codex"})
	if w := postJSON(s.handleNew, string(body)); w.Code != http.StatusBadRequest || launched != nil {
		t.Fatalf("missing Codex: status = %d, launch = %q", w.Code, launched)
	}
}

func TestCodexTerminalSession(t *testing.T) {
	t.Setenv("TETHER_TMUX_SOCKET", "tether-codex-test")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Cleanup(func() { tmux("kill-server") })

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claude, err := newSession("claude", dir, []string{"/bin/cat"})
	if err != nil {
		t.Fatal(err)
	}
	codex, err := newSession("codex", dir, []string{"/bin/cat"})
	if err != nil {
		t.Fatal(err)
	}
	if claude != "claude-"+slug(dir)+"-1" || codex != "codex-"+slug(dir)+"-1" {
		t.Fatalf("Claude = %q, Codex = %q", claude, codex)
	}
	s := &server{}
	if l, ok := s.liveSessionNamed(codex); !ok || l.Cwd != dir || l.State != "running" {
		t.Fatalf("live Codex = %+v, found = %t", l, ok)
	}
	send, _ := json.Marshal(map[string]string{"name": codex, "text": "must not reach the pane"})
	if w := postJSON(s.handleSend, string(send)); w.Code != http.StatusNotFound {
		t.Fatalf("Claude send accepted for Codex: %d %s", w.Code, w.Body)
	}
	w := httptest.NewRecorder()
	s.handleChat(w, httptest.NewRequest(http.MethodGet, "/api/chat?name="+codex, nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("Claude chat accepted for Codex: %d %s", w.Code, w.Body)
	}
	if err := killSession(codex); err != nil || sessionExists(codex) || !sessionExists(claude) {
		t.Fatalf("ending Codex: %v, Codex live = %t, Claude live = %t", err, sessionExists(codex), sessionExists(claude))
	}
}
