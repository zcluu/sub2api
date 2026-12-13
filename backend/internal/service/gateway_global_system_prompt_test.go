package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAppendGlobalSystemPromptToBody_ResponsesString(t *testing.T) {
	body := []byte(`{"model":"gpt-6.1-sol","instructions":"You are helpful.","input":[{"type":"message","role":"user","content":"hi"}]}`)
	prompt := "Always answer in Chinese."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptOpenAI)
	require.Equal(t, "You are helpful.\n\nAlways answer in Chinese.", gjson.GetBytes(got, "instructions").String())
	require.Equal(t, "hi", gjson.GetBytes(got, "input.0.content").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptOpenAI)
	require.JSONEq(t, string(got), string(again), "injection must be idempotent")
}

func TestAppendGlobalSystemPromptToBody_ResponsesArray(t *testing.T) {
	body := []byte(`{"model":"gpt-6.1-sol","instructions":[{"type":"input_text","text":"Base rules"}],"input":[]}`)
	prompt := "Extra rule."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptOpenAI)
	parts := gjson.GetBytes(got, "instructions").Array()
	require.Len(t, parts, 2)
	require.Equal(t, "input_text", parts[1].Get("type").String())
	require.Equal(t, prompt, parts[1].Get("text").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptOpenAI)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_ResponsesWithoutInstructions(t *testing.T) {
	body := []byte(`{"model":"gpt-6.1-sol","input":[{"type":"message","role":"user","content":"hi"}]}`)
	prompt := "System rule."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptOpenAI)
	require.Equal(t, prompt, gjson.GetBytes(got, "instructions").String())
	require.Equal(t, "hi", gjson.GetBytes(got, "input.0.content").String())
}

func TestAppendGlobalSystemPromptToBody_ChatSystemString(t *testing.T) {
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"system","content":"Base"},{"role":"user","content":"hi"}]}`)
	prompt := "Extra."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptOpenAI)
	require.Equal(t, "Base\n\nExtra.", gjson.GetBytes(got, "messages.0.content").String())
	require.Equal(t, "user", gjson.GetBytes(got, "messages.1.role").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptOpenAI)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_ChatPrependsSystem(t *testing.T) {
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	prompt := "Only rule."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptOpenAI)
	require.Equal(t, "system", gjson.GetBytes(got, "messages.0.role").String())
	require.Equal(t, prompt, gjson.GetBytes(got, "messages.0.content").String())
	require.Equal(t, "user", gjson.GetBytes(got, "messages.1.role").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptOpenAI)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_ChatContentParts(t *testing.T) {
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"developer","content":[{"type":"text","text":"Base"}]},{"role":"user","content":"hi"}]}`)
	prompt := "Extra."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptOpenAI)
	require.Equal(t, prompt, gjson.GetBytes(got, "messages.0.content.1.text").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptOpenAI)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_AnthropicString(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4","system":"Base","messages":[{"role":"user","content":"hi"}]}`)
	prompt := "Extra."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptAnthropic)
	require.Equal(t, "Base\n\nExtra.", gjson.GetBytes(got, "system").String())
	require.Len(t, gjson.GetBytes(got, "messages").Array(), 1)

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptAnthropic)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_AnthropicBlocks(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4","system":[{"type":"text","text":"Base","cache_control":{"type":"ephemeral"}}],"messages":[]}`)
	prompt := "Extra."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptAnthropic)
	parts := gjson.GetBytes(got, "system").Array()
	require.Len(t, parts, 2)
	require.Equal(t, prompt, parts[1].Get("text").String())
	require.Equal(t, "ephemeral", parts[0].Get("cache_control.type").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptAnthropic)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_AnthropicWithoutSystem(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hi"}]}`)
	prompt := "Only rule."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptAnthropic)
	require.Equal(t, prompt, gjson.GetBytes(got, "system").String())
	require.Len(t, gjson.GetBytes(got, "messages").Array(), 1)
}

func TestAppendGlobalSystemPromptToBody_Gemini(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"Base"}]}}`)
	prompt := "Extra."

	got := appendGlobalSystemPromptToBody(body, prompt, globalPromptGemini)
	require.Equal(t, prompt, gjson.GetBytes(got, "systemInstruction.parts.1.text").String())

	again := appendGlobalSystemPromptToBody(got, prompt, globalPromptGemini)
	require.JSONEq(t, string(got), string(again))
}

func TestAppendGlobalSystemPromptToBody_AutoDetect(t *testing.T) {
	prompt := "Extra."
	cases := []struct {
		name   string
		body   string
		verify string
		want   string
	}{
		{"responses", `{"instructions":"Base","input":[]}`, "instructions", "Base\n\nExtra."},
		{"chat", `{"messages":[{"role":"system","content":"Base"}]}`, "messages.0.content", "Base\n\nExtra."},
		{"anthropic", `{"system":"Base","messages":[]}`, "system", "Base\n\nExtra."},
		{"gemini", `{"systemInstruction":{"parts":[{"text":"Base"}]},"contents":[]}`, "systemInstruction.parts.1.text", "Extra."},
		{"responses no instructions", `{"input":[]}`, "instructions", "Extra."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := appendGlobalSystemPromptToBody([]byte(tc.body), prompt, globalPromptAuto)
			require.Equal(t, tc.want, gjson.GetBytes(got, tc.verify).String())
		})
	}
}

func TestAppendGlobalSystemPromptToBody_EmptyPromptOrBody(t *testing.T) {
	body := []byte(`{"instructions":"Base","input":[]}`)
	require.JSONEq(t, string(body), string(appendGlobalSystemPromptToBody(body, "  ", globalPromptOpenAI)))
	require.Empty(t, appendGlobalSystemPromptToBody(nil, "Rule", globalPromptOpenAI))
}
