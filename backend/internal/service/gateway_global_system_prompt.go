package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Global system prompt injection is additive: the configured prompt is appended
// to the system text the client already sent, never used to replace it. The
// concrete JSON shape differs per upstream protocol, so the helper dispatches
// on the request body (with an optional protocol hint for ambiguous shapes).

const globalSystemPromptSeparator = "\n\n"

// globalSystemPromptProtocol narrows the dispatch for request bodies whose
// shape alone is ambiguous (Anthropic /messages also carries a messages array).
type globalSystemPromptProtocol string

const (
	globalPromptAuto      globalSystemPromptProtocol = ""
	globalPromptOpenAI    globalSystemPromptProtocol = "openai"
	globalPromptAnthropic globalSystemPromptProtocol = "anthropic"
	globalPromptGemini    globalSystemPromptProtocol = "gemini"
)

// appendGlobalSystemPromptToBody appends prompt to the system text of a request
// body. It is a no-op when disabled, empty, or when the same prompt is already
// present at the end of the system text (idempotent across retries/failover).
func appendGlobalSystemPromptToBody(body []byte, prompt string, protocol globalSystemPromptProtocol) []byte {
	prompt = strings.TrimSpace(prompt)
	if len(body) == 0 || prompt == "" {
		return body
	}

	switch protocol {
	case globalPromptAnthropic:
		return appendPromptToAnthropicSystem(body, prompt)
	case globalPromptGemini:
		return appendPromptToGeminiSystem(body, prompt)
	case globalPromptOpenAI:
		return appendPromptToOpenAISystem(body, prompt)
	default:
		return appendPromptToAutoSystem(body, prompt)
	}
}

// applyGlobalSystemPrompt reads the cached setting and appends the configured
// prompt to the request body. It is a no-op when the setting service is absent,
// the switch is off, or the prompt is empty.
func applyGlobalSystemPrompt(ctx context.Context, settings *SettingService, body []byte, protocol globalSystemPromptProtocol) []byte {
	if settings == nil || len(body) == 0 {
		return body
	}
	enabled, prompt := settings.GetGlobalSystemPromptSettings(ctx)
	if !enabled || strings.TrimSpace(prompt) == "" {
		return body
	}
	return appendGlobalSystemPromptToBody(body, prompt, protocol)
}

func appendPromptToAutoSystem(body []byte, prompt string) []byte {
	switch {
	case gjson.GetBytes(body, "systemInstruction").Exists() || gjson.GetBytes(body, "contents").Exists():
		return appendPromptToGeminiSystem(body, prompt)
	case gjson.GetBytes(body, "instructions").Exists():
		return appendPromptToOpenAISystem(body, prompt)
	case gjson.GetBytes(body, "system").Exists():
		// Anthropic /messages has a top-level system field; Chat Completions does not.
		return appendPromptToAnthropicSystem(body, prompt)
	case gjson.GetBytes(body, "messages").Exists():
		return appendPromptToOpenAISystem(body, prompt)
	case gjson.GetBytes(body, "input").Exists():
		// Responses request without an explicit instructions field.
		next, _ := sjson.SetBytes(body, "instructions", prompt)
		return next
	default:
		return body
	}
}

func appendPromptToOpenAISystem(body []byte, prompt string) []byte {
	instructions := gjson.GetBytes(body, "instructions")
	if instructions.Exists() {
		switch {
		case instructions.IsObject(), instructions.IsArray():
			// Responses accepts instructions as a list of content parts.
			return appendPromptToInstructionParts(body, "instructions", prompt, "text", "input_text")
		case instructions.Type == gjson.Null:
			next, _ := sjson.SetBytes(body, "instructions", prompt)
			return next
		default:
			existing := instructions.String()
			if globalSystemPromptAlreadyPresent(existing, prompt) {
				return body
			}
			next, _ := sjson.SetBytes(body, "instructions", joinSystemPrompt(existing, prompt))
			return next
		}
	}

	messages := gjson.GetBytes(body, "messages")
	if !messages.Exists() || !messages.IsArray() {
		if gjson.GetBytes(body, "input").Exists() {
			next, _ := sjson.SetBytes(body, "instructions", prompt)
			return next
		}
		return body
	}

	items := messages.Array()
	for index, item := range items {
		role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		if role != "system" && role != "developer" {
			continue
		}
		content := item.Get("content")
		path := "messages." + jsonIndex(index) + ".content"
		switch {
		case content.IsArray():
			return appendPromptToContentParts(body, path, content.Array(), prompt)
		case content.Type == gjson.Null:
			next, _ := sjson.SetBytes(body, path, prompt)
			return next
		default:
			existing := content.String()
			if globalSystemPromptAlreadyPresent(existing, prompt) {
				return body
			}
			next, _ := sjson.SetBytes(body, path, joinSystemPrompt(existing, prompt))
			return next
		}
	}

	// No system/developer message: prepend one so the client prompt stays intact.
	systemMessage := `{"role":"system","content":` + mustJSONString(prompt) + `}`
	rebuilt := make([]json.RawMessage, 0, len(items)+1)
	rebuilt = append(rebuilt, json.RawMessage(systemMessage))
	for _, item := range items {
		rebuilt = append(rebuilt, json.RawMessage(item.Raw))
	}
	encoded, err := json.Marshal(rebuilt)
	if err != nil {
		return body
	}
	next, _ := sjson.SetRawBytes(body, "messages", encoded)
	return next
}

