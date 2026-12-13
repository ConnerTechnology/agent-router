package router

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Placeholders are the values a CLI's arguments may name.
type Placeholders struct {
	Model  string
	Effort string
	Dir    string
	Prompt string
}

// Args fills in the placeholders in one pass, so text in the prompt is never
// read as a placeholder.
func (inst Placeholders) Args(template []string) []string {
	replacer := strings.NewReplacer(
		"{model}", inst.Model,
		"{effort}", inst.Effort,
		"{dir}", inst.Dir,
		"{prompt}", inst.Prompt,
	)
	args := make([]string, len(template))
	for i, arg := range template {
		args[i] = replacer.Replace(arg)
	}
	return args
}

// WorkerResult is what a CLI's output says about its run.
type WorkerResult struct {
	SessionID string
	// Final is the worker's last message.
	Final string
	// Failed is set when the output reports an error, whatever the exit code.
	Failed bool
	// Error is the error text the output reported, matched against the CLI's
	// usage_limit pattern.
	Error string
	// UsageLimit is set when the output says so in a structured field.
	UsageLimit bool
	// Denied names each tool call the CLI refused the worker, such as
	// "Bash: git status". The parser does not fail the run for them: whether a
	// denial fails a run depends on the worker's role.
	Denied []string
}

// ParseOutput reads a finished run's stdout in the family's output format:
// Claude's stream-json, Codex's --json events, or agy's json result. A run
// with no final reply has failed, whatever the CLI says, since a worker's
// reply is its work.
func ParseOutput(family Family, stdout []byte) WorkerResult {
	var r WorkerResult
	if family == Google {
		r = readAgy(stdout)
	} else {
		r = readEvents(family, stdout)
	}
	if !r.Failed && strings.TrimSpace(r.Final) == "" {
		r.Failed, r.Error = true, "the worker gave no final reply"
	}
	return r
}

// readAgy reads agy's json result. agy reports SUCCESS even when its
// headless mode denied a tool the worker needed; the denied actions are in
// Denied.
func readAgy(stdout []byte) WorkerResult {
	var out struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
		DeniedActions  []struct {
			Action      string `json:"action"`
			DisplayName string `json:"display_name"`
		} `json:"denied_actions"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &out) != nil {
		return WorkerResult{Failed: true, Error: "agy printed no json result"}
	}
	r := WorkerResult{SessionID: out.ConversationID, Final: out.Response, Failed: out.Status == "ERROR" || out.Error != "", Error: out.Error}
	for _, denied := range out.DeniedActions {
		name := denied.Action
		if denied.DisplayName != "" {
			name = denied.DisplayName + " (" + denied.Action + ")"
		}
		r.Denied = append(r.Denied, name)
	}
	return r
}

// readEvents reads Claude's or Codex's stream of json events.
func readEvents(family Family, stdout []byte) WorkerResult {
	var r WorkerResult
	sawResult := false
	for line := range bytes.Lines(stdout) {
		var event map[string]json.RawMessage
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		switch family {
		case Claude:
			sawResult = readClaude(event, &r) || sawResult
		case OpenAI:
			sawResult = readCodex(event, &r) || sawResult
		}
	}
	if !sawResult {
		r.Failed = true
		if r.Error == "" {
			r.Error = "the CLI printed no final result"
		}
	}
	return r
}

// readClaude reads one stream-json event and says whether it was the result.
func readClaude(event map[string]json.RawMessage, r *WorkerResult) bool {
	var kind string
	json.Unmarshal(event["type"], &kind)
	switch kind {
	case "system":
		if r.SessionID == "" {
			json.Unmarshal(event["session_id"], &r.SessionID)
		}
	case "rate_limit_event":
		var info struct {
			Status string `json:"status"`
		}
		json.Unmarshal(event["rate_limit_info"], &info)
		r.UsageLimit = r.UsageLimit || info.Status == "rejected"
	case "result":
		var isError bool
		json.Unmarshal(event["is_error"], &isError)
		json.Unmarshal(event["result"], &r.Final)
		json.Unmarshal(event["session_id"], &r.SessionID)
		var denials []struct {
			ToolName  string                     `json:"tool_name"`
			ToolInput map[string]json.RawMessage `json:"tool_input"`
		}
		json.Unmarshal(event["permission_denials"], &denials)
		for _, denied := range denials {
			r.Denied = append(r.Denied, deniedName(denied.ToolName, denied.ToolInput))
		}
		if isError {
			r.Failed, r.Error = true, r.Final
		}
		return true
	}
	return false
}

// readCodex reads one `codex exec --json` event and says whether it ended
// the turn.
func readCodex(event map[string]json.RawMessage, r *WorkerResult) bool {
	var kind string
	json.Unmarshal(event["type"], &kind)
	switch kind {
	case "thread.started":
		json.Unmarshal(event["thread_id"], &r.SessionID)
	case "item.completed":
		var item struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Phase   string `json:"phase"`
			Command string `json:"command"`
			Status  string `json:"status"`
		}
		json.Unmarshal(event["item"], &item)
		switch {
		// A commentary message is a progress note, not the answer.
		case item.Type == "agent_message" && item.Phase != "commentary":
			r.Final = item.Text
		case item.Type == "command_execution" && item.Status == "declined":
			r.Denied = append(r.Denied, "command: "+item.Command)
		}
	case "error":
		var message string
		json.Unmarshal(event["message"], &message)
		r.Failed, r.Error = true, joinError(r.Error, message)
	case "turn.failed":
		var failed struct {
			Message string `json:"message"`
		}
		json.Unmarshal(event["error"], &failed)
		r.Failed, r.Error = true, joinError(r.Error, failed.Message)
		return true
	case "turn.completed":
		return true
	}
	return false
}

// deniedName is a short name for a tool call Claude denied: the tool and what
// it was asked to run or touch, such as "Bash: git status".
func deniedName(tool string, input map[string]json.RawMessage) string {
	for _, key := range []string{"command", "file_path", "path", "pattern", "url"} {
		var value string
		if json.Unmarshal(input[key], &value) == nil && value != "" {
			return tool + ": " + value
		}
	}
	return tool
}

// ClaudePlugins returns the plugins a Claude session loaded when line is its
// init event.
func ClaudePlugins(line []byte) ([]string, bool) {
	var init struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Plugins []struct {
			Name string `json:"name"`
		} `json:"plugins"`
	}
	if json.Unmarshal(line, &init) != nil || init.Type != "system" || init.Subtype != "init" {
		return nil, false
	}
	names := []string{}
	for _, plugin := range init.Plugins {
		names = append(names, plugin.Name)
	}
	return names, true
}

func joinError(have, add string) string {
	if have == "" || add == "" || strings.Contains(have, add) {
		return have + add
	}
	return have + "; " + add
}
