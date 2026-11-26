package plugin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyCallback(t *testing.T) {
	const state = "test-state"
	p := New("test", nil)
	s := &session{status: "pending", callbackFile: filepath.Join(t.TempDir(), "callback")}
	p.sessions[state] = s
	body := `{"state":"test-state","userName":"Name","userId":"user","keyName":"key","apiKey":"fixture"}`
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/callback", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		p.callback(w, r)
		return w
	}
	if w := post(); w.Code != 200 || !strings.Contains(w.Body.String(), `"success":true`) {
		t.Fatal(w)
	}
	if w := post(); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if s.status != "pending" {
		t.Fatal(s.status)
	}
	resultJSON, _ := json.Marshal(object{"State": state, "Code": s.receipt})
	if err := os.WriteFile(s.callbackFile, resultJSON, 0600); err != nil {
		t.Fatal(err)
	}
	s.confirm(state)
	if s.status != "success" {
		t.Fatal(s.status)
	}
	storage := s.record["StorageJSON"].([]byte)
	request, _ := json.Marshal(object{"RawJSON": storage, "FileName": "existing.json"})
	result, err := p.Call("auth.parse", request)
	if err != nil || result.(object)["Auth"].(object)["FileName"] != "existing.json" {
		t.Fatal("parse failed", err)
	}
	request, _ = json.Marshal(object{"StorageJSON": storage, "AuthID": "existing.json"})
	result, err = p.Call("auth.refresh", request)
	if err != nil || result.(object)["Auth"].(object)["ID"] != "existing.json" {
		t.Fatal("refresh failed", err)
	}
}
