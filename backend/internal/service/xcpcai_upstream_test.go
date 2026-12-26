package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type xcpcaiSummaryHTTPStub struct {
	mu       sync.Mutex
	requests []*http.Request
	body     string
	status   int
}

func (s *xcpcaiSummaryHTTPStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.mu.Lock()
	s.requests = append(s.requests, req.Clone(context.Background()))
	s.mu.Unlock()
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.body)),
	}, nil
}

func (s *xcpcaiSummaryHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func xcpcaiTestPricing() *PricingService {
	return &PricingService{pricingData: map[string]*LiteLLMModelPricing{
		"gpt-6.3-astra": {
			InputCostPerToken:       8e-6,
			OutputCostPerToken:      40e-6,
			CacheReadInputTokenCost: 0.4e-6,
		},
		"gpt-6-astra": {
			InputCostPerToken:       10e-6,
			OutputCostPerToken:      50e-6,
			CacheReadInputTokenCost: 1e-6,
		},
	}}
}

func xcpcaiTestSummaryBody() string {
	return `{"account":{"balanceUsd":3.5},"availableModels":[
		{"modelId":"gpt-6.3-astra","displayName":"gpt-6.3-astra","inputPrice":0.4,"outputPrice":2,"cachedPrice":0.02,"source":"pool"},
		{"modelId":"gpt-6-astra","displayName":"gpt-6-astra","inputPrice":1,"outputPrice":5,"cachedPrice":0.1,"source":"pool"},
		{"modelId":"mismatch-model","displayName":"mismatch-model","inputPrice":0.4,"outputPrice":9,"source":"pool"},
		{"modelId":"unknown-model","displayName":"unknown-model","inputPrice":0.1,"outputPrice":0.5,"source":"pool"},
		{"modelId":"no-prices","displayName":"no-prices","source":"pool"}
	]}`
}

func xcpcaiTestAccount() *Account {
	return &Account{
		ID:       11,
		Name:     "xcpcai",
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Status:   StatusActive,
		Credentials: map[string]any{
			"base_url":                     "https://xcpcai.com/v1",
			"api_key":                      "sk-upstream",
			XcpcaiPortalTokenCredentialKey: "pat-test-token",
		},
		Extra: map[string]any{
			XcpcaiUpstreamEnabledExtraKey:          true,
			XcpcaiRateModelExtraKey:                "gpt-6.3-astra",
			UpstreamBillingProbeEnabledExtraKey:    true,
			UpstreamBillingRateSyncEnabledExtraKey: true,
		},
	}
}

func newXcpcaiTestProbeService(repo AccountRepository, stub HTTPUpstream) *UpstreamBillingProbeService {
	svc := newUpstreamBillingProbeTestService(repo, stub, &upstreamBillingProbeSettingRepo{})
	svc.SetPricingService(xcpcaiTestPricing())
	return svc
}

func TestIsXcpcaiBaseURLAndSummaryURL(t *testing.T) {
	require.True(t, IsXcpcaiBaseURL("https://xcpcai.com/v1"))
	require.True(t, IsXcpcaiBaseURL("xcpcai.com"))
	require.True(t, IsXcpcaiBaseURL("https://relay.xcpcai.com/v1/"))
	require.False(t, IsXcpcaiBaseURL("https://newapi.example.com/v1"))
	require.False(t, IsXcpcaiBaseURL(""))

	require.Equal(t, "https://xcpcai.com/api/portal/gateway/summary", xcpcaiSummaryURL("https://xcpcai.com/v1"))
	require.Equal(t, "https://xcpcai.com/api/portal/gateway/summary", xcpcaiSummaryURL("https://xcpcai.com/v1/"))
	require.Equal(t, "https://xcpcai.com/api/portal/gateway/summary", xcpcaiSummaryURL("https://xcpcai.com"))
}

func TestListXcpcaiModelRatiosUsesBearerTokenAndComputesMultipliers(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	svc := newXcpcaiTestProbeService(&upstreamBillingProbeAccountRepo{}, stub)

	models, err := svc.ListXcpcaiModelRatios(context.Background(), xcpcaiTestAccount())
	require.NoError(t, err)
	require.Len(t, models, 2)
	require.Equal(t, "gpt-6-astra", models[0].ModelID)
	require.InDelta(t, 0.1, models[0].Ratio, 1e-9)
	require.Equal(t, "gpt-6.3-astra", models[1].ModelID)
	require.InDelta(t, 0.05, models[1].Ratio, 1e-9)
	require.InDelta(t, 0.4, models[1].InputPrice, 1e-9)
	require.InDelta(t, 2, models[1].OutputPrice, 1e-9)
	require.InDelta(t, 0.02, models[1].CachedPrice, 1e-9)

	require.Len(t, stub.requests, 1)
	req := stub.requests[0]
	require.Equal(t, http.MethodGet, req.Method)
	require.Equal(t, "https://xcpcai.com/api/portal/gateway/summary", req.URL.String())
	require.Equal(t, "Bearer pat-test-token", req.Header.Get("Authorization"))
}

func TestResolveXcpcaiRateMultiplierSelectsConfiguredModel(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	svc := newXcpcaiTestProbeService(&upstreamBillingProbeAccountRepo{}, stub)
	account := xcpcaiTestAccount()

	ratio, err := svc.ResolveXcpcaiRateMultiplier(context.Background(), account)
	require.NoError(t, err)
	require.InDelta(t, 0.05, ratio, 1e-9)

	account.Extra[XcpcaiRateModelExtraKey] = "missing-model"
	_, err = svc.ResolveXcpcaiRateMultiplier(context.Background(), account)
	require.Error(t, err)
}

func TestXcpcaiProbeSynthesizesBillingAndSyncsRate(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	account := xcpcaiTestAccount()
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newXcpcaiTestProbeService(repo, stub)

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.NotNil(t, snapshot.SyncedRateMultiplier)
	require.InDelta(t, 0.05, *snapshot.SyncedRateMultiplier, 1e-9)
	require.NotNil(t, repo.accounts[account.ID].RateMultiplier)
	require.InDelta(t, 0.05, *repo.accounts[account.ID].RateMultiplier, 1e-9)

	require.Len(t, stub.requests, 1)
	require.Equal(t, "https://xcpcai.com/api/portal/gateway/summary", stub.requests[0].URL.String())
}

func TestXcpcaiProbeStoresBalanceUsd(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	account := xcpcaiTestAccount()
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newXcpcaiTestProbeService(repo, stub)

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Equal(t, 3.5, snapshot.Data[upstreamBalanceDataKey])
	require.Equal(t, "USD", snapshot.Data[upstreamBalanceUnitDataKey])
	require.NotEmpty(t, snapshot.Data[upstreamBalanceObservedAtDataKey])
	require.Len(t, stub.requests, 1)
}

func TestXcpcaiProbePreservesBalanceWhenBalanceUsdMissing(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	account := xcpcaiTestAccount()
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newXcpcaiTestProbeService(repo, stub)
	_, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)

	stub.body = `{"availableModels":[{"modelId":"gpt-6.3-astra","displayName":"gpt-6.3-astra","inputPrice":0.4,"outputPrice":2,"cachedPrice":0.02,"source":"pool"}]}`
	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Equal(t, 3.5, snapshot.Data[upstreamBalanceDataKey])
}

