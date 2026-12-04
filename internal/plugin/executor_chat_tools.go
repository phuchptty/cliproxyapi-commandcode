package plugin

import "encoding/json"

func chatToolRequest(raw []byte) (string, *cliToolRequest, error) {
	if len(raw) == 0 {
		return "", nil, nil
	}
	if len(raw) > maxToolRequestBytes {
		return invalidToolRequest("CommandCode requests are limited to 2 MiB")
	}
	var req struct {
		Tools []struct {
			Type     string
			Function toolDefinition
		}
		Messages []struct {
			Role       string
			Content    json.RawMessage
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID, Type string
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
		ToolChoice          json.RawMessage `json:"tool_choice"`
		Parallel            *bool           `json:"parallel_tool_calls"`
		MaxTokens           *int            `json:"max_tokens"`
		MaxCompletionTokens *int            `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return invalidToolRequest("Invalid CommandCode Chat Completions request")
	}
	if req.Messages == nil {
		return "", nil, nil
	}
	if req.Tools == nil && len(req.ToolChoice) == 0 && req.Parallel == nil {
		hasToolHistory := false
		for _, message := range req.Messages {
			hasToolHistory = hasToolHistory || message.Role == "tool" || len(message.ToolCalls) != 0
		}
		if !hasToolHistory {
			return "", nil, nil
		}
	}

	conversation := toolConversation{ToolChoice: req.ToolChoice, Parallel: req.Parallel}
	limit := req.MaxCompletionTokens
	if limit == nil {
		limit = req.MaxTokens
	}
	if limit != nil {
		if *limit < 1 {
			return invalidToolRequest("Invalid CommandCode completion length hint")
		}
		conversation.MaxOutputTokens = *limit
	}
	if len(req.ToolChoice) > 0 && req.ToolChoice[0] == '{' {
		var choice struct {
			Type     string
			Function struct{ Name string }
		}
		if json.Unmarshal(req.ToolChoice, &choice) != nil || choice.Type != "function" || !functionName.MatchString(choice.Function.Name) {
			return invalidToolRequest("Invalid CommandCode named Chat Completions tool choice")
		}
		conversation.ToolChoice, _ = json.Marshal(object{"type": choice.Type, "name": choice.Function.Name})
	}
	for _, tool := range req.Tools {
		if tool.Type != "function" {
			return invalidToolRequest("CommandCode Chat Completions supports client function tools")
		}
		definition := tool.Function
		definition.Type = tool.Type
		if len(definition.Parameters) == 0 {
			definition.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		conversation.Tools = append(conversation.Tools, definition)
	}

	items := make([]responsesInputItem, 0, len(req.Messages))
	for _, message := range req.Messages {
		if message.Role == "tool" {
			items = append(items, responsesInputItem{Type: "function_call_output", CallID: message.ToolCallID, Output: message.Content})
			continue
		}
		if message.Role != "assistant" || len(message.ToolCalls) == 0 ||
			(len(message.Content) != 0 && string(message.Content) != "null") {
			items = append(items, responsesInputItem{Type: "message", Role: message.Role, Content: message.Content})
		}
		for _, call := range message.ToolCalls {
			if message.Role != "assistant" || call.Type != "function" {
				return invalidToolRequest("Expected assistant function calls in CommandCode Chat Completions history")
			}
			items = append(items, responsesInputItem{Type: "function_call", CallID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
	}
	return prepareToolConversation(conversation, items)
}
