package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCompletionPrompt(t *testing.T) {
	prompt, err := completionPrompt([]byte(`{"messages":[{"role":"user","content":"--yolo\nHello"}],"max_tokens":32}`))
	if err != nil || prompt != "Keep your answer within 32 tokens.\n\n--yolo\nHello" {
		t.Fatalf("unexpected prompt or error: %q, %v", prompt, err)
	}
	for _, body := range []string{
		`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"example"}}]}]}`,
		`{"messages":[{"role":"system","content":"hello"}]}`,
		`{"messages":[{"role":"user","content":"hello"}],"tools":[]}`,
		`{"messages":[{"role":"user","content":"hello"}],"max_tokens":0}`,
	} {
		if _, err := completionPrompt([]byte(body)); err == nil {
			t.Errorf("accepted unsupported input %s", body)
		}
	}
	prompt, err = completionPrompt([]byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`))
	if err != nil || prompt != "hello" {
		t.Fatalf("unexpected text parts result: %q, %v", prompt, err)
	}
}

func TestCLICompletionResult(t *testing.T) {
	const output = `startup message
{"type":"event","event":{"type":"text_delta","delta":"hel"}}
{"type":"result","subtype":"success","finalText":"hello","usage":{"inputTokens":14976,"outputTokens":3,"cacheReadTokens":7168,"cacheWriteTokens":512}}
`
	var delta string
	result, err := readCLIResult(strings.NewReader(output), func(text string) error {
		delta += text
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if delta != "hel" {
		t.Fatalf("parsed delta = %q, want hel", delta)
	}
	response, err := completionResponse("test/model", result)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Model, Object string
		Choices       []struct{ Message struct{ Content string } }
		Usage         struct {
			PromptTokens  int64 `json:"prompt_tokens"`
			TotalTokens   int64 `json:"total_tokens"`
			PromptDetails struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		}
	}
	if err := json.Unmarshal(response.(object)["Payload"].([]byte), &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != "test/model" || body.Object != "chat.completion" || len(body.Choices) != 1 ||
		body.Choices[0].Message.Content != "hello" || body.Usage.PromptTokens != 14976 || body.Usage.TotalTokens != 14979 ||
		body.Usage.PromptDetails.CachedTokens != 7168 {
		t.Fatalf("unexpected CPA completion: %+v", body)
	}
	if _, err := readCLIResult(strings.NewReader(output+output), nil); err == nil {
		t.Fatal("accepted duplicate result frames")
	}
}

func TestCLIErrors(t *testing.T) {
	if got := cliExitError(3); got.Code != "invalid_api_key" || got.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("wrong auth error: %+v", got)
	}
	if got := cliExitError(10); got.Code != "request_scoped" || got.HTTPStatus != http.StatusPaymentRequired {
		t.Fatalf("wrong balance error: %+v", got)
	}
}

func TestRelayCompletion(t *testing.T) {
	var frames []string
	p := New("test", func(_ string, request, _ any) error {
		frames = append(frames, string(request.(object)["payload"].([]byte)))
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	detail := p.relayCompletion(ctx, cancel, "stream", "test/model", time.Hour,
		func(delta func(string) error) (cliResult, error) {
			if err := delta("hel"); err != nil {
				return cliResult{}, err
			}
			return cliResult{Subtype: "success", FinalText: "hello"}, nil
		})
	if detail != nil || len(frames) != 3 || !strings.Contains(frames[0], `"content":"hel"`) ||
		!strings.Contains(frames[1], `"content":"lo"`) || !strings.Contains(frames[2], `"finish_reason":"stop"`) {
		t.Fatalf("unexpected stream: %v, %v", frames, detail)
	}
}

func TestRelayCompletionCancelsAfterDisconnect(t *testing.T) {
	p := New("test", func(_ string, _, _ any) error { return context.Canceled })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var runnerErr error
	p.relayCompletion(ctx, cancel, "stream", "test/model", time.Millisecond, func(_ func(string) error) (cliResult, error) {
		<-ctx.Done()
		runnerErr = ctx.Err()
		return cliResult{}, runnerErr
	})
	if runnerErr != context.Canceled {
		t.Fatalf("runner ended with %v, want cancellation", runnerErr)
	}
}