func TestXcpcaiProbeFailsWhenSelectedModelMissing(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: `{"availableModels":[{"modelId":"gpt-6-astra","inputPrice":1,"outputPrice":5}]}`}
	account := xcpcaiTestAccount()
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newXcpcaiTestProbeService(repo, stub)

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusFailed, snapshot.Status)
	require.Equal(t, "selected_rate_model_unavailable", snapshot.LastError)
}

func TestCreateAccountXcpcaiRequiresTokenAndRateModel(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	repo := &upstreamBillingProbeAccountRepo{}
	adminSvc := &adminServiceImpl{accountRepo: repo}
	AttachXcpcaiProbe(adminSvc, newXcpcaiTestProbeService(repo, stub))

	credentials := map[string]any{
		"base_url":                     "https://xcpcai.com/v1",
		"api_key":                      "sk-upstream",
		XcpcaiPortalTokenCredentialKey: "pat-test-token",
		NewAPIAccessTokenCredentialKey: "newapi-token",
		NewAPIUserIDCredentialKey:      "34",
	}
	_, err := adminSvc.CreateAccount(context.Background(), &CreateAccountInput{
		Name:                 "xcpcai",
		Platform:             PlatformOpenAI,
		Type:                 AccountTypeAPIKey,
		Credentials:          credentials,
		SkipDefaultGroupBind: true,
		Extra:                map[string]any{XcpcaiUpstreamEnabledExtraKey: true},
	})
	require.ErrorIs(t, err, ErrXcpcaiUpstreamIncomplete)

	created, err := adminSvc.CreateAccount(context.Background(), &CreateAccountInput{
		Name:                 "xcpcai",
		Platform:             PlatformOpenAI,
		Type:                 AccountTypeAPIKey,
		Credentials:          credentials,
		SkipDefaultGroupBind: true,
		Extra: map[string]any{
			XcpcaiRateModelExtraKey: "gpt-6.3-astra",
		},
	})
	require.NoError(t, err)
	require.Equal(t, true, created.Extra[XcpcaiUpstreamEnabledExtraKey])
	require.Equal(t, "gpt-6.3-astra", created.Extra[XcpcaiRateModelExtraKey])
	require.Equal(t, true, created.Extra[UpstreamBillingProbeEnabledExtraKey])
	require.Equal(t, true, created.Extra[UpstreamBillingRateSyncEnabledExtraKey])
	require.NotContains(t, created.Extra, NewAPIUpstreamEnabledExtraKey)
	require.NotContains(t, created.Credentials, NewAPIAccessTokenCredentialKey)
	require.NotContains(t, created.Credentials, NewAPIUserIDCredentialKey)
	require.NotNil(t, created.RateMultiplier)
	require.InDelta(t, 0.05, *created.RateMultiplier, 1e-9)
	require.Len(t, stub.requests, 1)
}

