package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/tidwall/gjson"
)

const (
	// xcpcai exposes a read-only portal summary endpoint authenticated by a
	// dashboard PAT. It lives alongside the forwarding api_key in credentials.
	XcpcaiPortalTokenCredentialKey = "xcpcai_portal_token"

	// Mode flag and the admin-chosen rate basis model live in accounts.extra.
	XcpcaiUpstreamEnabledExtraKey = "xcpcai_upstream_enabled"
	XcpcaiRateModelExtraKey       = "xcpcai_rate_model"

	xcpcaiSummaryPath      = "/api/portal/gateway/summary"
	xcpcaiRateRoundingStep = 0.0001
	xcpcaiPriceTolerance   = 0.01 // 1% relative tolerance across input/output/cached ratios
)

var (
	ErrXcpcaiUpstreamIncomplete = infraerrors.BadRequest(
		"XCPCAI_UPSTREAM_INCOMPLETE",
		"xcpcai upstream requires a portal access token and a rate basis model",
	)
	ErrXcpcaiModelRatiosFailed = infraerrors.New(
		http.StatusBadGateway,
		"XCPCAI_MODEL_RATIOS_FAILED",
		"Could not read model prices from the xcpcai upstream",
	)
)

// XcpcaiModelRatioInfo is one selectable model with its computed multiplier
// relative to sub2api's built-in model pricing.
type XcpcaiModelRatioInfo struct {
	ModelID     string  `json:"model_id"`
	DisplayName string  `json:"display_name"`
	InputPrice  float64 `json:"input_price"`
	OutputPrice float64 `json:"output_price"`
	CachedPrice float64 `json:"cached_price"`
	Ratio       float64 `json:"ratio"`
}

func IsXcpcaiBaseURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	return strings.Contains(host, "xcpcai")
}

func xcpcaiSummaryURL(baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	baseURL = strings.TrimSuffix(baseURL, "/v1")
	baseURL = strings.TrimRight(baseURL, "/")
	return baseURL + xcpcaiSummaryPath
}

func readXcpcaiBoolExtra(extra map[string]any, key string) bool {
	return readNewAPIBoolExtra(extra, key)
}

func isXcpcaiUpstreamEnabled(account *Account) bool {
	return account != nil && readXcpcaiBoolExtra(account.Extra, XcpcaiUpstreamEnabledExtraKey)
}

func isXcpcaiUpstreamAccount(account *Account) bool {
	return account != nil &&
		account.Type == AccountTypeAPIKey &&
		IsXcpcaiBaseURL(account.GetCredential("base_url")) &&
		strings.TrimSpace(account.GetCredential(XcpcaiPortalTokenCredentialKey)) != "" &&
		strings.TrimSpace(account.GetExtraString(XcpcaiRateModelExtraKey)) != ""
}

// xcpcaiUpstreamIdentity captures the xcpcai-specific fields so a token or
// basis-model swap can invalidate the cached billing snapshot on update.
func xcpcaiUpstreamIdentity(account *Account) map[string]any {
	identity := map[string]any{
		XcpcaiUpstreamEnabledExtraKey:  nil,
		XcpcaiRateModelExtraKey:        nil,
		XcpcaiPortalTokenCredentialKey: nil,
	}
	if account == nil {
		return identity
	}
	if account.Extra != nil {
		if value, ok := account.Extra[XcpcaiUpstreamEnabledExtraKey]; ok {
			identity[XcpcaiUpstreamEnabledExtraKey] = value
		}
		if value, ok := account.Extra[XcpcaiRateModelExtraKey]; ok {
			identity[XcpcaiRateModelExtraKey] = value
		}
	}
	if account.Credentials != nil {
		if value, ok := account.Credentials[XcpcaiPortalTokenCredentialKey]; ok {
			identity[XcpcaiPortalTokenCredentialKey] = value
		}
	}
	return identity
}