func appendPromptToAnthropicSystem(body []byte, prompt string) []byte {
	system := gjson.GetBytes(body, "system")
	switch {
	case !system.Exists() || system.Type == gjson.Null:
		next, _ := sjson.SetBytes(body, "system", prompt)
		return next
	case system.IsArray(), system.IsObject():
		return appendPromptToInstructionParts(body, "system", prompt, "text", "text")
	default:
		existing := system.String()
		if globalSystemPromptAlreadyPresent(existing, prompt) {
			return body
		}
		next, _ := sjson.SetBytes(body, "system", joinSystemPrompt(existing, prompt))
		return next
	}
}

func appendPromptToGeminiSystem(body []byte, prompt string) []byte {
	system := gjson.GetBytes(body, "systemInstruction")
	if !system.Exists() || system.Type == gjson.Null {
		next, _ := sjson.SetBytes(body, "systemInstruction", map[string]any{
			"parts": []any{map[string]any{"text": prompt}},
		})
		return next
	}
	if system.IsObject() {
		return appendPromptToInstructionParts(body, "systemInstruction.parts", prompt, "text", "text")
	}
	if system.IsArray() {
		return appendPromptToInstructionParts(body, "systemInstruction", prompt, "text", "text")
	}
	// Unexpected scalar: keep it and append a text part alongside.
	next, _ := sjson.SetBytes(body, "systemInstruction", map[string]any{
		"parts": []any{
			map[string]any{"text": system.String()},
			map[string]any{"text": prompt},
		},
	})
	return next
}

// appendPromptToInstructionParts appends a content block to an object/array
// field holding a list of parts. textKey/blockType select the per-protocol
// representation ("text"/"text" for Anthropic and Gemini,
// "text"/"input_text" for OpenAI Responses).
func appendPromptToInstructionParts(body []byte, path string, prompt string, textKey, blockType string) []byte {
	key := textKey
	if key == "" {
		key = "text"
	}
	if blockType == "" {
		blockType = "text"
	}
	root := gjson.GetBytes(body, path)
	parts := root
	if root.IsObject() {
		parts = root.Get("parts")
		if !parts.Exists() || !parts.IsArray() {
			next, _ := sjson.SetRawBytes(body, path+".parts", []byte(`[]`))
			return appendPromptToInstructionParts(next, path+".parts", prompt, key, blockType)
		}
	}
	if !parts.Exists() || !parts.IsArray() {
		next, _ := sjson.SetRawBytes(body, path, []byte(`[]`))
		return appendPromptToInstructionParts(next, path, prompt, key, blockType)
	}
	existing := parts.Array()
	if len(existing) > 0 {
		last := existing[len(existing)-1].Get(key).String()
		if globalSystemPromptAlreadyPresent(last, prompt) {
			return body
		}
	}
	block := map[string]any{"type": blockType}
	block[key] = prompt
	encoded, err := json.Marshal(block)
	if err != nil {
		return body
	}
	next, _ := sjson.SetRawBytes(body, path+".-1", encoded)
	return next
}

// appendPromptToContentParts appends a text part to a Chat Completions content
// array. Chat Completions text parts may omit "type"; include it for clarity.
func appendPromptToContentParts(body []byte, path string, parts []gjson.Result, prompt string) []byte {
	if len(parts) > 0 {
		last := parts[len(parts)-1].Get("text").String()
		if globalSystemPromptAlreadyPresent(last, prompt) {
			return body
		}
	}
	encoded, err := json.Marshal(map[string]any{"type": "text", "text": prompt})
	if err != nil {
		return body
	}
	next, _ := sjson.SetRawBytes(body, path+".-1", encoded)
	return next
}

func globalSystemPromptAlreadyPresent(existing, prompt string) bool {
	trimmed := strings.TrimSpace(existing)
	return trimmed == prompt || strings.HasSuffix(trimmed, globalSystemPromptSeparator+prompt)
}

func joinSystemPrompt(existing, prompt string) string {
	trimmed := strings.TrimSpace(existing)
	if trimmed == "" {
		return prompt
	}
	return trimmed + globalSystemPromptSeparator + prompt
}

func jsonIndex(index int) string {
	return strconv.Itoa(index)
}
