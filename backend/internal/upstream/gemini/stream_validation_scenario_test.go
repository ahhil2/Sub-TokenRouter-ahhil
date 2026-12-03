package gemini

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// stream_validation_scenario_test.go covers execute.go and its buffered exchanges
// in exchange_native.go and exchange_converted.go when the
// provider returns SSE. An incomplete generation keeps its observed accounting
// and closes the transport, while protocol conversion waits for validated
// completion before publishing a successful JSON response.

// TestExecuteBufferedGeminiRejectsIncompleteSSE truncates an upstream response
// after content and sparse usage. Every buffered protocol returns partial usage
// with the read failure. Converted protocols present an error document while
// native execution leaves presentation to its caller.
func TestExecuteBufferedGeminiRejectsIncompleteSSE(t *testing.T) {
	for _, kind := range []string{"native", "messages", "chat", "responses"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"partial\"}]}}],\"usageMetadata\":{\"promptTokenCount\":7,\"candidatesTokenCount\":2}}\n\n")
				_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"candidatesTokenCount\":4}}\n\n")
			}))
			defer server.Close()
			var closes atomic.Int32
			target, input := localTarget(t, server, kind, false, &closes)
			target.UpstreamStream = true
			sink := &executeSink{}
			result, err := (Executor{}).Execute(context.Background(), input, sink)
			var failure *upstream.GeminiStreamError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, "stream_incomplete", failure.Kind)
			require.True(t, result.HasUsage)
			require.Equal(t, 7, result.Usage.InputTokens)
			require.Equal(t, 4, result.Usage.OutputTokens)
			if kind == "native" {
				require.Empty(t, sink.body.String())
			} else {
				require.Contains(t, sink.body.String(), "Upstream stream ended before completion")
			}
			require.NotContains(t, sink.body.String(), "partial")
			require.EqualValues(t, 1, closes.Load())
		})
	}
}
