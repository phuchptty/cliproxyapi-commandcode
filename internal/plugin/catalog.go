package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"strings"
	"sync"
	"time"
)

const catalogPath = "/v0/management/plugins/commandcode/models"

type catalogModel struct {
	ID                       string
	Object                   string
	Created                  int64
	OwnedBy                  string
	Name                     string
	DisplayName              string
	Description              string
	ContextLength            int64
	MaxCompletionTokens      int64
	SupportedInputModalities []string
}

type catalogSnapshot struct {
	Provider    string         `json:"provider"`
	Version     string         `json:"catalogVersion,omitempty"`
	RefreshedAt time.Time      `json:"refreshedAt"`
	Models      []catalogModel `json:"models"`
}

type modelCatalog struct {
	mu        sync.Mutex
	snapshot  catalogSnapshot
	nextFetch time.Time
}

func (p *Plugin) models(callbackID string, force bool) (catalogSnapshot, error) {
	cache := &p.catalog
	cache.mu.Lock()
	defer cache.mu.Unlock()

	if !force && time.Now().Before(cache.nextFetch) {
		return cache.snapshot, nil
	}
	models, refreshAfter, err := p.fetchModels(callbackID)
	if err != nil {
		if !force && len(cache.snapshot.Models) > 0 {
			cache.nextFetch = time.Now().Add(30 * time.Second)
			return cache.snapshot, nil
		}
		return catalogSnapshot{}, err
	}
	models.RefreshedAt = time.Now().UTC()
	cache.snapshot = models
	cache.nextFetch = models.RefreshedAt.Add(refreshAfter)
	return models, nil
}

func (p *Plugin) fetchModels(callbackID string) (catalogSnapshot, time.Duration, error) {
	snapshot := catalogSnapshot{Provider: provider}
	if p.hostCall == nil {
		return snapshot, 0, errors.New("CPA HTTP callback is unavailable")
	}
	var upstream struct {
		CatalogVersion      string
		RefreshAfterSeconds int
		Data                []struct {
			ID              string
			Created         int64
			OwnedBy         string `json:"owned_by"`
			Name            string
			ContextLength   int64 `json:"context_length"`
			MaxOutputTokens int64
			InputModalities []string
			Display         struct {
				Label       string
				Description string
			}
		}
	}
	if err := p.readCatalog(callbackID, "?view=client", &upstream); err != nil {
		return snapshot, 0, err
	}
	snapshot.Version = upstream.CatalogVersion
	byID := make(map[string]catalogModel, len(upstream.Data))
	for _, item := range upstream.Data {
		id := strings.TrimSpace(item.ID)
		if _, seen := byID[id]; id == "" || seen {
			continue
		}
		model := catalogModel{
			ID:                       id,
			Object:                   "model",
			Created:                  item.Created,
			OwnedBy:                  firstNonEmpty(item.OwnedBy, provider),
			Name:                     id,
			DisplayName:              firstNonEmpty(item.Display.Label, item.Name, id),
			Description:              item.Display.Description,
			ContextLength:            item.ContextLength,
			MaxCompletionTokens:      item.MaxOutputTokens,
			SupportedInputModalities: item.InputModalities,
		}
		byID[id] = model
		snapshot.Models = append(snapshot.Models, model)
	}
	if len(snapshot.Models) == 0 {
		return snapshot, 0, errors.New("CommandCode returned no models")
	}
	seconds := upstream.RefreshAfterSeconds
	if seconds <= 0 {
		seconds = 300
	}
	return snapshot, time.Duration(max(30, min(seconds, 3600))) * time.Second, nil
}

func (p *Plugin) readCatalog(callbackID, query string, result any) error {
	var reply struct {
		StatusCode int
		Body       []byte
	}
	request := object{
		"host_callback_id": callbackID,
		"method":           http.MethodGet,
		"url":              apiOrigin + "/provider/v1/models" + query,
		"headers":          http.Header{"Accept": {"application/json"}},
	}
	if err := p.hostCall("host.http.do", request, &reply); err != nil {
		return errors.New("CommandCode catalog request failed")
	}
	if reply.StatusCode != http.StatusOK {
		return fmt.Errorf("CommandCode catalog returned HTTP %d", reply.StatusCode)
	}
	if err := json.Unmarshal(reply.Body, result); err != nil {
		return errors.New("CommandCode returned an invalid catalog")
	}
	return nil
}

func (p *Plugin) catalogDetails(callbackID string, force bool) object {
	snapshot, err := p.models(callbackID, force)
	if err != nil {
		return accountResponse(http.StatusBadGateway, object{"error": err.Error()})
	}
	return accountResponse(http.StatusOK, snapshot)
}
