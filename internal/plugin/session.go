package plugin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type session struct {
	receipt      string
	helperKey    []byte
	callbackFile string
	timer        *time.Timer
	status       string
	message      string
	record       object
}

func (p *Plugin) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for state, s := range p.sessions {
		s.timer.Stop()
		removeCallback(s.callbackFile)
		delete(p.sessions, state)
	}
	if p.sharedServer != nil {
		p.sharedServer.Close()
		p.sharedServer = nil
	}
}

func (p *Plugin) start(authDir string) (object, error) {
	if authDir == "" {
		return nil, errors.New("CPA auth directory is required")
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	state := hex.EncodeToString(token[:])
	p.mu.Lock()
	defer p.mu.Unlock()
	s := &session{status: "pending", callbackFile: filepath.Join(authDir, ".oauth-commandcode-"+state+".oauth")}
	loginURL := studio + "/studio/auth/cli?" + url.Values{"callback": {callbackURL}, "state": {state}, "mode": {"redirect"}}.Encode()
	if base := os.Getenv("CMDC_PUBLIC_URL"); base != "" {
		var err error
		loginURL, err = helperURL(base, state, s)
		if err != nil {
			return nil, err
		}
	} else if err := p.listenCallback(); err != nil {
		return nil, err
	}
	p.sessions[state] = s
	s.timer = time.AfterFunc(5*time.Minute, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.sessions, state)
		removeCallback(s.callbackFile)
	})
	return object{"Provider": provider, "URL": loginURL, "State": state, "ExpiresAt": time.Now().UTC().Add(5 * time.Minute)}, nil
}

const callbackURL = "http://127.0.0.1:1445/callback"

func (p *Plugin) listenCallback() error {
	if p.sharedServer != nil {
		return nil
	}
	addr := "127.0.0.1:1445"
	if os.Getenv("CMDC_CALLBACK_CONTAINER") == "1" {
		addr = "0.0.0.0:1445"
	}
	l, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	server := &http.Server{ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, MaxHeaderBytes: 16384, Handler: http.HandlerFunc(p.callback)}
	p.sharedServer = server
	go server.Serve(l)
	return nil
}

func removeCallback(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

func (s *session) confirm(state string) {
	if s.status != "pending" || (s.receipt == "" && s.helperKey == nil) {
		return
	}
	raw := readCallbackFile(s.callbackFile)
	var result struct{ State, Code string }
	if json.Unmarshal(raw, &result) != nil || result.State != state {
		return
	}
	if s.helperKey != nil {
		c, ok := openHelperPayload(s.helperKey, state, result.Code)
		if !ok {
			return
		}
		c.Type = provider
		c.AuthenticatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		storage, _ := json.Marshal(c)
		s.record = auth(c, "", storage)
		clear(s.helperKey)
		s.helperKey = nil
	} else if subtle.ConstantTimeCompare([]byte(result.Code), []byte(s.receipt)) != 1 {
		return
	}
	s.status = "success"
	removeCallback(s.callbackFile)
}
