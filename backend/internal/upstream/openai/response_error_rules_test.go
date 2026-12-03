package openai

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// TestIsOpenAICodexPlanGatedModelError compares detail and nested-message plan
// rejection with unrelated, empty, and different-status bodies. It checks
// supported Codex plan evidence qualifies only under the expected 400 status.
func TestIsOpenAICodexPlanGatedModelError(t *testing.T) {
	tests := []struct {
		name       string // plan rejection case description
		statusCode int    // upstream fixture HTTP status
		body       []byte // upstream plan rejection bytes
		want       bool   // expected plan rejection result
	}{
		{
			name:       "400 codex plan gated detail payload",
			statusCode: http.StatusBadRequest,
			body:       []byte(`{"detail":"The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT provider."}`),
			want:       true,
		},
		{
			name:       "400 codex plan gated error message payload",
			statusCode: http.StatusBadRequest,
			body:       []byte(`{"error":{"message":"The 'gpt-5.4' model is not supported when using Codex with a ChatGPT provider."}}`),
			want:       true,
		},
		{
			name:       "400 unrelated invalid request does not match",
			statusCode: http.StatusBadRequest,
			body:       []byte(`{"error":{"message":"Invalid schema for response_format 'agentic_plan'"}}`),
			want:       false,
		},
		{
			name:       "404 with plan gated message does not match",
			statusCode: http.StatusNotFound,
			body:       []byte(`{"detail":"The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT provider."}`),
			want:       false,
		},
		{
			name:       "400 empty body does not match",
			statusCode: http.StatusBadRequest,
			body:       nil,
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsCodexPlanGatedModelError(tt.statusCode, tt.body); got != tt.want {
				t.Fatalf("IsCodexPlanGatedModelError() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestExtractOpenAISSETerminalEventUsesEventField supplies an error frame whose
// JSON omits its event type. It checks the event line supplies terminal
// classification and the nested failure message remains readable.
func TestExtractOpenAISSETerminalEventUsesEventField(t *testing.T) {
	t.Parallel()

	body := "event: error\n" +
		"data: {\"error\":{\"message\":\"provider failed\"}}\n\n" +
		"data: [DONE]\n\n"
	eventType, payload, ok := protocolopenai.ExtractOpenAISSETerminalEvent(body)
	require.True(t, ok)
	require.Equal(t, "error", eventType)
	require.Equal(t, "provider failed", ExtractOpenAISSEErrorMessage(payload))
}

// TestSafetyReviewClientRedaction covers HTTP bodies and typed or untyped SSE
// error data, including escaped JSON keys. Client copies omit private review
// details while upstream evidence and ordinary error fields remain intact.
func TestSafetyReviewClientRedaction(t *testing.T) {
	for _, payload := range []string{
		`{"error":{"code":"denied","message":"safe message","misalignment":{"private":"review-secret"}}}`,
		`{"type":"error","error":{"code":"denied","message":"safe message","misalignment":["review-secret"]}}`,
		`{"type":"response.failed","response":{"id":"resp_x","error":{"code":"denied","message":"safe message","misalignment":"review-secret"}}}`,
		`{"response":{"id":"resp_x","error":{"code":"denied","message":"safe message","misalignment":null}}}`,
		`{"response":{"error":{"code":"denied","misal\u0069gnment":"review-secret"}}}`,
		`{"error":{"code":"denied","misalignment":"review-secret"},"response":{"error":{"code":"denied","misalignment":"review-secret"}}}`,
	} {
		original := []byte(payload)
		preserved := bytes.Clone(original)
		for _, event := range []string{"", "error", "response.failed"} {
			var got []byte
			var changed bool
			if event == "" {
				got, changed = StripOpenAISafetyReviewForClient(original)
			} else {
				got, changed = SanitizeOpenAIResponseFailedEventForClient(original, event, true)
			}
			require.True(t, changed, "%s %s", event, payload)
			require.True(t, gjson.ValidBytes(got))
			require.NotContains(t, string(got), "review-secret")
			require.False(t, gjson.GetBytes(got, "error.misalignment").Exists())
			require.False(t, gjson.GetBytes(got, "response.error.misalignment").Exists())
			require.Equal(t, preserved, original)
		}
	}
	unchanged := []byte(`{"error":{"code":"denied","message":"safe message"}}`)
	got, changed := StripOpenAISafetyReviewForClient(unchanged)
	require.False(t, changed)
	require.Equal(t, unchanged, got)
}
