package plugin

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestChatToolConversationKeepsLargeHistory(t *testing.T) {
	result := strings.Repeat("x", 600<<10)
	request, err := json.Marshal(object{"messages": []object{
		{"role": "user", "content": "Summarize the output."},
		{"role": "assistant", "tool_calls": []object{
			{"id": "call_report", "type": "function", "function": object{"name": "read_report", "arguments": "{}"}},
		}},
		{"role": "tool", "tool_call_id": "call_report", "content": result},
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, job, err := chatToolRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	output := job.History[2]["content"].([]object)[0]
	if output["tool_use_id"] != "call_report" || output["content"] != result {
		t.Fatal("large tool result was changed or lost")
	}
}

func TestChatToolConversation(t *testing.T) {
	const request = `{"messages":[
		{"role":"developer","content":"Use the tool result."},
		{"role":"user","content":"Weather in Hanoi?"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_weather","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Hanoi\"}"}}]},
		{"role":"tool","tool_call_id":"call_weather","content":"29 C"}],
		"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}],
		"tool_choice":{"type":"function","function":{"name":"get_weather"}},
		"max_completion_tokens":42,"parallel_tool_calls":false}`
	_, job, err := chatToolRequest([]byte(request))
	if err != nil || job == nil || len(job.Tools) != 1 || job.Tools[0].Name != "get_weather" ||
		!job.Required || !job.Single || len(job.History) != 3 || !strings.Contains(job.Instructions, "42 tokens") {
		t.Fatalf("invalid chat tool conversation: %+v, %v", job, err)
	}
	assistant := job.History[1]["content"].([]object)
	output := job.History[2]["content"].([]object)
	if assistant[0]["id"] != "call_weather" || output[0]["tool_use_id"] != "call_weather" || output[0]["content"] != "29 C" {
		t.Fatalf("tool history changed: %+v", job.History)
	}
	mismatch := strings.Replace(request, `"tool_call_id":"call_weather"`, `"tool_call_id":"call_other"`, 1)
	_, _, err = chatToolRequest([]byte(mismatch))
	var detail *ExecutionError
	if !errors.As(err, &detail) || detail.HTTPStatus != 400 {
		t.Fatalf("expected 400 for orphan tool result, got %v", err)
	}
	_, job, err = chatToolRequest([]byte(`{"messages":[{"role":"user","content":"Hello"}],"tools":[]}`))
	if err != nil || job == nil || len(job.Tools) != 0 {
		t.Fatalf("expected text-only request for empty tools, got %+v, %v", job, err)
	}
}

func TestResponsesToolRequest(t *testing.T) {
	const first = `{"input":"Weather in Hanoi?","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}],"tool_choice":{"type":"function","name":"get_weather"}}`
	prompt, job, err := responsesToolRequest([]byte(first), false)
	if err != nil || job == nil || len(job.Tools) != 1 || job.Tools[0].Name != "get_weather" || !strings.Contains(job.Instructions, "cpa_get_weather") {
		t.Fatalf("invalid tool registration: %q, %+v, %v", prompt, job, err)
	}
	const followup = `{"input":[{"type":"message","role":"user","content":"Weather in Hanoi?"},{"type":"function_call","name":"get_weather","arguments":"{\"city\":\"Hanoi\"}","call_id":"call_1"},{"type":"function_call_output","call_id":"call_1","output":"{\"temperature_c\":29}"}]}`
	prompt, job, err = responsesToolRequest([]byte(followup), false)
	if err != nil || job == nil || len(job.History) != 3 ||
		job.History[2]["content"].([]object)[0]["content"] != `{"temperature_c":29}` {
		t.Fatalf("invalid tool continuation: %q, %+v, %v", prompt, job, err)
	}
	mismatch := strings.Replace(followup, `"call_id":"call_1","output"`, `"call_id":"call_2","output"`, 1)
	if _, _, err := responsesToolRequest([]byte(mismatch), false); err == nil {
		t.Fatal("accepted mismatched call IDs")
	}
	if _, _, err := responsesToolRequest([]byte(first), true); err != nil {
		t.Fatal("rejected supported tool streaming")
	}
}

func TestCLIToolEvent(t *testing.T) {
	const output = `{"type":"cpa_tool_bridge_loaded"}
{"type":"event","event":{"type":"tool_queued","toolName":"get_weather","toolCallId":"call_1","input":{"city":"Hanoi"}}}
{"type":"result","subtype":"max_turns","finalText":"","usage":{"inputTokens":12,"outputTokens":5}}
`
	result, err := readCLIResult(strings.NewReader(output), nil)
	if err != nil || !result.ToolBridgeLoaded || len(result.Calls) != 1 || result.Calls[0].ToolCallID != "call_1" {
		t.Fatalf("invalid tool stream: %+v, %v", result, err)
	}
	reply, err := completionResponse("test/model", result)
	if err != nil || !strings.Contains(string(reply.(object)["Payload"].([]byte)), `"finish_reason":"tool_calls"`) {
		t.Fatalf("invalid tool response: %v, %v", reply, err)
	}
}

func TestResponsesHarnessHistory(t *testing.T) {
	const request = `{"input":[
		{"type":"message","role":"developer","content":[{"type":"input_text","text":"Only use client tools."}]},
		{"type":"message","role":"user","content":"Inspect the project"},
		{"type":"function_call","name":"read_fixture","call_id":"call_a","arguments":"{}"},
		{"type":"function_call","name":"run_fixture","call_id":"call_b","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_b","output":"test passed"},
		{"type":"function_call_output","call_id":"call_a","output":[{"type":"input_text","text":"contents"}]}
	],"stream":true,"tool_choice":"auto","parallel_tool_calls":true,"tools":[
		{"type":"function","name":"read_fixture","parameters":{"type":"object"}},
		{"type":"function","name":"run_fixture","parameters":{"type":"object"}},
		{"type":"web_search"}]}`
	_, job, err := responsesToolRequest([]byte(request), true)
	if err != nil || job == nil || len(job.Tools) != 2 || len(job.History) != 3 ||
		!strings.Contains(job.Instructions, "Only use client tools.") {
		t.Fatalf("invalid harness request: %+v, %v", job, err)
	}
	calls := []cliToolCall{
		{ToolName: "cpa_read_fixture", ToolCallID: "call_c", Input: []byte("{}")},
		{ToolName: "run_fixture", ToolCallID: "call_d", Input: []byte("{}")},
	}
	if job.normalizeCalls(calls) != "" || calls[0].ToolName != "read_fixture" ||
		calls[1].ToolName != "run_fixture" || chatToolCalls(calls, true)[1]["index"] != 1 {
		t.Fatal("valid parallel calls were not accepted and indexed")
	}
	calls[1].ToolCallID = calls[0].ToolCallID
	if job.normalizeCalls(calls) == "" {
		t.Fatal("duplicate IDs accepted")
	}
	if job.normalizeCalls([]cliToolCall{{ToolName: "read_file", ToolCallID: "call_e", Input: []byte("{}")}}) == "" {
		t.Fatal("undeclared CLI tool accepted")
	}
}
