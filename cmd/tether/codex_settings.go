// tether - Developed by acidvegas in Go (https://github.com/acidvegas)
// cmd/tether/codex_settings.go

package main

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"
)

type codexModel struct {
	Model                     string `json:"model"`
	DisplayName               string `json:"displayName"`
	Hidden                    bool   `json:"hidden,omitempty"`
	DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

// Thread start/resume use reasoningEffort and sandbox, settings updates use effort and sandboxPolicy.
type codexThreadSettings struct {
	Model, ModelProvider, ReasoningEffort, Effort string
	ApprovalPolicy                                any // granular policies are objects
	ApprovalsReviewer                             string
	ActivePermissionProfile                       struct{ ID string }
	Sandbox, SandboxPolicy                        struct{ Type string }
}

var codexModes = map[string]struct{ profile, policy, reviewer string }{
	"workspace": {":workspace", "on-request", "user"},
	"review":    {":workspace", "on-request", "auto_review"},
	"full":      {":danger-full-access", "never", "user"},
	"readonly":  {":read-only", "on-request", "user"},
}

func (s codexThreadSettings) mode() string {
	profile := s.ActivePermissionProfile.ID
	if profile == "" {
		switch cmp.Or(s.Sandbox.Type, s.SandboxPolicy.Type) {
		case "readOnly":
			profile = ":read-only"
		case "workspaceWrite":
			profile = ":workspace"
		case "dangerFullAccess":
			profile = ":danger-full-access"
		}
	}
	for mode, p := range codexModes {
		if profile == p.profile && s.ApprovalPolicy == p.policy && s.ApprovalsReviewer == p.reviewer {
			return mode
		}
	}
	return "custom"
}

func (b *codexBridge) settingsUpdate(a codexAction, params map[string]string) error {
	if a.Kind == "mode" {
		p, ok := codexModes[a.Mode]
		if !ok {
			return errors.New("unknown Codex permission mode")
		}
		if a.Mode == "full" && !a.Confirmed {
			return errors.New("confirm Full Access first")
		}
		params["permissions"], params["approvalPolicy"], params["approvalsReviewer"] = p.profile, p.policy, p.reviewer
		return nil
	}
	for _, m := range b.models {
		if m.Model != a.Model {
			continue
		}
		params["model"] = m.Model
		if len(m.SupportedReasoningEfforts) == 0 && a.Effort == "" {
			return nil
		}
		for _, e := range m.SupportedReasoningEfforts {
			if e.ReasoningEffort == a.Effort {
				params["effort"] = a.Effort
				return nil
			}
		}
	}
	return errors.New("choose a listed Codex model and effort")
}

// Already running panes keep the old bridge until exit. Only open the native
// picker at an empty prompt, and never submit a draft.
func codexPicker(name, thread, kind string) error {
	defer lockScreen(name)()
	st := readStates()[name]
	if thread == "" || st.SessionID != thread || st.CodexModel != "" || st.State != "idle" {
		return errors.New("wait for Codex to be idle in this conversation")
	}
	command := "/model"
	if kind == "mode" {
		command = "/permissions"
	}
	screen, _ := tmux("capture-pane", "-e", "-p", "-t", "="+name+":")
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	if !slices.ContainsFunc(lines[max(0, len(lines)-6):], func(line string) bool {
		return hintRe.MatchString(line) && terminalRe.ReplaceAllString(line, "") == "› Ask Codex to do anything"
	}) {
		return errors.New("open the terminal and clear the Codex input first")
	}
	if err := pressKeys(name, []string{"lit:" + command}); err != nil {
		return err
	}
	if !waitCleared(time.Second, func() bool {
		lines := paneLines(name)
		return slices.Contains(lines[max(0, len(lines)-6):], "› "+command)
	}) {
		return errors.New("check the Codex terminal to finish opening the picker")
	}
	return pressKeys(name, []string{"Enter"})
}
