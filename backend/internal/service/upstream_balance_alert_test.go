package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type balanceAlertHTTPStub struct {
	mu      sync.Mutex
	balance string
}

func (s *balanceAlertHTTPStub) setBalance(balance string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.balance = balance
}

func (s *balanceAlertHTTPStub) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req != nil && req.URL != nil && strings.HasSuffix(req.URL.Path, "/v1/usage") {
		s.mu.Lock()
		balance := s.balance
		s.mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"mode":"unrestricted","balance":` + balance + `,"unit":"USD"}`)),
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{
			"object":"sub2api.key_billing",
			"schema_version":1,
			"billing_scope":"token",
			"group_rate_multiplier":0.8,
			"resolved_rate_multiplier":0.8,
			"peak_rate_enabled":false,
			"effective_rate_multiplier":0.8,
			"observed_at":"2026-07-13T01:00:00Z"
		}`)),
	}, nil
}

func (s *balanceAlertHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func newBalanceAlertTestAccount(balance string) *Account {
	return &Account{
		ID:          21,
		Name:        "主账号",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Concurrency: 2,
		Credentials: map[string]any{
			"api_key":  "sk-sensitive",
			"base_url": "https://upstream.example/v1",
		},
		Extra: map[string]any{
			UpstreamBillingProbeEnabledExtraKey: true,
			UpstreamBalanceAlertEnabledExtraKey: true,
		},
	}
}

func newBalanceAlertSettingRepo(webhookURL string, threshold float64) *upstreamBillingProbeSettingRepo {
	return &upstreamBillingProbeSettingRepo{values: map[string]string{
		SettingKeyUpstreamBillingProbeSettings: fmt.Sprintf(
			`{"enabled":true,"interval_minutes":30,"dingtalk_webhook_url":%q,"dingtalk_webhook_secret":"SECtest","balance_alert_threshold":%v}`,
			webhookURL, threshold,
		),
	}}
}

func TestSignDingTalkWebhookURL(t *testing.T) {
	fixed := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signed, err := signDingTalkWebhookURL("https://oapi.dingtalk.com/robot/send?access_token=abc", "SECtest", fixed)
	require.NoError(t, err)
	parsed, err := url.Parse(signed)
	require.NoError(t, err)
	require.Equal(t, "abc", parsed.Query().Get("access_token"))
	timestamp := strconv.FormatInt(fixed.UnixMilli(), 10)
	require.Equal(t, timestamp, parsed.Query().Get("timestamp"))
	mac := hmac.New(sha256.New, []byte("SECtest"))
	_, _ = mac.Write([]byte(timestamp + "\nSECtest"))
	require.Equal(t, base64.StdEncoding.EncodeToString(mac.Sum(nil)), parsed.Query().Get("sign"))

	unsigned, err := signDingTalkWebhookURL("https://oapi.dingtalk.com/robot/send?access_token=abc", "  ", fixed)
	require.NoError(t, err)
	require.Equal(t, "https://oapi.dingtalk.com/robot/send?access_token=abc", unsigned)
}

func TestUpstreamBalanceAlertSendsDingTalkAndDeduplicates(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	upstream := &balanceAlertHTTPStub{balance: "12.5"}
	account := newBalanceAlertTestAccount("12.5")
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, newBalanceAlertSettingRepo(server.URL, 20))

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Equal(t, true, snapshot.Data[upstreamBalanceAlertBelowDataKey])
	require.Equal(t, 20.0, snapshot.Data[upstreamBalanceAlertThresholdDataKey])

	mu.Lock()
	require.Len(t, bodies, 1)
	require.Len(t, queries, 1)
	var payload struct {
		MsgType string `json:"msgtype"`
		Text    struct {
			Content string `json:"content"`
		} `json:"text"`
	}
	require.NoError(t, json.Unmarshal([]byte(bodies[0]), &payload))
	mu.Unlock()
	query, err := url.ParseQuery(queries[0])
	require.NoError(t, err)
	require.NotEmpty(t, query.Get("timestamp"))
	require.NotEmpty(t, query.Get("sign"))
	require.Equal(t, "text", payload.MsgType)
	require.Contains(t, payload.Text.Content, "主账号")
	require.Contains(t, payload.Text.Content, "$12.50")
	require.Contains(t, payload.Text.Content, "$20.00")

	// Still below threshold: no duplicate alert.
	_, err = svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	mu.Lock()
	require.Len(t, bodies, 1)
	mu.Unlock()

	// Recover above threshold resets state.
	upstream.setBalance("30")
	snapshot, err = svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	_, hasBelow := snapshot.Data[upstreamBalanceAlertBelowDataKey]
	require.False(t, hasBelow)

	// Drop below threshold again sends a fresh alert.
	upstream.setBalance("8")
	_, err = svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	mu.Lock()
	require.Len(t, bodies, 2)
	mu.Unlock()
}

func TestUpstreamBalanceAlertRetriesWhenDingTalkFails(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		call := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if call == 1 {
			_, _ = w.Write([]byte(`{"errcode":310000,"errmsg":"sign not match"}`))
			return
		}
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	upstream := &balanceAlertHTTPStub{balance: "1"}
	account := newBalanceAlertTestAccount("1")
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, newBalanceAlertSettingRepo(server.URL, 5))

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	_, hasBelow := snapshot.Data[upstreamBalanceAlertBelowDataKey]
	require.False(t, hasBelow)

	_, err = svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	mu.Lock()
	require.Equal(t, 2, calls)
	mu.Unlock()
}

func TestUpstreamBalanceAlertDisabledPerAccountByDefault(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	upstream := &balanceAlertHTTPStub{balance: "0"}
	account := newBalanceAlertTestAccount("0")
	delete(account.Extra, UpstreamBalanceAlertEnabledExtraKey)
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, newBalanceAlertSettingRepo(server.URL, 20))

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	_, hasBelow := snapshot.Data[upstreamBalanceAlertBelowDataKey]
	require.False(t, hasBelow)
	mu.Lock()
	require.Zero(t, calls)
	mu.Unlock()
}

func TestUpstreamBalanceAlertDisabledWithoutWebhookOrThreshold(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	for _, settings := range []*upstreamBillingProbeSettingRepo{
		newBalanceAlertSettingRepo("", 20),
		newBalanceAlertSettingRepo(server.URL, 0),
	} {
		upstream := &balanceAlertHTTPStub{balance: "0"}
		account := newBalanceAlertTestAccount("0")
		repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
		svc := newUpstreamBillingProbeTestService(repo, upstream, settings)
		snapshot, err := svc.ProbeAccount(context.Background(), account.ID)
		require.NoError(t, err)
		require.NotNil(t, snapshot)
	}
	mu.Lock()
	require.Zero(t, calls)
	mu.Unlock()
}
