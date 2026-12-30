// tether - Developed by acidvegas in Go (https://github.com/acidvegas)
// cmd/tether/qwen.go

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"
)

// Qwen Code sessions, named qwen-<dir>-<n>. Qwen Code runs the same hooks as Claude Code, so `tether hook`
// takes both. Its transcripts say the same things in other words, so each line is turned into the one
// Claude Code would have written (fromQwen) and whatever reads transcripts works for both. Its screens
// differ, so those are read here. Measured on Qwen Code 0.34.0.

func isQwen(name string) bool { return strings.HasPrefix(name, "qwen-") }

// agentName is who a session's messages are from.
func agentName(name string) string {
	if isQwen(name) {
		return "Qwen"
	}
	return "Claude"
}

// qwenPath finds the qwen binary.
func qwenPath() (string, error) {
	if p := os.Getenv("TETHER_QWEN"); p != "" {
		return p, nil
	}
	p, err := exec.LookPath("qwen")
	if err != nil {
		return "", errors.New("qwen not found in PATH")
	}
	return p, nil
}

// argvAgent is the first part of the name of a session that runs argv.
func argvAgent(argv []string) string {
	if p, err := qwenPath(); err == nil && len(argv) > 0 && argv[0] == p {
		return "qwen"
	}
	return "claude"
}

// cmdQwen starts Qwen Code in a new session, or runs it as it is for its commands and one-off prompts
// (both start with a word), in a pipe, inside a tether session, and with TETHER=0.
func cmdQwen(args []string) error {
	qwen, err := qwenPath()
	if err != nil {
		return err
	}
	tty := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	oneShot := len(args) > 0 && !strings.HasPrefix(args[0], "-") || slices.ContainsFunc(args, func(a string) bool {
		return slices.Contains([]string{"-p", "--prompt", "-v", "--version", "-h", "--help", "-l", "--list-extensions", "--acp"}, a)
	})
	if !tty || oneShot || os.Getenv("TETHER_SESSION") != "" || os.Getenv("TETHER") == "0" {
		return syscall.Exec(qwen, append([]string{"qwen"}, args...), os.Environ())
	}
	return runSession(append([]string{qwen}, args...), args)
}

// qwenArgv is the command line of a Qwen Code session started from the web UI.
func (s *server) qwenArgv(args ...string) ([]string, error) {
	qwen, err := qwenPath()
	if err != nil {
		return nil, err
	}
	argv := []string{qwen}
	if slices.Contains(s.claude, "--dangerously-skip-permissions") {
		argv = append(argv, "--yolo")
	}
	return append(argv, args...), nil
}

// claudeOnly refuses a request about a Qwen Code session: what it does works Claude Code's own screens
// and options, or asks Claude about the chat.
func claudeOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if r.Method == http.MethodPost {
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
			if err != nil {
				httpError(w, errors.New("bad request"), http.StatusBadRequest)
				return
			}
			var req struct {
				Name string `json:"name"`
			}
			json.Unmarshal(data, &req)
			name, r.Body = req.Name, io.NopCloser(bytes.NewReader(data))
		}
		if isQwen(name) {
			httpError(w, errors.New("tether can't do this in a Qwen Code session"), http.StatusConflict)
			return
		}
		next(w, r)
	}
}

// ---------- hooks ----------

const qwenDefaultsEnv = "QWEN_CODE_SYSTEM_DEFAULTS_PATH"

func qwenDir() string { return filepath.Join(stateDir(), "qwen") }

// writeQwenDefaults writes a session's settings file and returns its path. It gives Qwen Code the hooks,
// and lets it read what you upload to the session. Qwen Code adds these to your own settings.json, so
// that file stays as it is. The file stands in for the machine's system defaults, so what those say is kept.
func writeQwenDefaults(name string) (string, error) {
	uploads := filepath.Join(uploadsDir(), name)
	if err := os.MkdirAll(uploads, 0o700); err != nil {
		return "", err
	}
	system := os.Getenv(qwenDefaultsEnv)
	if system == "" || filepath.Dir(system) == qwenDir() { // another session's: tether was started in it
		system = "/etc/qwen-code/system-defaults.json"
		if runtime.GOOS == "darwin" {
			system = "/Library/Application Support/QwenCode/system-defaults.json"
		}
	}
	settings := map[string]any{}
	if data, err := os.ReadFile(system); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return "", fmt.Errorf("%s can't be read: %w", system, err)
		}
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	hook := map[string]any{"type": "command", "command": shQuote(thisBin()) + " hook"}
	for _, ev := range hookEvents {
		list, _ := hooks[ev].([]any)
		hooks[ev] = append(list, map[string]any{"hooks": []any{hook}})
	}
	settings["hooks"] = hooks
	context, _ := settings["context"].(map[string]any)
	if context == nil {
		context = map[string]any{}
	}
	dirs, _ := context["includeDirectories"].([]any)
	context["includeDirectories"] = append(dirs, uploads)
	settings["context"] = context
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(qwenDir(), name+".json")
	return path, writeAtomic(path, data)
}

