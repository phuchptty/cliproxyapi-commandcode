package plugin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"
)

func (p *Plugin) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method == "GET" && r.URL.Path == "/callback" {
		p.mu.Lock()
		s := p.sessions[r.URL.Query().Get("state")]
		ok := s != nil && s.receipt != "" && subtle.ConstantTimeCompare([]byte(s.receipt), []byte(r.URL.Query().Get("code"))) == 1
		p.mu.Unlock()
		if !ok {
			http.Error(w, "Invalid login", 403)
			return
		}
		fmt.Fprintln(w, "Copy this page URL and paste it into CLIProxyAPI to finish signing in.")
		return
	}
	if r.URL.Path != "/callback" {
		http.NotFound(w, r)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if origin != studio {
			http.Error(w, "Invalid origin", 403)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", studio)
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Private-Network", "true")
	}
	if r.Method == "OPTIONS" {
		w.WriteHeader(204)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "Use POST", 405)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10000))
	if err != nil {
		http.Error(w, "Invalid callback body", 413)
		return
	}
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var f struct {
		credential
		State, Error string
	}
	switch typ {
	case "application/json":
		err = json.Unmarshal(b, &f)
	case "application/x-www-form-urlencoded":
		var v url.Values
		v, err = url.ParseQuery(string(b))
		f.State = v.Get("state")
		f.Error = v.Get("error")
		f.credential = credential{APIKey: v.Get("apiKey"), UserID: v.Get("userId"), UserName: v.Get("userName"), KeyName: v.Get("keyName")}
	default:
		http.Error(w, "Unsupported content type", 415)
		return
	}
	if err != nil {
		http.Error(w, "Invalid callback", 400)
		return
	}
	state := f.State
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[state]
	if s == nil {
		http.Error(w, "Invalid state", 403)
		return
	}
	if s.status != "pending" || s.receipt != "" || s.helperKey != nil {
		http.Error(w, "Login ended", 409)
		return
	}
	if f.Error != "" {
		s.status = "error"
		s.message = "Studio declined sign-in"
		fmt.Fprintln(w, s.message)
		return
	}
	if !f.valid() {
		http.Error(w, "Missing login credentials", 400)
		return
	}
	f.Type = provider
	f.AuthenticatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	raw, _ := json.Marshal(f.credential)
	s.record = auth(f.credential, "", raw)
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		http.Error(w, "Could not prepare callback", 500)
		return
	}
	s.receipt = hex.EncodeToString(token[:])
	redirect := callbackURL + "?" + url.Values{"state": {state}, "code": {s.receipt}}.Encode()
	if typ == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(object{"success": true, "redirect_url": redirect})
		return
	}
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}
