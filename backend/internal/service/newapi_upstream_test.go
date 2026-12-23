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

type newAPIGroupHTTPStub struct {
	mu       sync.Mutex
	requests []*http.Request
	body     string
	status   int
}

func (s *newAPIGroupHTTPStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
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

func (s *newAPIGroupHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func newAPIUpstreamTestAccount() *Account {
	return &Account{
		ID:       7,
		Name:     "newapi",
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Status:   StatusActive,
		Credentials: map[string]any{
			"base_url":                     "https://newapi.example.com/v1",
			NewAPIAccessTokenCredentialKey: "dashboard-token",
			NewAPIUserIDCredentialKey:      "34",
		},
		Extra: map[string]any{
			NewAPIUpstreamEnabledExtraKey: true,
			NewAPIGroupExtraKey:           "ChatGPT",
		},
	}
}

func TestNewAPIGroupsURLStripsV1Suffix(t *testing.T) {
	require.Equal(t, "https://newapi.example.com/api/user/self/groups", newAPIGroupsURL("https://newapi.example.com/v1"))
	require.Equal(t, "https://newapi.example.com/api/user/self/groups", newAPIGroupsURL("https://newapi.example.com/v1/"))
	require.Equal(t, "https://newapi.example.com/api/user/self/groups", newAPIGroupsURL("https://newapi.example.com"))
}

func TestListNewAPIGroupsUsesNewAPIHeadersAndSkipsInvalidRatios(t *testing.T) {
	stub := &newAPIGroupHTTPStub{body: `{"success":true,"data":{
		"ChatGPT":{"ratio":0.08,"desc":"ChatGPT group"},
		"Image":{"ratio":1},
		"default":{"ratio":1},
		"bad":{"ratio":"not-a-number"},
		"zero":{"ratio":0}
	}}`}
	svc := newUpstreamBillingProbeTestService(&upstreamBillingProbeAccountRepo{}, stub, &upstreamBillingProbeSettingRepo{})

	groups, err := svc.ListNewAPIGroups(context.Background(), newAPIUpstreamTestAccount())
	require.NoError(t, err)
	require.Len(t, groups, 3)
	require.Equal(t, "ChatGPT", groups[0].Name)
	require.InDelta(t, 0.08, groups[0].Ratio, 1e-9)
	require.Equal(t, "ChatGPT group", groups[0].Description)
	require.Equal(t, "Image", groups[1].Name)
	require.Equal(t, "default", groups[2].Name)

	require.Len(t, stub.requests, 1)
	req := stub.requests[0]
	require.Equal(t, http.MethodGet, req.Method)
	require.Equal(t, "https://newapi.example.com/api/user/self/groups", req.URL.String())
	require.Equal(t, "dashboard-token", req.Header.Get("Authorization"))
	require.Equal(t, "34", req.Header.Get("New-Api-User"))
}

func TestNewAPIUpstreamProbeSynthesizesBillingAndSyncsRate(t *testing.T) {
	stub := &newAPIGroupHTTPStub{body: `{"success":true,"data":{"ChatGPT":{"ratio":0.08}}}`}
	account := newAPIUpstreamTestAccount()
	account.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	account.Extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newUpstreamBillingProbeTestService(repo, stub, &upstreamBillingProbeSettingRepo{})

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.NotNil(t, snapshot.SyncedRateMultiplier)
	require.InDelta(t, 0.08, *snapshot.SyncedRateMultiplier, 1e-9)

	stored := repo.accounts[account.ID]
	require.NotNil(t, stored.RateMultiplier)
	require.InDelta(t, 0.08, *stored.RateMultiplier, 1e-9)

	require.Len(t, stub.requests, 1)
	require.Equal(t, "https://newapi.example.com/api/user/self/groups", stub.requests[0].URL.String())
}

func TestNewAPIUpstreamProbeRejectsOutOfRangeRatio(t *testing.T) {
	stub := &newAPIGroupHTTPStub{body: `{"success":true,"data":{"ChatGPT":{"ratio":150}}}`}
	account := newAPIUpstreamTestAccount()
	account.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	account.Extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newUpstreamBillingProbeTestService(repo, stub, &upstreamBillingProbeSettingRepo{})

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Nil(t, snapshot.SyncedRateMultiplier)
	require.Nil(t, repo.accounts[account.ID].RateMultiplier)
}

func TestNewAPIUpstreamProbeFailsWhenSelectedGroupMissing(t *testing.T) {
	stub := &newAPIGroupHTTPStub{body: `{"success":true,"data":{"default":{"ratio":1}}}`}
	account := newAPIUpstreamTestAccount()
	account.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newUpstreamBillingProbeTestService(repo, stub, &upstreamBillingProbeSettingRepo{})

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	require.Equal(t, UpstreamBillingProbeStatusFailed, snapshot.Status)
	require.Equal(t, "selected_group_unavailable", snapshot.LastError)
}

func TestCreateAccountNewAPIRequiresCompleteConfig(t *testing.T) {
	repo := &upstreamBillingProbeAccountRepo{}
	svc := &adminServiceImpl{accountRepo: repo}

	credentials := map[string]any{
		"base_url":                     "https://newapi.example.com/v1",
		"api_key":                      "sk-test",
		NewAPIAccessTokenCredentialKey: "tok",
		NewAPIUserIDCredentialKey:      "34",
	}

	_, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
		Name:                 "newapi",
		Platform:             PlatformOpenAI,
		Type:                 AccountTypeAPIKey,
		Credentials:          credentials,
		SkipDefaultGroupBind: true,
		Extra:                map[string]any{NewAPIUpstreamEnabledExtraKey: true},
	})
	require.ErrorIs(t, err, ErrNewAPIUpstreamIncomplete)

	created, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
		Name:                 "newapi",
		Platform:             PlatformOpenAI,
		Type:                 AccountTypeAPIKey,
		Credentials:          credentials,
		SkipDefaultGroupBind: true,
		Extra: map[string]any{
			NewAPIUpstreamEnabledExtraKey: true,
			NewAPIGroupExtraKey:           "ChatGPT",
		},
	})
	require.NoError(t, err)
	require.Equal(t, true, created.Extra[NewAPIUpstreamEnabledExtraKey])
	require.Equal(t, "ChatGPT", created.Extra[NewAPIGroupExtraKey])
	require.Equal(t, "tok", created.Credentials[NewAPIAccessTokenCredentialKey])
}

