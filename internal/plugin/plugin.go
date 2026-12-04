package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const provider = "commandcode"
const studio = "https://commandcode.ai"

type object = map[string]any
type HostCall func(method string, request, result any) error

// Plugin handles one CPA plugin instance and its login sessions.
type Plugin struct {
	version      string
	hostCall     HostCall
	mu           sync.Mutex
	sessions     map[string]*session
	sharedServer *http.Server
	catalog      modelCatalog
	cliSlots     chan struct{}
}

func New(version string, hostCall HostCall) *Plugin {
	return &Plugin{version: version, hostCall: hostCall, sessions: make(map[string]*session), cliSlots: make(chan struct{}, 4)}
}

func (p *Plugin) Call(method string, raw []byte) (any, error) {
	var req struct {
		State, FileName, AuthID, Path string
		Method, AuthProvider          string
		RawJSON, StorageJSON          []byte
		Host                          struct{ AuthDir string }
		Metadata                      object
		Attributes                    map[string]string
		Query                         url.Values
		HostCallbackID                string `json:"host_callback_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, errors.New("invalid request")
		}
	}
	switch method {
	case "plugin.register", "plugin.reconfigure":
		return object{
			"schema_version": 1,
			"metadata":       object{"Name": "CommandCode", "Version": p.version, "Author": "cpa-cmdc contributors", "GitHubRepository": "phuchptty/cliproxyapi-commandcode"},
			"capabilities": object{
				"auth_provider": true, "management_api": true, "quota_provider": true, "model_provider": true,
				"executor": true, "executor_model_scope": "oauth",
				"executor_input_formats":  []string{chatFormat},
				"executor_output_formats": []string{chatFormat},
			},
		}, nil
	case "plugin.shutdown":
		p.Close()
		return object{}, nil
	case "management.register":
		return object{
			"Resources": []object{{"Path": "/setup"}, {"Path": "/setup/helper.ps1"}},
			"Routes": []object{
				{"Method": http.MethodGet, "Path": accountPath},
				{"Method": http.MethodGet, "Path": catalogPath},
				{"Method": http.MethodPost, "Path": catalogPath + "/refresh"},
			},
		}, nil
	case "management.handle":
		if req.Path == accountPath {
			return p.accountDetails(req.HostCallbackID, req.Query.Get("auth_index")), nil
		}
		if req.Path == catalogPath || req.Path == catalogPath+"/refresh" {
			return p.catalogDetails(req.HostCallbackID, req.Method == http.MethodPost), nil
		}
		return helperResource(req.Path), nil
	case "model.static", "model.for_auth":
		if method == "model.for_auth" && !strings.EqualFold(req.AuthProvider, provider) {
			return object{}, nil
		}
		catalog, err := p.models(req.HostCallbackID, false)
		if err != nil {
			return nil, err
		}
		return object{"Provider": provider, "Models": catalog.Models}, nil
	case "auth.identifier", "quota.identifier", "executor.identifier":
		return object{"identifier": provider}, nil
	case "executor.execute", "executor.execute_stream":
		return p.execute(raw, method == "executor.execute_stream")
	case "executor.count_tokens", "executor.http_request":
		return nil, &ExecutionError{Code: "not_implemented", Message: "CommandCode does not support this executor operation", HTTPStatus: http.StatusNotImplemented}
	case "quota.describe":
		return object{"display_name": "CommandCode", "supported_providers": []string{provider}}, nil
	case "quota.fetch":
		return p.fetchQuota(raw)
	case "quota.reset":
		return nil, errors.New("CommandCode quota is read-only")
	case "auth.login.start":
		return p.start(req.Host.AuthDir)
	case "auth.login.poll":
		p.mu.Lock()
		defer p.mu.Unlock()
		s := p.sessions[req.State]
		if s == nil {
			return object{"Status": "error", "Message": "Unknown or expired login"}, nil
		}
		s.confirm(req.State)
		return object{"Status": s.status, "Auth": s.record, "Message": s.message}, nil
	case "auth.parse", "auth.refresh":
		storage := req.RawJSON
		if method == "auth.refresh" {
			storage = req.StorageJSON
		}
		var c credential
		err := json.Unmarshal(storage, &c)
		if method == "auth.parse" && (c.Type != provider && !(c.Type == "" && c.valid() && err == nil)) {
			return object{"Handled": false}, nil
		}
		if err != nil || !c.valid() || (c.Type != "" && c.Type != provider) {
			return nil, errors.New("invalid CommandCode credential")
		}
		file := ""
		if strings.TrimSpace(req.FileName) != "" {
			file = filepath.Base(req.FileName)
		}
		a := auth(c, file, storage)
		if method == "auth.parse" {
			return object{"Handled": true, "Auth": a}, nil
		}
		if req.AuthID != "" {
			a["ID"] = req.AuthID
			a["FileName"] = filepath.Base(req.AuthID)
		}
		if req.Metadata != nil {
			a["Metadata"] = req.Metadata
		}
		a["Attributes"] = req.Attributes
		return object{"Auth": a, "NextRefreshAfter": time.Now().UTC().Add(24 * time.Hour)}, nil
	default:
		return nil, errors.New("unsupported plugin method")
	}
}
