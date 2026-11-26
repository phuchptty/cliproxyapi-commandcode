package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const apiOrigin = "https://api.commandcode.ai"
const accountPath = "/v0/management/plugins/commandcode/account"

type accountIdentity struct {
	Success *bool `json:"success,omitempty"`
	User    *struct {
		ID       string `json:"id,omitempty"`
		Name     string `json:"name,omitempty"`
		UserName string `json:"userName,omitempty"`
		Email    string `json:"email,omitempty"`
	} `json:"user,omitempty"`
	Org *struct {
		ID    string `json:"id,omitempty"`
		Name  string `json:"name,omitempty"`
		Login string `json:"login,omitempty"`
	} `json:"org,omitempty"`
	OrgLimits []orgLimit `json:"orgLimits,omitempty"`
}

type orgLimit struct {
	Scope         string   `json:"scope,omitempty"`
	Model         string   `json:"model,omitempty"`
	ModelLabel    string   `json:"modelLabel,omitempty"`
	Spent         *float64 `json:"spent,omitempty"`
	Limit         *float64 `json:"limit,omitempty"`
	ResetInterval string   `json:"resetInterval,omitempty"`
	ResetAt       string   `json:"resetAt,omitempty"`
	Exceeded      bool     `json:"exceeded,omitempty"`
}

type usageWindow struct {
	Used    *float64        `json:"used,omitempty"`
	Cap     *float64        `json:"cap,omitempty"`
	ResetAt json.RawMessage `json:"resetAt,omitempty"`
}

type accountCredits struct {
	Credits *struct {
		PlanID    string   `json:"planId,omitempty"`
		Monthly   *float64 `json:"monthlyCredits,omitempty"`
		Purchased *float64 `json:"purchasedCredits,omitempty"`
		Free      *float64 `json:"freeCredits,omitempty"`
	} `json:"credits,omitempty"`
	WindowLimits *struct {
		FiveHour *usageWindow `json:"fiveHour,omitempty"`
		Weekly   *usageWindow `json:"weekly,omitempty"`
	} `json:"windowLimits,omitempty"`
}

type accountSubscription struct {
	Data *struct {
		PlanID             string `json:"planId,omitempty"`
		Status             string `json:"status,omitempty"`
		CurrentPeriodStart string `json:"currentPeriodStart,omitempty"`
		CurrentPeriodEnd   string `json:"currentPeriodEnd,omitempty"`
	} `json:"data"`
}

type usageSummary struct {
	TotalCost   *float64 `json:"totalCost,omitempty"`
	TotalCount  *int64   `json:"totalCount,omitempty"`
	PeriodBasis string   `json:"periodBasis,omitempty"`
}

type accountUsage struct {
	Account      *accountIdentity     `json:"account"`
	Credits      *accountCredits      `json:"credits,omitempty"`
	Subscription *accountSubscription `json:"subscription,omitempty"`
	Usage        *usageSummary        `json:"usage,omitempty"`
	Errors       map[string]string    `json:"errors,omitempty"`
}

func (p *Plugin) readAccount(callbackID string, storage []byte) (accountUsage, error) {
	var usage accountUsage
	var c credential
	if err := json.Unmarshal(storage, &c); err != nil || strings.TrimSpace(c.APIKey) == "" || (c.Type != "" && c.Type != provider) {
		return usage, errors.New("invalid CommandCode credential")
	}
	if p.hostCall == nil || callbackID == "" {
		return usage, errors.New("CPA HTTP callback is unavailable")
	}

	get := func(path string, query url.Values, dst any) error {
		endpoint := apiOrigin + path
		if len(query) != 0 {
			endpoint += "?" + query.Encode()
		}
		var reply struct {
			StatusCode int
			Body       []byte
		}
		request := object{
			"host_callback_id": callbackID,
			"method":           http.MethodGet,
			"url":              endpoint,
			"headers":          http.Header{"Authorization": {"Bearer " + c.APIKey}, "User-Agent": {"cli"}, "Accept": {"application/json"}},
		}
		if err := p.hostCall("host.http.do", request, &reply); err != nil {
			return errors.New("CommandCode request failed")
		}
		if reply.StatusCode != http.StatusOK {
			return fmt.Errorf("CommandCode returned HTTP %d", reply.StatusCode)
		}
		if err := json.Unmarshal(reply.Body, dst); err != nil {
			return errors.New("CommandCode returned an invalid response")
		}
		return nil
	}

	var identity *accountIdentity
	if err := get("/alpha/whoami", url.Values{"limits": {"1"}}, &identity); err != nil {
		return usage, fmt.Errorf("account identity: %w", err)
	}
	if identity == nil || (identity.Success != nil && !*identity.Success) || (identity.User == nil && identity.Org == nil) {
		return usage, errors.New("CommandCode did not return an account identity")
	}
	usage.Account = identity
	query := make(url.Values)
	if identity.Org != nil && identity.Org.ID != "" {
		query.Set("orgId", identity.Org.ID)
	}
	usage.Errors = make(map[string]string)
	if err := get("/alpha/billing/credits", query, &usage.Credits); err != nil {
		usage.Credits = nil
		usage.Errors["credits"] = err.Error()
	}
	if err := get("/alpha/billing/subscriptions", query, &usage.Subscription); err != nil {
		usage.Subscription = nil
		usage.Errors["subscription"] = err.Error()
	}
	if usage.Subscription != nil && usage.Subscription.Data != nil && usage.Subscription.Data.CurrentPeriodStart != "" {
		query.Set("since", usage.Subscription.Data.CurrentPeriodStart)
	}
	if err := get("/alpha/usage/summary", query, &usage.Usage); err != nil {
		usage.Usage = nil
		usage.Errors["usage"] = err.Error()
	}
	return usage, nil
}