func TestUpdateAccountXcpcaiDisableClearsConfigAndRateSync(t *testing.T) {
	stub := &xcpcaiSummaryHTTPStub{body: xcpcaiTestSummaryBody()}
	account := xcpcaiTestAccount()
	account.Credentials["api_key"] = "sk-upstream"
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	adminSvc := &adminServiceImpl{accountRepo: repo}
	AttachXcpcaiProbe(adminSvc, newXcpcaiTestProbeService(repo, stub))

	_, err := adminSvc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
		Credentials: map[string]any{"base_url": "https://xcpcai.com/v1", "api_key": "sk-upstream"},
		Extra:       map[string]any{XcpcaiRateModelExtraKey: ""},
	})
	require.ErrorIs(t, err, ErrXcpcaiUpstreamIncomplete)

	updated, err := adminSvc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
		Credentials: map[string]any{"base_url": "https://newapi.example.com/v1", "api_key": "sk-upstream"},
		Extra:       map[string]any{},
	})
	require.NoError(t, err)
	require.NotContains(t, updated.Extra, XcpcaiUpstreamEnabledExtraKey)
	require.NotContains(t, updated.Extra, XcpcaiRateModelExtraKey)
	require.NotContains(t, updated.Credentials, XcpcaiPortalTokenCredentialKey)
	require.Equal(t, false, updated.Extra[UpstreamBillingRateSyncEnabledExtraKey])
}
