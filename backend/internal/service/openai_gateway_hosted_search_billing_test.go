//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// OpenAI bills hosted web search per call. The Responses API reports each
// search as a web_search_call output item, so the item count must reach
// SearchCount for non-Grok accounts too (previously gated to account.IsGrok()).
func TestOpenAIHostedWebSearchCountedNonStreaming(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{
			"id":"resp_ws","object":"response","model":"gpt-5","status":"completed",
			"output":[
				{"type":"web_search_call","id":"ws_1","status":"completed"},
				{"type":"web_search_call","id":"ws_2","status":"completed"},
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
			],
			"usage":{"input_tokens":10,"output_tokens":5}
		}`)),
	}}
	svc, c, account := newOpenAIHostedSearchTestService(t, upstream)
	body := []byte(`{"model":"gpt-5","stream":false,"input":"search something"}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 2, result.SearchCount)
	require.Equal(t, 10, result.Usage.InputTokens)
}

func TestOpenAIHostedWebSearchCountedStreamingDedup(t *testing.T) {
	gin.SetMode(gin.TestMode)

	sse := "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ws\",\"object\":\"response\",\"status\":\"in_progress\"}}\n\n" +
		"data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"web_search_call\",\"id\":\"ws_1\",\"status\":\"completed\"}}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ws\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"web_search_call\",\"id\":\"ws_1\",\"status\":\"completed\"},{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}}
	svc, c, account := newOpenAIHostedSearchTestService(t, upstream)
	body := []byte(`{"model":"gpt-5","stream":true,"input":"search something"}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.SearchCount, "item.done + response.completed for the same id must count once")
}

// A client-declared function tool named web_search arrives as function_call,
// not web_search_call. Billing it would overcharge a tool the client ran itself.
func TestOpenAIClientWebSearchFunctionIsNotBilledAsHostedSearch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{
			"id":"resp_fn","object":"response","model":"gpt-5","status":"completed",
			"output":[
				{"type":"function_call","id":"fc_1","call_id":"call_1","name":"web_search","arguments":"{}"},
				{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
			],
			"usage":{"input_tokens":10,"output_tokens":5}
		}`)),
	}}
	svc, c, account := newOpenAIHostedSearchTestService(t, upstream)
	body := []byte(`{"model":"gpt-5","stream":false,"input":"call my tool"}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Zero(t, result.SearchCount)
}

func TestGroupSearchPricePer1kOpenAIUsesWebSearchPricePerCall(t *testing.T) {
	perCall := 0.02
	apiKey := &APIKey{Group: &Group{Platform: PlatformOpenAI, WebSearchPricePerCall: &perCall}}

	got := groupSearchPricePer1kFromAPIKey(apiKey)
	require.NotNil(t, got)
	require.InDelta(t, 20.0, *got, 1e-9, "explicit web_search_price_per_call is converted to per-1k")

	apiKey.Group.WebSearchPricePerCall = nil
	got = groupSearchPricePer1kFromAPIKey(apiKey)
	require.NotNil(t, got)
	require.InDelta(t, defaultWebSearchPricePerCall*1000, *got, 1e-9, "OpenAI default is the official $10/1k")

	zero := 0.0
	apiKey.Group.SearchPricePer1k = &zero
	got = groupSearchPricePer1kFromAPIKey(apiKey)
	require.NotNil(t, got)
	require.Zero(t, *got, "explicit per-1k price always wins, including free")

	grok := &APIKey{Group: &Group{Platform: PlatformGrok}}
	require.Nil(t, groupSearchPricePer1kFromAPIKey(grok), "Grok keeps the existing default resolution")
}

func newOpenAIHostedSearchTestService(t *testing.T, upstream *httpUpstreamRecorder) (*OpenAIGatewayService, *gin.Context, *Account) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}

	account := &Account{
		ID:          7001,
		Name:        "openai-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://example.com",
		},
		Extra: map[string]any{"use_responses_api": true},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	return svc, c, account
}
