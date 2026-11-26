package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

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
				"/alpha/billing/credits?orgId=org+%26+co":                              `{"credits":{"monthlyCredits":0,"freeCredits":4},"windowLimits":{"fiveHour":{"used":2,"cap":8,"resetAt":1767225600000}}}`,
				"/alpha/billing/subscriptions?orgId=org+%26+co":                        `{"data":{"planId":"individual-pro","currentPeriodStart":"2026-01-01T00:00:00Z"}}`,
				"/alpha/usage/summary?orgId=org+%26+co&since=2026-01-01T00%3A00%3A00Z": `{"totalCost":2.5,"totalCount":12,"periodBasis":"billing-period"}`,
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
