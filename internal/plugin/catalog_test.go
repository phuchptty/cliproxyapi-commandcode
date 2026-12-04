package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

func TestModelCatalogRefresh(t *testing.T) {
	calls := 0
	available := true
	p := New("test", func(method string, request, result any) error {
		calls++
		req := request.(object)
		if method != "host.http.do" || req["method"] != "GET" ||
			req["host_callback_id"] != "catalog-context" || req["url"] != apiOrigin+"/provider/v1/models?view=client" {
			t.Fatal("unexpected catalog request")
		}
		if req["headers"].(http.Header).Get("Authorization") != "" {
			t.Fatal("public catalog request sent a credential")
		}
		if !available {
			return errors.New("upstream unavailable")
		}
		body := `{"catalogVersion":"catalog-1","refreshAfterSeconds":90,"data":[
   {"id":"claude","name":"Fallback","display":{"label":"Claude","description":"Fixture"},
    "context_length":1000000,"maxOutputTokens":4096,"inputModalities":["text","image"]},
   {"id":"claude"},{"id":""},{"id":"deepseek","name":"DeepSeek"}
  ]}`
		raw, _ := json.Marshal(object{"StatusCode": 200, "Body": []byte(body)})
		return json.Unmarshal(raw, result)
	})
	request := []byte(`{"AuthProvider":"commandcode","host_callback_id":"catalog-context"}`)
	response, err := p.Call("model.for_auth", request)
	if err != nil {
		t.Fatal(err)
	}
	models := response.(object)["Models"].([]catalogModel)
	if len(models) != 2 || models[0].ID != "claude" || models[0].DisplayName != "Claude" ||
		models[0].ContextLength != 1000000 || models[0].MaxCompletionTokens != 4096 ||
		len(models[0].SupportedInputModalities) != 2 {
		t.Fatalf("unexpected models: %+v", models)
	}
	status := func(method string) int {
		t.Helper()
		path := catalogPath
		if method == http.MethodPost {
			path += "/refresh"
		}
		raw, _ := json.Marshal(object{"Path": path, "Method": method, "host_callback_id": "catalog-context"})
		result, err := p.Call("management.handle", raw)
		if err != nil {
			t.Fatal(err)
		}
		return result.(object)["StatusCode"].(int)
	}
	if status(http.MethodPost) != http.StatusOK || calls != 2 {
		t.Fatal("POST did not refresh catalog")
	}
	available = false
	if status(http.MethodPost) != http.StatusBadGateway || calls != 3 {
		t.Fatal("refresh failure was not surfaced")
	}
	if status(http.MethodGet) != http.StatusOK || calls != 3 {
		t.Fatal("refresh failure discarded the previously fetched catalog")
	}
}