// ---------- transcripts ----------

// qwenProjectsDir holds a folder per project, with its transcripts in chats/<session>.jsonl.
func qwenProjectsDir() string {
	for _, env := range []string{"QWEN_RUNTIME_DIR", "QWEN_HOME"} {
		if d := os.Getenv(env); d != "" {
			return filepath.Join(d, "projects")
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".qwen", "projects")
}

func isQwenTranscript(path string) bool {
	chats := filepath.Dir(path)
	return filepath.Base(chats) == "chats" && filepath.Dir(filepath.Dir(chats)) == qwenProjectsDir()
}

// transcriptPaths lists the transcripts of both, with a file name that can have a *.
func transcriptPaths(file string) []string {
	paths, _ := filepath.Glob(filepath.Join(projectsDir(), "*", file))
	qwen, _ := filepath.Glob(filepath.Join(qwenProjectsDir(), "*", "chats", file))
	return append(paths, qwen...)
}

// claudeLines returns what turns a line of this transcript into Claude Code's form.
func claudeLines(path string) func(line []byte) []byte {
	if isQwenTranscript(path) {
		return fromQwen
	}
	return func(line []byte) []byte { return line }
}

// qwenTools are Qwen Code's tools by the names Claude Code has for them. Their inputs are the same.
var qwenTools = map[string]string{
	"ask_user_question": "AskUserQuestion", "edit": "Edit", "exit_plan_mode": "ExitPlanMode", "glob": "Glob", "grep_search": "Grep", "read_file": "Read",
	"run_shell_command": "Bash", "skill": "Skill", "todo_write": "TodoWrite", "web_fetch": "WebFetch", "web_search": "WebSearch", "write_file": "Write",
}

func claudeTool(name string) string {
	if t, ok := qwenTools[name]; ok {
		return t
	}
	return name
}

// fromQwen turns a line of a Qwen Code transcript into the one Claude Code would have written, or nil for
// one the chat has no use for. It leaves out the message's id, which /rewind would need.
func fromQwen(line []byte) []byte {
	if bytes.Contains(line, []byte(`"subtype":"ui_telemetry"`)) { // most of the file
		return nil
	}
	var l struct {
		Type      string          `json:"type"`
		Subtype   string          `json:"subtype"`
		Timestamp string          `json:"timestamp"`
		Cwd       string          `json:"cwd"`
		UUID      string          `json:"uuid"`
		Payload   json.RawMessage `json:"systemPayload"`
		Message   struct {
			Parts []struct {
				Text    string `json:"text"`
				Thought bool   `json:"thought"`
				Call    *struct {
					ID   string          `json:"id"`
					Name string          `json:"name"`
					Args json.RawMessage `json:"args"`
				} `json:"functionCall"`
				Response *struct {
					ID       string `json:"id"`
					Response struct {
						Output json.RawMessage `json:"output"`
						Error  json.RawMessage `json:"error"`
					} `json:"response"`
				} `json:"functionResponse"`
			} `json:"parts"`
		} `json:"message"`
		Usage *struct {
			In     int64 `json:"promptTokenCount"`
			Cached int64 `json:"cachedContentTokenCount"`
			Out    int64 `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
		Result struct {
			Status string `json:"status"`
			Ran    string `json:"executionStatus"` // not_started for one you didn't allow
		} `json:"toolCallResult"`
	}
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	type obj map[string]any
	out := obj{"type": l.Type, "timestamp": l.Timestamp, "cwd": l.Cwd}
	content := []obj{}
	switch {
	case l.Type == "system" && l.Subtype == "custom_title":
		var p struct {
			Title  string `json:"customTitle"`
			Source string `json:"titleSource"`
		}
		json.Unmarshal(l.Payload, &p)
		out["type"], out["customTitle"] = "custom-title", p.Title
		if p.Source == "auto" {
			out["type"], out["aiTitle"] = "ai-title", p.Title
		}
	case l.Type == "system" && l.Subtype == "chat_compression":
		out["subtype"] = "compact_boundary"
	case l.Type == "user" && (l.Subtype == "" || l.Subtype == "mid_turn_user_message"): // the others are notices of its own
		for _, p := range l.Message.Parts {
			if strings.TrimSpace(p.Text) == "--- Content from referenced files ---" { // the rest is what your @files say
				break
			}
			content = append(content, obj{"type": "text", "text": strings.ReplaceAll(qwenPastes(p.Text), "@"+uploadsDir(), uploadsDir())}) // see qwenMessage
		}
	case l.Type == "tool_result":
		out["type"] = "user"
		for _, p := range l.Message.Parts {
			if p.Response == nil {
				continue
			}
			text := p.Response.Response.Output
			if text == nil {
				text = p.Response.Response.Error
			}
			var s string
			if json.Unmarshal(text, &s) != nil {
				s = string(text)
			}
			content = append(content, obj{"type": "tool_result", "tool_use_id": p.Response.ID, "content": s, "is_error": l.Result.Status != "success"})
		}
		if l.Result.Status == "cancelled" && l.Result.Ran != "not_started" {
			content = append(content, obj{"type": "text", "text": "[Request interrupted by user]"})
		}
	case l.Type == "assistant":
		for _, p := range l.Message.Parts {
			switch {
			case p.Call != nil:
				var in struct {
					Plan string `json:"plan"`
				}
				if p.Call.Name == "exit_plan_mode" && json.Unmarshal(p.Call.Args, &in) == nil { // Claude Code has it in a file by now
					content = append(content, obj{"type": "text", "text": in.Plan})
				}
				content = append(content, obj{"type": "tool_use", "id": p.Call.ID, "name": claudeTool(p.Call.Name), "input": p.Call.Args})
			case p.Thought:
				content = append(content, obj{"type": "thinking", "thinking": p.Text})
			default:
				content = append(content, obj{"type": "text", "text": p.Text})
			}
		}
	default:
		return nil
	}
	if out["type"] == "user" || out["type"] == "assistant" {
		msg := obj{"role": out["type"], "content": content}
		if u := l.Usage; u != nil {
			msg["id"] = l.UUID
			msg["usage"] = obj{"input_tokens": u.In - u.Cached, "cache_read_input_tokens": u.Cached, "output_tokens": u.Out}
		}
		out["message"] = msg
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	return data
}

var qwenPasteRe = regexp.MustCompile(`(?s)<clipboard-paste>\n(.*?)\n</clipboard-paste>`)

// qwenPastes gives the long pastes in a message Claude Code's tags, and leaves out the note on them that
// Qwen Code puts under the message for the model.
func qwenPastes(text string) string {
	note := strings.LastIndex(text, "Each block delimited by <clipboard-paste> markers")
	if note < 0 {
		return text
	}
	return strings.TrimSpace(strings.ReplaceAll(qwenPasteRe.ReplaceAllString(text[:note], "<pasted_content id=\"\">\n$1\n</pasted_content>"), `\\`, `\`))
}

// qwenContext is the context window use of a session, from its transcript's last reply.
func qwenContext(path string) *Context {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > tailBytes {
		f.Seek(-tailBytes, io.SeekEnd)
	}
	var c *Context
	eachLine(f, func(line []byte) bool {
		var l struct {
			Size  int64 `json:"contextWindowSize"`
			Usage struct {
				In int64 `json:"promptTokenCount"`
			} `json:"usageMetadata"`
		}
		if bytes.Contains(line, []byte(`"contextWindowSize"`)) && json.Unmarshal(line, &l) == nil && l.Size > 0 && l.Usage.In > 0 {
			c = &Context{Tokens: l.Usage.In, Size: l.Size}
		}
		return true
	})
	return c
}

// ---------- screens ----------

var (
	qwenBoxRe      = regexp.MustCompile(`^\s*[>*!]( .*)$`)
	qwenActivityRe = regexp.MustCompile(`^\s*\S+\s+(.*?)\s*\((\d+[smh][^·)]*?)\s*·[^)]*\)\s*$`)
	qwenCheckRe    = regexp.MustCompile(`\[[ ✓]\] (\d+\.)`)
)

// qwenLine takes the scroll bar off a line of Qwen Code's screen. It shows for a moment after new output.
func qwenLine(line string) string { return strings.TrimRight(line, " │█") }

// qwenBox returns what's in Qwen Code's message box, the line between the last two rules, and whether the
// box is there: a menu takes its place. The hint in an empty one comes after the cursor, so a space.
func qwenBox(lines []string) (text string, ok bool) {
	for i := len(lines) - 1; i > 0 && i >= len(lines)-25; i-- {
		if m := qwenBoxRe.FindStringSubmatch(lines[i]); m != nil && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "────") {
			if strings.HasPrefix(m[1], "  ") {
				return "", true
			}
			return strings.TrimRight(strings.TrimSpace(m[1]), " \u200b"), true
		}
	}
	return "", false
}

// qwenPrompt reads the menu on Qwen Code's screen, which is numbered like Claude Code's.
func qwenPrompt(lines []string) (Prompt, bool) {
	if _, box := qwenBox(lines); box {
		return Prompt{}, false
	}
	const trust = "Do you trust this folder?"
	folder := false
	plain := make([]string, len(lines))
	for i, l := range lines {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(qwenLine(l)), "│"))
		folder = folder || l == trust
		plain[i] = qwenCheckRe.ReplaceAllString(strings.Replace(l, "›", "❯", 1), "$1")
	}
	p, ok := parsePrompt(plain)
	if !ok {
		return Prompt{}, false
	}
	p.cancel, p.Title, p.Body = true, "", "" // the card shows the tool call, which is whole
	if folder {
		p.trust, p.Title, p.Question = true, "Trust this folder", trust+" Qwen Code will be able to read, edit, and run files here."
	}
	return p, true
}

// qwenActivity is the status line while Qwen Code works, like "⠋ Reading files (12s · esc to cancel)".
func qwenActivity(lines []string) string {
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-20; i-- {
		if m := qwenActivityRe.FindStringSubmatch(qwenLine(lines[i])); m != nil {
			if m[1] == "" {
				m[1] = "Working…"
			}
			return m[1] + " (" + m[2] + ")"
		}
	}
	return ""
}

// errQwenMenu refuses a message while Qwen Code asks something: its menu takes the place of the message
// box, so the Enter after the message would pick the first option, which allows the command.
var errQwenMenu = errors.New("answer Qwen's prompt first")

func qwenMenu(name string) bool {
	_, ok := qwenPrompt(paneLines(name))
	return ok
}

// qwenMessage is a message as Qwen Code takes it: an uploaded file with an @, which gives it to the model.
// Without that a lone picture becomes an attachment, and Enter does nothing until there's text as well.
func qwenMessage(text string) string {
	return strings.ReplaceAll(text, uploadsDir()+"/", "@"+uploadsDir()+"/")
}

// sessionAnswerKeys is answerKeys for what a session runs.
func sessionAnswerKeys(name string, qs []Question, answers []Answer) ([]string, error) {
	if isQwen(name) {
		return qwenAnswerKeys(qs, answers)
	}
	return answerKeys(qs, answers)
}

// qwenAnswerKeys is answerKeys for Qwen Code's question menu: a number picks the option of a single-select
// question, but in a multi-select one Space ticks the row the cursor is on. Enter goes on to the next
// question, and on the review screen after several it submits.
func qwenAnswerKeys(qs []Question, answers []Answer) ([]string, error) {
	if _, err := answerKeys(qs, answers); err != nil {
		return nil, err
	}
	var keys []string
	for i, q := range qs {
		a, n := answers[i], len(q.Options)
		text := strings.TrimSpace(strings.ReplaceAll(a.Text, "\n", " "))
		switch {
		case q.MultiSelect:
			for row := range n {
				if row > 0 {
					keys = append(keys, "Down")
				}
				if slices.Contains(a.Choices, row+1) {
					keys = append(keys, "Space")
				}
			}
			if text != "" {
				keys = append(keys, "Down", "lit:"+text)
			}
			keys = append(keys, "Enter")
		case text != "":
			keys = append(keys, strconv.Itoa(n+1), "lit:"+text, "Enter")
		default:
			keys = append(keys, strconv.Itoa(a.Choices[0]))
		}
	}
	if len(qs) > 1 {
		keys = append(keys, "Enter")
	}
	return keys, nil
}