func TestUpdateAccountNewAPIRequiresCompleteConfig(t *testing.T) {
	account := newAPIUpstreamTestAccount()
	account.Credentials["api_key"] = "sk-test"
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := &adminServiceImpl{accountRepo: repo}

	_, err := svc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
		Extra: map[string]any{
			NewAPIUpstreamEnabledExtraKey: true,
			NewAPIGroupExtraKey:           "",
		},
	})
	require.ErrorIs(t, err, ErrNewAPIUpstreamIncomplete)
}

func TestUpdateAccountNewAPIDisableClearsConfigAndRateSync(t *testing.T) {
	account := newAPIUpstreamTestAccount()
	account.Credentials["api_key"] = "sk-test"
	account.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	account.Extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := &adminServiceImpl{accountRepo: repo}

	updated, err := svc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
		Extra: map[string]any{NewAPIUpstreamEnabledExtraKey: false},
	})
	require.NoError(t, err)
	require.NotContains(t, updated.Extra, NewAPIUpstreamEnabledExtraKey)
	require.NotContains(t, updated.Extra, NewAPIGroupExtraKey)
	require.NotContains(t, updated.Credentials, NewAPIAccessTokenCredentialKey)
	require.NotContains(t, updated.Credentials, NewAPIUserIDCredentialKey)
	require.Equal(t, false, updated.Extra[UpstreamBillingRateSyncEnabledExtraKey])
}