func (p *Plugin) accountDetails(callbackID, authIndex string) object {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return accountResponse(http.StatusBadRequest, object{"error": "auth_index is required"})
	}
	if p.hostCall == nil || callbackID == "" {
		return accountResponse(http.StatusBadGateway, object{"error": "CPA host callbacks are unavailable"})
	}
	selection := object{"auth_index": authIndex, "host_callback_id": callbackID}
	var runtime struct {
		Auth struct {
			Provider string `json:"provider"`
		} `json:"auth"`
	}
	if err := p.hostCall("host.auth.get_runtime", selection, &runtime); err != nil || runtime.Auth.Provider != provider {
		return accountResponse(http.StatusNotFound, object{"error": "CommandCode credential not found"})
	}
	var stored struct {
		JSON json.RawMessage `json:"json"`
	}
	if err := p.hostCall("host.auth.get", selection, &stored); err != nil {
		return accountResponse(http.StatusNotFound, object{"error": "CommandCode credential file not found"})
	}
	usage, err := p.readAccount(callbackID, stored.JSON)
	if err != nil {
		return accountResponse(http.StatusBadGateway, object{"error": err.Error()})
	}
	return accountResponse(http.StatusOK, usage)
}

func accountResponse(status int, body any) object {
	raw, _ := json.Marshal(body)
	return object{"StatusCode": status, "Headers": http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, "Body": raw}
}

func (p *Plugin) fetchQuota(raw []byte) (object, error) {
	var req struct {
		Provider       string `json:"provider"`
		StorageJSON    []byte `json:"storage_json"`
		HostCallbackID string `json:"host_callback_id"`
	}
	if err := json.Unmarshal(raw, &req); err != nil || req.Provider != provider {
		return nil, errors.New("a CommandCode credential is required")
	}
	usage, err := p.readAccount(req.HostCallbackID, req.StorageJSON)
	if err != nil {
		return nil, err
	}
	result := object{}
	var planID string
	var summary []object
	var buckets []object
	if usage.Credits != nil {
		if c := usage.Credits.Credits; c != nil {
			planID = c.PlanID
			addMoney(&summary, "monthly_credits", "Monthly credits remaining", c.Monthly)
			addMoney(&summary, "purchased_credits", "Purchased credits remaining", c.Purchased)
			addMoney(&summary, "free_credits", "Free credits remaining", c.Free)
		}
		if limits := usage.Credits.WindowLimits; limits != nil {
			addLimit(&buckets, "5-hour", limits.FiveHour)
			addLimit(&buckets, "Weekly", limits.Weekly)
		}
	}
	if usage.Subscription != nil && usage.Subscription.Data != nil && usage.Subscription.Data.PlanID != "" {
		planID = usage.Subscription.Data.PlanID
	}
	if planID != "" {
		result["subscription"] = object{"plan": planID, "tierId": planID}
	}
	if usage.Usage != nil {
		addMoney(&summary, "usage_cost", "Usage cost", usage.Usage.TotalCost)
		if usage.Usage.TotalCount != nil {
			summary = append(summary, object{"key": "usage_requests", "label": "Requests", "value": *usage.Usage.TotalCount, "format": "number"})
		}
	}
	if len(summary) > 0 {
		result["summary"] = summary
	}
	var groups []object
	if len(buckets) > 0 {
		groups = append(groups, object{"displayName": "Rolling limits", "buckets": buckets})
	}
	var orgBuckets []object
	for _, limit := range usage.Account.OrgLimits {
		if limit.Limit == nil || limit.Spent == nil {
			continue
		}
		label := "Org-wide"
		if limit.Scope == "model" {
			label = firstNonEmpty(limit.ModelLabel, limit.Model, "Model")
		}
		var fraction float64
		if *limit.Limit > 0 && !limit.Exceeded {
			fraction = max(0, min(1, 1 - *limit.Spent / *limit.Limit))
		}
		orgBuckets = append(orgBuckets, object{"window": label, "remainingFraction": fraction, "resetTime": limit.ResetAt})
	}
	if len(orgBuckets) > 0 {
		groups = append(groups, object{"displayName": "Organization limits", "buckets": orgBuckets})
	}
	if len(groups) > 0 {
		result["groups"] = groups
	}
	if len(result) == 0 {
		return nil, errors.New("CommandCode quota data is unavailable")
	}
	return result, nil
}

func addMoney(summary *[]object, key, label string, amount *float64) {
	if amount != nil {
		*summary = append(*summary, object{"key": key, "label": label, "value": *amount, "format": "currency", "currency": "USD"})
	}
}

func addLimit(buckets *[]object, label string, window *usageWindow) {
	if window == nil || window.Cap == nil || *window.Cap <= 0 || window.Used == nil {
		return
	}
	fraction := max(0, min(1, 1 - *window.Used / *window.Cap))
	var resetTime string
	if json.Unmarshal(window.ResetAt, &resetTime) != nil {
		var millis int64
		if json.Unmarshal(window.ResetAt, &millis) == nil && millis > 0 {
			resetTime = time.UnixMilli(millis).UTC().Format(time.RFC3339)
		}
	}
	*buckets = append(*buckets, object{"window": label, "remainingFraction": fraction, "resetTime": resetTime})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