// doUpstreamDashboardGet performs the shared authenticated GET used by the
// NewAPI groups and xcpcai portal summary endpoints.
func (s *UpstreamBillingProbeService) doUpstreamDashboardGet(
	ctx context.Context, account *Account, buildURL func(string) string, headers map[string]string,
) ([]byte, error) {
	if account == nil || account.Type != AccountTypeAPIKey {
		return nil, ErrNewAPIUpstreamIncomplete
	}
	baseURL := strings.TrimSpace(account.GetCredential("base_url"))
	if baseURL == "" {
		return nil, errors.New("missing_base_url")
	}
	if s.accountTestService == nil || s.accountTestService.httpUpstream == nil {
		return nil, errors.New("transport_unavailable")
	}
	normalizedBaseURL, err := s.accountTestService.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, errors.New("invalid_base_url")
	}
	proxyURL := ""
	if account.ProxyID != nil {
		if account.Proxy == nil {
			return nil, errors.New("proxy_unavailable")
		}
		if account.Proxy.ID != *account.ProxyID {
			return nil, ErrUpstreamBillingProbeIdentityChanged
		}
		proxyURL = account.Proxy.URL()
	}
	probeCtx, cancel := context.WithTimeout(ctx, upstreamBillingProbeRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, buildURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, errors.New("request_build_failed")
	}
	profile := HTTPUpstreamProfileDefault
	if account.Platform == PlatformOpenAI {
		profile = HTTPUpstreamProfileOpenAI
	}
	req = req.WithContext(WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(req.Context(), profile)))
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	var tlsProfile *tlsfingerprint.Profile
	if s.accountTestService.tlsFPProfileService != nil {
		tlsProfile = s.accountTestService.tlsFPProfileService.ResolveTLSProfile(account)
	}
	resp, err := s.accountTestService.httpUpstream.DoWithTLS(req, proxyURL, account.ID, account.Concurrency, tlsProfile)
	if err != nil {
		return nil, errors.New("request_failed")
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.New("empty_response")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, errors.New("http_error")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, upstreamBillingProbeMaxBodyBytes+1))
	if err != nil {
		return nil, errors.New("response_read_failed")
	}
	if len(body) > upstreamBillingProbeMaxBodyBytes {
		return nil, errors.New("response_too_large")
	}
	return body, nil
}

// fetchXcpcaiSummary reads the portal summary once and returns both the
// computed model ratios and the account's USD balance.
func (s *UpstreamBillingProbeService) fetchXcpcaiSummary(ctx context.Context, account *Account) ([]XcpcaiModelRatioInfo, *float64, error) {
	if account == nil || account.Type != AccountTypeAPIKey {
		return nil, nil, ErrXcpcaiUpstreamIncomplete
	}
	portalToken := strings.TrimSpace(account.GetCredential(XcpcaiPortalTokenCredentialKey))
	if portalToken == "" {
		return nil, nil, ErrXcpcaiUpstreamIncomplete
	}
	baseURL := strings.TrimSpace(account.GetCredential("base_url"))
	if !IsXcpcaiBaseURL(baseURL) {
		return nil, nil, errors.New("invalid_base_url")
	}
	body, err := s.doUpstreamDashboardGet(ctx, account, xcpcaiSummaryURL, map[string]string{
		"Authorization": "Bearer " + portalToken,
	})
	if err != nil {
		return nil, nil, err
	}
	models := gjson.GetBytes(body, "availableModels")
	if !models.Exists() || !models.IsArray() {
		return nil, nil, errors.New("invalid_summary_response")
	}
	if s.pricingService == nil {
		return nil, nil, errors.New("pricing_unavailable")
	}
	var balance *float64
	if value := gjson.GetBytes(body, "account.balanceUsd"); value.Exists() && value.Type == gjson.Number {
		parsed := value.Float()
		if !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			balance = &parsed
		}
	}
	results := make([]XcpcaiModelRatioInfo, 0)
	models.ForEach(func(_, value gjson.Result) bool {
		ratio, ok := computeXcpcaiModelRatio(s.pricingService, value)
		if !ok {
			return true
		}
		results = append(results, ratio)
		return true
	})
	sort.Slice(results, func(i, j int) bool { return results[i].ModelID < results[j].ModelID })
	return results, balance, nil
}

// ListXcpcaiModelRatios reads the xcpcai portal summary and computes each
// model's multiplier against sub2api's deterministic built-in pricing.
func (s *UpstreamBillingProbeService) ListXcpcaiModelRatios(ctx context.Context, account *Account) ([]XcpcaiModelRatioInfo, error) {
	models, _, err := s.fetchXcpcaiSummary(ctx, account)
	return models, err
}

