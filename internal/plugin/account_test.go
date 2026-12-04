package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAccountQuotaCooldown(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name, billing, label string
		retry                int
	}{
		{
			name:    "five hours with plan credits remaining",
			billing: `{"credits":{"monthlyCredits":1.65,"purchasedCredits":0},"windowLimits":{"limited":true,"fiveHour":{"used":3,"cap":3,"resetAt":1767229200500},"weekly":{"used":3,"cap":6,"resetAt":"2026-01-04T00:00:00Z"}}}`,
			label:   "5-hour", retry: 3601,
		},
		{
			name:    "both exhausted",
			billing: `{"windowLimits":{"fiveHour":{"used":3,"cap":3,"resetAt":1767229200000},"weekly":{"exceeded":true,"resetAt":"2026-01-04T00:00:00Z"}}}`,
			label:   "weekly", retry: 259200,
		},
		{
			name:    "window already reset",
			billing: `{"windowLimits":{"fiveHour":{"exceeded":true,"resetAt":1767225600000}}}`,
		},
		{
			name:    "purchased credits available",
			billing: `{"credits":{"purchasedCredits":1},"windowLimits":{"fiveHour":{"exceeded":true,"resetAt":1767229200000}}}`,
		},
		{
			name:    "lookup failed",
			billing: `{}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := New("test", func(method string, request, result any) error {
				params := request.(object)
				if method != "host.http.do" || params["host_callback_id"] != "ctx" ||
					params["url"] != apiOrigin+creditsPath || params["headers"].(http.Header).Get("Authorization") != "Bearer fixture-only" {
					t.Fatalf("unexpected billing lookup: %s", method)
				}
				status := http.StatusOK
				if tt.name == "lookup failed" {
					status = http.StatusBadGateway
				}
				body, _ := json.Marshal(object{"StatusCode": status, "Body": []byte(tt.billing)})
				return json.Unmarshal(body, result)
			})
			original := cliExitError(5)
			got := p.withQuotaCooldown(original, "ctx", "fixture-only", func() time.Time { return now })
			if tt.retry == 0 {
				if got != original {
					t.Fatalf("got %+v, want the original 429", got)
				}
				return
			}
			detail := got.(*ExecutionError)
			if detail.Code != "credential_quota" || detail.HTTPStatus != http.StatusTooManyRequests ||
				detail.RetryAfterSeconds != tt.retry || !strings.Contains(detail.Message, tt.label) {
				t.Fatalf("got %+v, want account-wide 429 for %s with retry_after_seconds=%d", *detail, tt.label, tt.retry)
			}
		})
	}
}

func TestCommandCodeAccountAndQuota(t *testing.T) {
	const storage = `{"type":"commandcode","apiKey":"fixture-only"}`
	var paths []string
	p := New("test", func(method string, request, result any) error {
		params := request.(object)
		if params["host_callback_id"] != "ctx" {
			t.Fatalf("callback context missing for %s", method)
		}
		switch method {
		case "host.auth.get_runtime":
			return json.Unmarshal([]byte(`{"auth":{"provider":"commandcode"}}`), result)
		case "host.auth.get":
			return json.Unmarshal([]byte(`{"json":`+storage+`}`), result)
		case "host.http.do":
			headers := params["headers"].(http.Header)
			if params["method"] != "GET" || headers.Get("Authorization") != "Bearer fixture-only" || headers.Get("User-Agent") != "cli" {
				t.Fatal("unexpected upstream method or auth headers")
			}
			endpoint := params["url"].(string)
			if !strings.HasPrefix(endpoint, apiOrigin+"/") {
				t.Fatal("unexpected upstream origin")
			}
			path := strings.TrimPrefix(endpoint, apiOrigin)
			paths = append(paths, path)
			bodies := map[string]string{
				"/alpha/whoami?limits=1":                                               `{"success":true,"user":{"userName":"Fixture","apiKey":"ignored"},"org":{"id":"org & co"},"orgLimits":[{"scope":"org","spent":1,"limit":4}]}`,
				"/alpha/billing/credits?orgId=org+%26+co":                              `{"credits":{"monthlyCredits":7.5,"freeCredits":0},"windowLimits":{"fiveHour":{"used":2,"cap":8,"resetAt":1767225600000}}}`,
				"/alpha/billing/subscriptions?orgId=org+%26+co":                        `{"data":{"planId":"individual-pro","currentPeriodStart":"2026-01-01T00:00:00Z","currentPeriodEnd":"2026-02-01T00:00:00Z"}}`,
				"/alpha/usage/summary?orgId=org+%26+co&since=2026-01-01T00%3A00%3A00Z": `{"totalCost":4.5,"totalMonthlyCredits":2.5,"totalCount":12,"periodBasis":"billing-period","periodStart":"2026-01-01T00:00:00.000Z"}`,
			}
			if body, ok := bodies[path]; ok {
				encoded, _ := json.Marshal(object{"StatusCode": 200, "Body": []byte(body)})
				return json.Unmarshal(encoded, result)
			}
		}
		return fmt.Errorf("unexpected callback %s", method)
	})

	raw, _ := json.Marshal(object{"provider": provider, "storage_json": []byte(storage), "host_callback_id": "ctx"})
	quota, err := p.Call("quota.fetch", raw)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(quota)
	for _, expected := range []string{`"remainingFraction":0.75`, `"resetTime":"2026-01-01T00:00:00Z"`, `"plan":"individual-pro"`, `"value":0`, `"value":12`, `"displayName":"Organization limits"`} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("quota response missing %s: %s", expected, data)
		}
	}
	for _, expected := range []string{
		`"displayName":"Billing cycle"`,
		`{"remainingFraction":0.75,"resetTime":"2026-02-01T00:00:00Z","window":"Monthly"}`,
		`"key":"monthly_credits_used","label":"Monthly credits used","value":2.5`,
	} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("quota response missing %s: %s", expected, data)
		}
	}
	if len(paths) != 4 || paths[0] != "/alpha/whoami?limits=1" || !strings.HasPrefix(paths[3], "/alpha/usage/summary?") {
		t.Fatalf("unexpected order: %v", paths)
	}

	raw, _ = json.Marshal(object{"Path": accountPath, "Query": url.Values{"auth_index": {"fixture"}}, "host_callback_id": "ctx"})
	result, err := p.Call("management.handle", raw)
	if err != nil {
		t.Fatal(err)
	}
	response := result.(object)
	body := string(response["Body"].([]byte))
	if response["StatusCode"] != http.StatusOK || !strings.Contains(body, `"userName":"Fixture"`) || !strings.Contains(body, `"totalCount":12`) || strings.Contains(strings.ToLower(body), "apikey") {
		t.Fatalf("unexpected account response: %s", body)
	}
}

func TestMonthlyWindowRejectsMismatchedPeriod(t *testing.T) {
	var usage accountUsage
	err := json.Unmarshal([]byte(`{
		"subscription":{"data":{"currentPeriodStart":"2026-02-01T00:00:00Z"}},
		"credits":{"credits":{"monthlyCredits":5}},
		"usage":{"periodBasis":"billing-period","periodStart":"2026-01-01T00:00:00Z","totalMonthlyCredits":5}
	}`), &usage)
	if err != nil {
		t.Fatal(err)
	}
	if window := usage.monthlyWindow(); window != nil {
		t.Fatalf("mixed two billing periods: %+v", window)
	}
}
