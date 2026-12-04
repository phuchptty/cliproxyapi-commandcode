package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (p *Plugin) streamCompletion(streamID, callbackID, apiKey, model, prompt string, tool *cliToolRequest) {
	defer func() { <-p.cliSlots }()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	detail := p.relayCompletion(ctx, cancel, streamID, model, time.Second, func(onDelta func(string) error) (cliResult, error) {
		result, err := runCLI(ctx, apiKey, model, prompt, tool, onDelta)
		return result, p.withQuotaCooldown(err, callbackID, apiKey, time.Now)
	})
	closeRequest := object{"stream_id": streamID}
	if detail != nil {
		closeRequest["error_detail"] = detail
	}
	_ = p.hostCall("host.stream.close", closeRequest, &object{})
}

func (p *Plugin) relayCompletion(ctx context.Context, cancel context.CancelFunc, streamID, model string, probeInterval time.Duration,
	run func(func(string) error) (cliResult, error),
) *ExecutionError {
	id, err := completionID()
	if err != nil {
		return &ExecutionError{Code: "transient_transport", Message: "Could not create the completion ID", HTTPStatus: http.StatusBadGateway}
	}
	created := time.Now().Unix()
	emit := func(payload []byte) error {
		err := p.hostCall("host.stream.emit", object{"stream_id": streamID, "payload": payload}, &object{})
		if err != nil {
			cancel()
		}
		return err
	}
	stopped := make(chan struct{})
	defer func() {
		cancel()
		<-stopped
	}()
	// CPA's stream bridge rejects emissions once the client disconnects.
	// An SSE comment checks for that even when the CLI has no text to emit.
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(probeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if emit([]byte(": keepalive\n\n")) != nil {
					return
				}
			}
		}
	}()
	chunk := func(delta object, finish any, usage object) error {
		frame := object{
			"id": id, "model": model, "created": created, "object": "chat.completion.chunk",
			"choices": []object{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		if usage != nil {
			frame["usage"] = usage
		}
		data, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		return emit(append(append([]byte("data: "), data...), '\n', '\n'))
	}
	var sent strings.Builder
	sendText := func(text string) error {
		delta := object{"content": text}
		if sent.Len() == 0 {
			delta["role"] = "assistant"
		}
		if err := chunk(delta, nil, nil); err != nil {
			return err
		}
		sent.WriteString(text)
		return nil
	}
	result, err := run(sendText)
	if err != nil {
		var detail *ExecutionError
		if errors.As(err, &detail) {
			return detail
		}
		return &ExecutionError{Code: "stream_truncated", Message: "CommandCode CLI stream did not complete", HTTPStatus: http.StatusBadGateway}
	}
	if rest, ok := strings.CutPrefix(result.FinalText, sent.String()); ok && rest != "" {
		if err := sendText(rest); err != nil {
			return nil
		}
	}
	if len(result.Calls) > 0 {
		// Emit indexed calls separately so CPA preserves each output item.
		for i, call := range chatToolCalls(result.Calls, true) {
			delta := object{"tool_calls": []object{call}}
			if i == 0 && sent.Len() == 0 {
				delta["role"] = "assistant"
			}
			if err := chunk(delta, nil, nil); err != nil {
				return nil
			}
		}
	}
	_ = chunk(object{}, result.finishReason(), result.tokenUsage())
	return nil
}
