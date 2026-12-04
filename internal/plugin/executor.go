package plugin

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const chatFormat = "chat-completions"

var cliModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)

// ExecutionError is the CPA wire error for a failed executor operation.
type ExecutionError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	HTTPStatus        int    `json:"http_status,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

func (e *ExecutionError) Error() string { return e.Message }

type cliResult struct {
	Type, Subtype, FinalText string
	Calls                    []cliToolCall
	ToolBridgeLoaded         bool
	Usage                    struct {
		InputTokens, OutputTokens, CacheReadTokens int64
	}
}

func (p *Plugin) execute(raw []byte, stream bool) (any, error) {
	var req struct {
		AuthProvider, Model, Format string
		Payload, StorageJSON        []byte
		OriginalRequest             []byte

		StreamID       string `json:"stream_id"`
		HostCallbackID string `json:"host_callback_id"`
	}
	if err := json.Unmarshal(raw, &req); err != nil || !cliModelID.MatchString(req.Model) ||
		(req.Format != chatFormat && req.Format != "openai") {
		return nil, &ExecutionError{Code: "request_scoped", Message: "Invalid CommandCode completion request", HTTPStatus: http.StatusBadRequest}
	}
	var c credential
	if !strings.EqualFold(req.AuthProvider, provider) || json.Unmarshal(req.StorageJSON, &c) != nil ||
		(c.Type != "" && c.Type != provider) || strings.TrimSpace(c.APIKey) == "" || strings.ContainsAny(c.APIKey, "\r\n\x00") {
		return nil, &ExecutionError{Code: "invalid_api_key", Message: "Missing or invalid CommandCode credential", HTTPStatus: http.StatusUnauthorized}
	}
	prompt, tool, err := responsesToolRequest(req.OriginalRequest, stream)
	if tool == nil && err == nil {
		chat := req.OriginalRequest
		if len(chat) == 0 {
			chat = req.Payload
		}
		prompt, tool, err = chatToolRequest(chat)
	}
	if tool == nil && err == nil {
		prompt, err = completionPrompt(req.Payload)
	}
	if err != nil {
		return nil, err
	}
	if stream && (p.hostCall == nil || req.StreamID == "") {
		return nil, &ExecutionError{Code: "request_scoped", Message: "CPA stream callback is unavailable", HTTPStatus: http.StatusServiceUnavailable}
	}

	select {
	case p.cliSlots <- struct{}{}:
	default:
		return nil, &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI is busy. Retry shortly.", HTTPStatus: http.StatusServiceUnavailable}
	}
	if stream {
		go p.streamCompletion(req.StreamID, req.HostCallbackID, c.APIKey, req.Model, prompt, tool)
		return object{"Headers": http.Header{"Content-Type": {"text/event-stream"}}}, nil
	}
	defer func() { <-p.cliSlots }()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	result, err := runCLI(ctx, c.APIKey, req.Model, prompt, tool, nil)
	if err != nil {
		return nil, p.withQuotaCooldown(err, req.HostCallbackID, c.APIKey, time.Now)
	}
	return completionResponse(req.Model, result)
}

func completionPrompt(payload []byte) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil || fields == nil {
		return "", &ExecutionError{Code: "request_scoped", Message: "Invalid CommandCode request body", HTTPStatus: http.StatusBadRequest}
	}
	for name := range fields {
		switch name {
		case "model", "messages", "stream", "stream_options", "max_tokens", "max_completion_tokens":
		case "tools", "tool_choice", "parallel_tool_calls":
			return "", &ExecutionError{Code: "request_scoped", Message: "Send function tools with Chat Completions messages or Responses input", HTTPStatus: http.StatusBadRequest}
		default:
			return "", &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI supports a single plain-text prompt and an optional length hint", HTTPStatus: http.StatusBadRequest}
		}
	}
	var messages []struct {
		Role    string
		Content json.RawMessage
	}
	if err := json.Unmarshal(fields["messages"], &messages); err != nil || len(messages) != 1 || messages[0].Role != "user" {
		return "", &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI requires one nonempty plain-text user prompt up to 256 KiB", HTTPStatus: http.StatusBadRequest}
	}
	var prompt string
	if json.Unmarshal(messages[0].Content, &prompt) != nil {
		var parts []struct{ Type, Text string }
		if json.Unmarshal(messages[0].Content, &parts) == nil {
			var text strings.Builder
			for _, part := range parts {
				if part.Type != "text" || len(part.Text) > (256<<10)-text.Len() {
					return "", &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI only supports text input", HTTPStatus: http.StatusBadRequest}
				}
				text.WriteString(part.Text)
			}
			prompt = text.String()
		}
	}
	if strings.TrimSpace(prompt) == "" || len(prompt) > 256<<10 {
		return "", &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI requires one nonempty plain-text user prompt up to 256 KiB", HTTPStatus: http.StatusBadRequest}
	}
	for _, field := range []string{"max_completion_tokens", "max_tokens"} {
		if value, ok := fields[field]; ok {
			var limit int
			if err := json.Unmarshal(value, &limit); err != nil || limit < 1 {
				return "", &ExecutionError{Code: "request_scoped", Message: "Invalid CommandCode completion length hint", HTTPStatus: http.StatusBadRequest}
			}
			return fmt.Sprintf("Keep your answer within %d tokens.\n\n%s", limit, prompt), nil
		}
	}
	return prompt, nil
}

// CommandCode stores transcripts and settings below the home directory.
const cliBootstrap = `const os = require('node:os');
os.homedir = os.tmpdir = () => process.cwd();
require('node:module').syncBuiltinESMExports();`

func runCLI(ctx context.Context, apiKey, model, prompt string, tool *cliToolRequest, onDelta func(string) error) (cliResult, error) {
	var result cliResult
	root := os.Getenv("CMDC_CLI_ROOT")
	if root == "" {
		root = "/opt/commandcode"
	}
	modules := filepath.Join(root, "node_modules")
	entry := filepath.Join(modules, "command-code", "dist", "index.mjs")
	node, lookupErr := exec.LookPath("node")
	if _, err := os.Stat(entry); !filepath.IsAbs(root) || err != nil || lookupErr != nil {
		return result, &ExecutionError{Code: "request_scoped", Message: "Install Node.js and CommandCode or check CMDC_CLI_ROOT on the CPA server", HTTPStatus: http.StatusServiceUnavailable}
	}
	work, err := os.MkdirTemp("", "cpa-commandcode-")
	if err != nil {
		return result, &ExecutionError{Code: "request_scoped", Message: "Could not create the CommandCode CLI workspace", HTTPStatus: http.StatusServiceUnavailable}
	}
	defer os.RemoveAll(work)

	settings := filepath.Join(work, ".commandcode")
	if err := os.Mkdir(settings, 0700); err != nil {
		return result, &ExecutionError{Code: "request_scoped", Message: "Could not create CommandCode CLI settings", HTTPStatus: http.StatusServiceUnavailable}
	}
	if err := os.WriteFile(filepath.Join(settings, "settings.json"), []byte(`{"permissions":{"deny":["*"],"disableBypass":true}}`), 0600); err != nil {
		return result, &ExecutionError{Code: "request_scoped", Message: "Could not write CommandCode CLI settings", HTTPStatus: http.StatusServiceUnavailable}
	}
	bootstrap := filepath.Join(work, "isolate.cjs")
	if err := os.WriteFile(bootstrap, []byte(cliBootstrap), 0600); err != nil {
		return result, &ExecutionError{Code: "request_scoped", Message: "Could not prepare CommandCode CLI isolation", HTTPStatus: http.StatusServiceUnavailable}
	}

	args := []string{
		"--permission", "--allow-fs-read=" + modules, "--allow-fs-read=" + work, "--allow-fs-write=" + work,
		"--require", bootstrap, entry, "-p", "--model", model, "--max-turns", "1",
		"--permission-mode", "dont-ask", "--skip-onboarding", "--output-format", "json",
	}
	if tool != nil {
		mod, err := writeToolBridge(work, tool)
		if err != nil {
			return result, &ExecutionError{Code: "transient_transport", Message: "Could not prepare CommandCode client tools", HTTPStatus: http.StatusBadGateway}
		}
		args = append(args, "--mod", mod)
	}
	cmd := exec.CommandContext(ctx, node, args...)
	cmd.Dir = work
	cmd.Env = []string{"COMMAND_CODE_API_KEY=" + apiKey, "DO_NOT_TRACK=1"}
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = 2 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return result, &ExecutionError{Code: "request_scoped", Message: "Could not start the CommandCode CLI", HTTPStatus: http.StatusServiceUnavailable}
	}
	result, readErr := readCLIResult(stdout, onDelta)
	if readErr != nil {
		_ = cmd.Process.Kill()
	}
	exitErr := cmd.Wait()
	if ctx.Err() != nil {
		return result, &ExecutionError{Code: "transient_transport", Message: "CommandCode CLI timed out", HTTPStatus: http.StatusGatewayTimeout}
	}
	if readErr != nil {
		return result, &ExecutionError{Code: "transient_transport", Message: "CommandCode CLI returned invalid output", HTTPStatus: http.StatusBadGateway}
	}
	var exit *exec.ExitError
	if tool != nil && (exitErr == nil || (errors.As(exitErr, &exit) && exit.ExitCode() == 8)) {
		if !result.ToolBridgeLoaded {
			return result, &ExecutionError{Code: "transient_transport", Message: "CommandCode tool bridge did not load", HTTPStatus: http.StatusBadGateway}
		}
		if message := tool.normalizeCalls(result.Calls); message != "" {
			return result, &ExecutionError{Code: "request_scoped", Message: message, HTTPStatus: http.StatusUnprocessableEntity}
		}
		if len(result.Calls) > 0 {
			return result, nil
		}
	}
	if errors.As(exitErr, &exit) {
		if exit.ExitCode() != 8 || result.Subtype != "max_turns" || result.FinalText == "" {
			return result, cliExitError(exit.ExitCode())
		}
	} else if exitErr != nil || result.Subtype != "success" || result.FinalText == "" {
		return result, &ExecutionError{Code: "transient_transport", Message: "CommandCode CLI did not return a completion", HTTPStatus: http.StatusBadGateway}
	}
	return result, nil
}

func readCLIResult(stdout io.Reader, onDelta func(string) error) (cliResult, error) {
	var result cliResult
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	total := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		total += len(line) + 1
		if total > 16<<20 {
			return result, errors.New("CommandCode CLI output limit exceeded")
		}
		var frame struct {
			Type  string
			Event struct {
				Type, Delta string
				cliToolCall
			}
		}
		if json.Unmarshal(line, &frame) != nil {
			continue
		}
		switch {
		case frame.Type == "cpa_tool_bridge_loaded":
			result.ToolBridgeLoaded = true
		case frame.Type == "event" && frame.Event.Type == "tool_queued":
			if result.ToolBridgeLoaded {
				result.Calls = append(result.Calls, frame.Event.cliToolCall)
			}
		case frame.Type == "event" && frame.Event.Type == "mod_error" && result.ToolBridgeLoaded:
			return result, errors.New("CommandCode tool bridge reported an error")
		}
		if frame.Type == "event" && frame.Event.Type == "text_delta" && frame.Event.Delta != "" && onDelta != nil {
			if err := onDelta(frame.Event.Delta); err != nil {
				return result, err
			}
		}
		if frame.Type != "result" {
			continue
		}
		if result.Type != "" {
			return result, errors.New("CommandCode CLI returned multiple results")
		}
		if err := json.Unmarshal(line, &result); err != nil {
			return result, err
		}
	}
	return result, scanner.Err()
}
func cliExitError(code int) *ExecutionError {
	switch code {
	case 3:
		return &ExecutionError{Code: "invalid_api_key", Message: "CommandCode CLI could not authenticate the saved credential", HTTPStatus: http.StatusUnauthorized}
	case 4:
		return &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI denied this request. Check account and model access.", HTTPStatus: http.StatusForbidden}
	case 5:
		return &ExecutionError{Code: "rate_limited", Message: "CommandCode CLI rate limit reached", HTTPStatus: http.StatusTooManyRequests}
	case 10:
		return &ExecutionError{Code: "request_scoped", Message: "CommandCode CLI account usage allowance is unavailable or exhausted", HTTPStatus: http.StatusPaymentRequired}
	default:
		return &ExecutionError{Code: "transient_transport", Message: "CommandCode CLI did not complete the request", HTTPStatus: http.StatusBadGateway}
	}
}

func completionID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", &ExecutionError{Code: "transient_transport", Message: "Could not create the completion ID", HTTPStatus: http.StatusBadGateway}
	}
	return "chatcmpl-" + hex.EncodeToString(id[:]), nil
}

func (result cliResult) finishReason() string {
	if len(result.Calls) != 0 {
		return "tool_calls"
	}
	if result.Subtype == "max_turns" {
		return "length"
	}
	return "stop"
}

func (result cliResult) tokenUsage() object {
	// The CLI's input total already includes cached tokens.
	input := result.Usage.InputTokens
	output := result.Usage.OutputTokens
	usage := object{"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output}
	if cached := result.Usage.CacheReadTokens; cached > 0 {
		usage["prompt_tokens_details"] = object{"cached_tokens": cached}
	}
	return usage
}

func completionResponse(model string, result cliResult) (any, error) {
	id, err := completionID()
	if err != nil {
		return nil, err
	}
	message := object{"role": "assistant", "content": result.FinalText}
	finish := result.finishReason()
	if len(result.Calls) > 0 {
		if result.FinalText == "" {
			message["content"] = nil
		}
		message["tool_calls"] = chatToolCalls(result.Calls, false)
	}
	body, err := json.Marshal(object{
		"id": id, "object": "chat.completion",
		"created": time.Now().Unix(), "model": model,
		"choices": []object{{"index": 0, "message": message, "finish_reason": finish}},
		"usage":   result.tokenUsage(),
	})
	if err != nil {
		return nil, err
	}
	return object{"Payload": body, "Headers": http.Header{"Content-Type": {"application/json"}}}, nil
}