func computeXcpcaiModelRatio(pricing *PricingService, model gjson.Result) (XcpcaiModelRatioInfo, bool) {
	var info XcpcaiModelRatioInfo
	modelID := strings.TrimSpace(model.Get("modelId").String())
	if modelID == "" {
		return info, false
	}
	inPrice := model.Get("inputPrice")
	outPrice := model.Get("outputPrice")
	cachedPrice := model.Get("cachedPrice")
	if !inPrice.Exists() || inPrice.Type != gjson.Number || !outPrice.Exists() || outPrice.Type != gjson.Number {
		return info, false
	}
	info.ModelID = modelID
	info.DisplayName = strings.TrimSpace(model.Get("displayName").String())
	info.InputPrice = inPrice.Float()
	info.OutputPrice = outPrice.Float()
	if cachedPrice.Exists() && cachedPrice.Type == gjson.Number {
		info.CachedPrice = cachedPrice.Float()
	}

	// Deterministic lookup only: fuzzy family/openai fallbacks can attach an
	// unrelated price card and silently produce a bogus multiplier.
	card := pricing.GetIdentifiedModelPricing(modelID)
	if card == nil || card.TokenPricingAbsent {
		return info, false
	}
	dbInput := card.InputCostPerToken * 1e6
	dbOutput := card.OutputCostPerToken * 1e6
	dbCached := card.CacheReadInputTokenCost * 1e6
	if dbInput <= 0 || dbOutput <= 0 || info.InputPrice <= 0 || info.OutputPrice <= 0 {
		return info, false
	}
	ratios := []float64{info.InputPrice / dbInput, info.OutputPrice / dbOutput}
	if dbCached > 0 && info.CachedPrice > 0 {
		ratios = append(ratios, info.CachedPrice/dbCached)
	}
	base := ratios[0]
	if base <= 0 || math.IsNaN(base) || math.IsInf(base, 0) {
		return info, false
	}
	for _, candidate := range ratios[1:] {
		if candidate <= 0 || math.IsNaN(candidate) || math.IsInf(candidate, 0) {
			return info, false
		}
		if math.Abs(candidate-base)/base > xcpcaiPriceTolerance {
			return info, false
		}
	}
	sum := 0.0
	for _, candidate := range ratios {
		sum += candidate
	}
	ratio := math.Round((sum/float64(len(ratios)))/xcpcaiRateRoundingStep) * xcpcaiRateRoundingStep
	if ratio <= 0 || ratio > upstreamBillingRateSyncMaxMultiplier {
		return info, false
	}
	info.Ratio = ratio
	return info, true
}

// ResolveXcpcaiRateMultiplier computes the rate multiplier for the account's
// selected basis model. Used on account create/update to write the rate on save.
func (s *UpstreamBillingProbeService) ResolveXcpcaiRateMultiplier(ctx context.Context, account *Account) (float64, error) {
	if s == nil {
		return 0, errors.New("probe_unavailable")
	}
	models, err := s.ListXcpcaiModelRatios(ctx, account)
	if err != nil {
		return 0, err
	}
	selected := strings.TrimSpace(account.GetExtraString(XcpcaiRateModelExtraKey))
	for _, item := range models {
		if item.ModelID == selected {
			return item.Ratio, nil
		}
	}
	return 0, errors.New("selected_rate_model_unavailable")
}

// fetchXcpcaiBilling turns the selected model's computed ratio into the
// standard billing payload consumed by the existing probe/snapshot/rate-sync
// pipeline, so actual consumption keeps using accounts.rate_multiplier.
func (s *UpstreamBillingProbeService) fetchXcpcaiBilling(ctx context.Context, account *Account, now time.Time) (upstreamBillingReply, error) {
	var result upstreamBillingReply
	models, balance, err := s.fetchXcpcaiSummary(ctx, account)
	if err != nil {
		return result, err
	}
	selected := strings.TrimSpace(account.GetExtraString(XcpcaiRateModelExtraKey))
	for _, item := range models {
		if item.ModelID != selected {
			continue
		}
		payload, err := json.Marshal(map[string]any{
			"object":                    "sub2api.key_billing",
			"schema_version":            1,
			"billing_scope":             "token",
			"group_rate_multiplier":     item.Ratio,
			"resolved_rate_multiplier":  item.Ratio,
			"peak_rate_enabled":         false,
			"effective_rate_multiplier": item.Ratio,
			"observed_at":               now.UTC().Format(time.RFC3339Nano),
			"group_name":                item.ModelID,
			"group_description":         item.DisplayName,
		})
		if err != nil {
			return result, err
		}
		result.status = http.StatusOK
		result.body = payload
		result.balance = balance
		result.balanceUnit = "USD"
		return result, nil
	}
	return result, errors.New("selected_rate_model_unavailable")
}
