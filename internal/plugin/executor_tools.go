package plugin

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var functionName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]{0,59}$`)
var functionCallID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,160}$`)

const maxToolRequestBytes = 2 << 20

type cliToolCall struct {
	ToolName   string
	ToolCallID string
	Input      json.RawMessage
}

type toolDefinition struct {
	Type, Name, Description string
	Parameters              json.RawMessage
}

type cliToolRequest struct {
	Tools        []toolDefinition
	History      []object
	Instructions string
	Required     bool
	Single       bool
}

type responsesInputItem struct {
	Type, Role, Name, Arguments string
	CallID                      string `json:"call_id"`
	Content, Output             json.RawMessage
}

type toolConversation struct {
	Instructions    string
	ToolChoice      json.RawMessage `json:"tool_choice"`
	Tools           []toolDefinition
	Parallel        *bool `json:"parallel_tool_calls"`
	MaxOutputTokens int   `json:"max_output_tokens"`
}

func invalidToolRequest(message string) (string, *cliToolRequest, error) {
	return "", nil, &ExecutionError{Code: "request_scoped", Message: message, HTTPStatus: http.StatusBadRequest}
}

//go:embed client_tool.ts
var clientToolMod []byte

func responsesToolRequest(raw []byte, _ bool) (string, *cliToolRequest, error) {
	if len(raw) == 0 {
		return "", nil, nil
	}
	if len(raw) > maxToolRequestBytes {
		return invalidToolRequest("CommandCode requests are limited to 2 MiB")
	}
	var req struct {
		toolConversation
		Input              json.RawMessage
		PreviousResponseID string `json:"previous_response_id"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return invalidToolRequest("Invalid CommandCode request")
	}
	if req.PreviousResponseID != "" {
		return invalidToolRequest("CommandCode Responses requires explicit input history")
	}
	if len(req.Input) == 0 {
		return "", nil, nil
	}
	var items []responsesInputItem
	var prompt string
	if json.Unmarshal(req.Input, &prompt) == nil && strings.TrimSpace(prompt) != "" {
		items = []responsesInputItem{{Type: "message", Role: "user", Content: req.Input}}
	} else if json.Unmarshal(req.Input, &items) != nil || len(items) == 0 {
		return invalidToolRequest("CommandCode Responses requires text input or explicit history")
	}
	if len(req.Tools) == 0 && len(req.ToolChoice) == 0 && req.Instructions == "" && len(items) == 1 &&
		(items[0].Type == "" || items[0].Type == "message") && items[0].Role == "user" {
		return "", nil, nil
	}
	return prepareToolConversation(req.toolConversation, items)
}

func prepareToolConversation(req toolConversation, items []responsesInputItem) (string, *cliToolRequest, error) {
	bad := invalidToolRequest
	var choice string
	var named struct{ Type, Name string }
	if len(req.ToolChoice) > 0 && json.Unmarshal(req.ToolChoice, &choice) != nil {
		if json.Unmarshal(req.ToolChoice, &named) != nil || named.Type != "function" || !functionName.MatchString(named.Name) {
			return bad("CommandCode supports auto, none, required, and named function tool choices")
		}
	}
	if choice != "" && choice != "auto" && choice != "none" && choice != "required" {
		return bad("CommandCode supports auto, none, required, and named function tool choices")
	}
	job := &cliToolRequest{
		Required: choice == "required" || named.Name != "",
		Single:   req.Parallel != nil && !*req.Parallel,
	}
	tools := make(map[string]bool)
	for _, tool := range req.Tools {
		// Hosted and namespace tools have no implementation in this transport.
		if tool.Type != "function" || choice == "none" || (named.Name != "" && named.Name != tool.Name) {
			continue
		}
		if !functionName.MatchString(tool.Name) || !isJSONObject(tool.Parameters) || tools[tool.Name] || len(job.Tools) >= 64 {
			return bad("CommandCode requires unique function names and object parameter schemas")
		}
		tools[tool.Name] = true
		job.Tools = append(job.Tools, tool)
	}
	if job.Required && len(job.Tools) == 0 {
		return bad("CommandCode tool choice requires a supported function")
	}
	instructions := []string{req.Instructions}
	if req.MaxOutputTokens > 0 {
		instructions = append(instructions, "Keep the answer within "+strconv.Itoa(req.MaxOutputTokens)+" tokens.")
	}
	if named.Name != "" {
		instructions = append(instructions, "Call the client function cpa_"+named.Name+" before answering.")
	} else if job.Required {
		instructions = append(instructions, "Call a client function before answering.")
	}
	if len(job.Tools) > 0 {
		instructions = append(instructions, "Use only the functions supplied by the API client. Their callable aliases add cpa_ to the names used in the conversation. Use the alias shown in the function schema and wait for the client to return a result.")
	}
	if job.Single {
		instructions = append(instructions, "Call at most one function in this turn.")
	}

	pending, seen := make(map[string]bool), make(map[string]bool)
	for _, item := range items {
		switch item.Type {
		case "", "message":
			text, ok := responsesText(item.Content)
			if !ok || len(pending) != 0 {
				return bad("CommandCode requires text messages and matched function results")
			}
			switch item.Role {
			case "developer", "system":
				instructions = append(instructions, text)
			case "user", "assistant":
				job.appendBlock(item.Role, object{"type": "text", "text": text})
			default:
				return bad("Unsupported CommandCode message role")
			}
		case "reasoning":
			// Opaque reasoning is provider-specific.
		case "function_call":
			args := json.RawMessage(item.Arguments)
			if !functionCallID.MatchString(item.CallID) || !functionName.MatchString(item.Name) || !isJSONObject(args) || seen[item.CallID] {
				return bad("Invalid or duplicate CommandCode function call")
			}
			seen[item.CallID], pending[item.CallID] = true, true
			job.appendBlock("assistant", object{"type": "tool_use", "id": item.CallID, "name": "cpa_" + item.Name, "input": args})
		case "function_call_output":
			text, ok := responsesText(item.Output)
			if !pending[item.CallID] || !ok {
				return bad("CommandCode requires a text result with a matching call ID")
			}
			delete(pending, item.CallID)
			job.appendBlock("user", object{"type": "tool_result", "tool_use_id": item.CallID, "content": text})
		default:
			return bad("Unsupported CommandCode input item")
		}
	}
	if len(pending) != 0 || len(job.History) == 0 || job.History[len(job.History)-1]["role"] != "user" {
		return bad("CommandCode requires a user turn and results for every pending tool call")
	}
	job.Instructions = strings.TrimSpace(strings.Join(instructions, "\n\n"))
	if data, err := json.Marshal(job); err != nil || len(data) > maxToolRequestBytes {
		return bad("CommandCode context and supported tools are limited to 2 MiB")
	}
	return "Continue from the supplied conversation.", job, nil
}

func (job *cliToolRequest) appendBlock(role string, block object) {
	if n := len(job.History); n > 0 && job.History[n-1]["role"] == role {
		last := job.History[n-1]
		last["content"] = append(last["content"].([]object), block)
		return
	}
	job.History = append(job.History, object{"role": role, "content": []object{block}})
}

func responsesText(raw json.RawMessage) (string, bool) {
	var text string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &text) == nil {
		return text, true
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(raw, &parts) != nil || parts == nil {
		return "", false
	}
	var joined strings.Builder
	for _, part := range parts {
		switch part.Type {
		case "text", "input_text", "output_text":
			joined.WriteString(part.Text)
		default:
			return "", false
		}
	}
	return joined.String(), true
}

func isJSONObject(raw json.RawMessage) bool {
	var value map[string]json.RawMessage
	return json.Unmarshal(raw, &value) == nil && value != nil
}

func (job *cliToolRequest) normalizeCalls(calls []cliToolCall) string {
	if job.Required && len(calls) == 0 {
		return "CommandCode returned text without the required client function call"
	}
	if job.Single && len(calls) > 1 {
		return "CommandCode returned multiple calls with parallel_tool_calls disabled"
	}
	tools := make(map[string]bool, len(job.Tools))
	for _, tool := range job.Tools {
		tools[tool.Name] = true
	}
	seen := make(map[string]bool, len(calls))
	for i := range calls {
		call := &calls[i]
		name, aliased := strings.CutPrefix(call.ToolName, "cpa_")
		// The model may echo the client's spelling from its instructions.
		if aliased && tools[name] {
			call.ToolName = name
		} else if !tools[call.ToolName] {
			return "CommandCode selected a tool outside the client's declared functions"
		}
		if !functionCallID.MatchString(call.ToolCallID) || !isJSONObject(call.Input) || seen[call.ToolCallID] {
			return "CommandCode returned invalid function arguments or call IDs"
		}
		seen[call.ToolCallID] = true
	}
	return ""
}

func chatToolCalls(calls []cliToolCall, stream bool) []object {
	out := make([]object, 0, len(calls))
	for i, call := range calls {
		item := object{"id": call.ToolCallID, "type": "function", "function": object{"name": call.ToolName, "arguments": string(call.Input)}}
		if stream {
			item["index"] = i
		}
		out = append(out, item)
	}
	return out
}

func writeToolBridge(work string, tool *cliToolRequest) (string, error) {
	data, err := json.Marshal(tool)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(work, "cpa-tool.json"), data, 0600); err != nil {
		return "", err
	}
	path := filepath.Join(work, "cpa-client-tool.ts")
	return path, os.WriteFile(path, clientToolMod, 0600)
}
