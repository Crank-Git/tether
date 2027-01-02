package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHandleNewCodex(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "custom codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TETHER_CODEX", bin)
	self, err := ownBinary()
	if err != nil {
		t.Fatal(err)
	}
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
		{"Codex", "codex", root, false, 200, []string{"codex", root, self, "codex-pane", bin}},
		{"Codex picker", "codex", root, true, 200, []string{"codex", root, self, "codex-pane", bin, "resume"}},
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
	qwen, err := newSession("qwen", dir, []string{"/bin/cat"})
	if err != nil {
		t.Fatal(err)
	}
	s := &server{}
	if list, _, err := s.live(); err != nil || len(list) != 3 {
		t.Fatalf("mixed live list = %+v, %v", list, err)
	}
	if l, ok := s.liveSessionNamed(codex); !ok || l.Cwd != dir || l.State != "running" {
		t.Fatalf("live Codex = %+v, found = %t", l, ok)
	}
	send, _ := json.Marshal(map[string]string{"name": codex, "text": "must not reach the pane"})
	if w := postJSON(s.handleSend, string(send)); w.Code != http.StatusConflict {
		t.Fatalf("send accepted for unbridged Codex: %d %s", w.Code, w.Body)
	}
	w := httptest.NewRecorder()
	s.handleChat(w, httptest.NewRequest(http.MethodGet, "/api/chat?name="+codex, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Open the terminal") {
		t.Fatalf("missing terminal guidance for Codex: %d %s", w.Code, w.Body)
	}
	// The browser must get the current thread ID even if its live list was cached
	// before Codex finished starting or resuming.
	const thread = "01234567-aaaa-4aaa-8aaa-123456789abc"
	bridge := codexBridge{name: codex, ctx: t.Context(), cwd: dir, calls: map[string]string{}}
	reply := func(method, id, result string) {
		t.Helper()
		bridge.calls[id] = method
		var m codexWire
		if err := json.Unmarshal([]byte(`{"id":`+id+`,`+result+`}`), &m); err != nil {
			t.Fatal(err)
		}
		bridge.observe(m)
	}
	const locked = `"error":{"code":-32600,"message":"thread ` + thread + ` already has an active writer"}`
	reply("thread/start", "1", locked)
	reply("thread/resume", "2", `"error":{"message":"thread not found"}`)
	if bridge.resume != nil {
		t.Fatal("unrelated error offered retry")
	}
	reply("thread/resume", "3", locked)
	w = httptest.NewRecorder()
	s.handleChat(w, httptest.NewRequest(http.MethodGet, "/api/chat?name="+codex, nil))
	var chat struct {
		State, Notice string
		Prompt        *Prompt
	}
	if err := json.Unmarshal(w.Body.Bytes(), &chat); err != nil || chat.State != "waiting" || chat.Notice != "" || chat.Prompt == nil || len(chat.Prompt.Options) != 2 {
		t.Fatalf("missing resume choices: %s", w.Body)
	}
	reply("thread/resume", "4", locked)
	if bridge.resume.Key == chat.Prompt.Key {
		t.Fatal("retry reused the previous prompt")
	}
	for _, action := range []codexAction{
		{Kind: "send", Text: "must not reach the pane"},
		{Kind: "prompt", Key: chat.Prompt.Key, N: 1},
		{Kind: "prompt", Key: bridge.resume.Key, N: 3},
		{Kind: "prompt", Key: bridge.resume.Key, N: 2}, // cat isn't showing the retry screen
	} {
		if _, err := bridge.action(action, nil); err == nil {
			t.Fatalf("accepted %+v on the wrong screen", action)
		}
	}
	reply("thread/resume", "5", `"result":{"thread":{"id":"`+thread+`"}}`)
	if st := readStates()[codex]; st.State != "idle" || st.CodexPrompt != nil {
		t.Fatalf("resume did not clear the lock: %+v", st)
	}
	bridge.message("user", "first", "a resumed message")
	bridge.saveState()
	w = httptest.NewRecorder()
	s.handleChat(w, httptest.NewRequest(http.MethodGet, "/api/chat?name="+codex, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"transcript":"`+thread+`"`) {
		t.Fatalf("fresh Codex transcript missing from chat: %d %s", w.Code, w.Body)
	}
	if got := liveCodexThread(thread); got != codex {
		t.Fatalf("resume for %s should reuse %s, got %s", thread, codex, got)
	}

	bridge.recordCompleted(codexItem{Type: "agentMessage", Text: "Progress update."})
	bridge.recordCompleted(codexItem{Type: "agentMessage", Text: "Final reply."})
	w = httptest.NewRecorder()
	s.handleSpeech(w, httptest.NewRequest(http.MethodGet, "/api/speech?name="+codex, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"text":"Final reply."`) {
		t.Fatalf("unexpected Codex speech: %d %s", w.Code, w.Body)
	}

	if err := killSession(codex); err != nil || sessionExists(codex) || !sessionExists(claude) || !sessionExists(qwen) {
		t.Fatalf("ending Codex: %v, Codex live = %t, Claude live = %t", err, sessionExists(codex), sessionExists(claude))
	}
}

func TestCodexSettings(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var up bytes.Buffer
	const id = "11111111-aaaa-4aaa-8aaa-123456789abc"
	b := &codexBridge{name: "codex-test-1", up: &up, calls: map[string]string{"1": "thread/resume"}, waiters: map[string]chan codexWire{}}
	b.observe(codexWire{ID: json.RawMessage("1"), Result: json.RawMessage(`{
		"thread":{"id":"` + id + `","cwd":"/work"}, "model":"first", "reasoningEffort":"low",
		"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly"}}`)})
	if st := readStates()[b.name]; st.CodexModel != "first" || st.CodexEffort != "low" || st.CodexMode != "readonly" {
		t.Fatalf("resume settings: %+v", st)
	}
	b.observe(codexWire{Method: "thread/settings/updated", Params: json.RawMessage(`{
		"threadId":"` + id + `","threadSettings":{"model":"second","effort":"high","approvalPolicy":"on-request",
		"approvalsReviewer":"auto_review","activePermissionProfile":{"id":":workspace"}}}`)})
	b.observe(codexWire{Method: "thread/settings/updated", Params: json.RawMessage(`{"threadId":"other","threadSettings":{"model":"other"}}`)})
	if st := readStates()[b.name]; st.CodexModel != "second" || st.CodexEffort != "high" || st.CodexMode != "review" {
		t.Fatalf("updated settings: %+v", st)
	}
	if err := json.Unmarshal([]byte(`[{"model":"first","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]`), &b.models); err != nil {
		t.Fatal(err)
	}
	for _, a := range []codexAction{
		{Kind: "mode", ThreadID: "old", Mode: "workspace"},
		{Kind: "mode", ThreadID: id, Mode: "bypass"},
		{Kind: "mode", ThreadID: id, Mode: "full"},
		{Kind: "model", ThreadID: id, Model: "unknown", Effort: "low"},
		{Kind: "model", ThreadID: id, Model: "first", Effort: "high"},
	} {
		if _, err := b.action(a, nil); err == nil || up.Len() != 0 {
			t.Fatalf("accepted invalid action: %+v", a)
		}
	}
	for _, a := range []codexAction{
		{Kind: "model", ThreadID: id, Model: "first", Effort: "low"},
		{Kind: "mode", ThreadID: id, Mode: "full", Confirmed: true},
	} {
		if wait, err := b.action(a, nil); err != nil || !wait {
			t.Fatalf("settings request: wait=%v err=%v", wait, err)
		}
	}
	if !strings.Contains(up.String(), `"method":"thread/settings/update","params":{"effort":"low","model":"first","threadId":"`+id+`"}`) ||
		!strings.Contains(up.String(), `"approvalPolicy":"never","approvalsReviewer":"user","permissions":":danger-full-access","threadId":"`+id+`"`) {
		t.Fatalf("wrong settings requests: %s", &up)
	}
}

func TestCodexBridgeKeepsMainThreadAndScopesApproval(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var up bytes.Buffer
	b := &codexBridge{name: "codex-test-1", up: &up, calls: map[string]string{}, waiters: map[string]chan codexWire{}}
	const thread = "11111111-aaaa-4aaa-8aaa-123456789abc"
	const titleThread = "22222222-aaaa-4aaa-8aaa-123456789abc"
	fromApp := func(data string) {
		t.Helper()
		var m codexWire
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatal(err)
		}
		b.observe(m)
	}
	for _, request := range []string{
		`{"id":1,"method":"thread/start"}`,
		`{"id":2,"method":"thread/start","params":{"ephemeral":true}}`,
	} {
		if err := b.fromTUI([]byte(request)); err != nil {
			t.Fatal(err)
		}
	}
	fromApp(`{"id":1,"result":{"thread":{"id":"` + thread + `","cwd":"/work"}}}`)
	fromApp(`{"id":2,"result":{"thread":{"id":"` + titleThread + `","ephemeral":true}}}`)
	fromApp(`{"method":"item/completed","params":{"threadId":"` + titleThread + `","item":{"type":"agentMessage","text":"private title-generation reply"}}}`)
	fromApp(`{"method":"turn/started","params":{"threadId":"` + thread + `","turn":{"id":"turn-1"}}}`)
	fromApp(`{"method":"item/completed","params":{"threadId":"` + thread + `","item":{"type":"userMessage","id":"user-1","content":[{"type":"text","text":"request a test approval"}]}}}`)
	fromApp(`{"id":9,"method":"item/commandExecution/requestApproval","params":{"threadId":"` + thread + `","turnId":"turn-1","itemId":"cmd","command":"printf test","availableDecisions":["accept","cancel"]}}`)
	st := readStates()[b.name]
	if st.SessionID != thread || st.State != "waiting" || st.CodexPrompt == nil || len(st.CodexPrompt.Options) != 2 {
		t.Fatalf("bad live state: %+v", st)
	}
	if _, err := b.action(codexAction{Kind: "send", Text: "should not answer approval"}, nil); err == nil {
		t.Fatal("message accepted while approval is waiting")
	}
	if _, err := b.action(codexAction{Kind: "prompt", Key: "stale", N: 1}, nil); err == nil {
		t.Fatal("stale approval accepted")
	}
	if _, err := b.action(codexAction{Kind: "prompt", Key: st.CodexPrompt.Key, N: 2}, nil); err != nil {
		t.Fatal(err)
	}
	if want := `{"id":9,"result":{"decision":"cancel"}}`; !strings.Contains(up.String(), want) {
		t.Fatalf("wire did not cancel the scoped request: %s", &up)
	}
	if _, err := b.action(codexAction{Kind: "prompt", Key: st.CodexPrompt.Key, N: 1}, nil); err == nil {
		t.Fatal("answered approval accepted again")
	}
	fromApp(`{"method":"serverRequest/resolved","params":{"threadId":"` + thread + `","requestId":9}}`)
	fromApp(`{"method":"item/completed","params":{"threadId":"` + thread + `","item":{"type":"agentMessage","text":"Cancelled."}}}`)
	fromApp(`{"method":"turn/completed","params":{"threadId":"` + thread + `","turn":{"id":"turn-1","status":"completed"}}}`)
	events, _, err := readChat(codexLogPath(thread), -1)
	if err != nil || len(events) != 2 || events[0].Text != "request a test approval" || events[1].Text != "Cancelled." {
		t.Fatalf("unexpected transcript: %+v, %v", events, err)
	}
	if st := readStates()[b.name]; st.State != "idle" || st.CodexPrompt != nil {
		t.Fatalf("approval did not clear: %+v", st)
	}
}
