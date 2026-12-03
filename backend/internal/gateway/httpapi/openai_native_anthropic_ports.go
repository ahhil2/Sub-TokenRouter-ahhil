package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	protocolforward "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelidentity"
	forward "github.com/TokenFlux/TokenRouter/internal/gateway/provider/openaiforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/searchtools"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// openai_native_anthropic_ports.go binds compatible Anthropic execution to
// native Messages forwarding and IR-converted OpenAI protocols.
// Native Anthropic execution uses the selected provider's protocol key, model
// policy, and proxy while the client may speak Messages, Chat, or Responses.
// Shared attempt state supplies credentials, continuity carrier unpacking,
// dialect resolution, request observations, and synchronous output until the
// runner closes the upstream response.

// Interface assertions guarantee openAINativeAnthropicAdapter satisfies both
// NativeAnthropicPorts and ConvertedAnthropicPorts contracts.
var (
	_ forward.NativeAnthropicPorts    = (*openAINativeAnthropicAdapter)(nil)
	_ forward.ConvertedAnthropicPorts = (*openAINativeAnthropicAdapter)(nil)
)

// openAINativeAnthropicAdapter binds compatible Anthropic exchange to shared
// text attempt services.
type openAINativeAnthropicAdapter struct {
	// openAIMessagesExecutionAdapter shares this attempt's provider, services and
	// HTTP state; the native runner borrows them until response handling ends.
	*openAIMessagesExecutionAdapter
	// kind selects the client error format. The native entry constructor supplies
	// Messages, Chat, or Responses for the current call.
	kind forward.NativeAnthropicKind
}

func (adapter *openAINativeAnthropicAdapter) errorWriter() func(*gin.Context, int, string, string) {
	switch adapter.kind {
	case forward.NativeResponses:
		return writeTextResponsesError
	case forward.NativeChat:
		return WriteForwardChatError
	default:
		return WriteForwardAnthropicError
	}
}

func (adapter *openAINativeAnthropicAdapter) Profile() forward.MessagesProfile {
	return forward.MessagesProfile{Profile: openAIForwardProfile(adapter.provider), ID: adapter.provider.Record.ID}
}

func (adapter *openAINativeAnthropicAdapter) Error(status int, kind, message string) {
	adapter.errorWriter()(adapter.c, status, kind, message)
}

// PrepareModel delegates attribute-sensitive body preparation for the
// Anthropic Messages protocol. The selected model and provider guide the
// shared attribute service; preparation errors return before the native runner
// constructs or sends its request.
func (adapter *openAINativeAnthropicAdapter) PrepareModel(ctx context.Context, body []byte, model string) ([]byte, error) {
	return gatewayprovider.PrepareModelAttributeParameters(ctx, adapter.provider, model, body, adapter.s.modelAttributes(), "anthropic_messages")
}

func (adapter *openAINativeAnthropicAdapter) ThinkingFallback(effort *string, body []byte, model string) *string {
	return gatewayprovider.ApplyThinkingEnabledFallback(effort, body, model)
}

func (adapter *openAINativeAnthropicAdapter) StripEmpty(body []byte) []byte {
	return protocolanthropic.StripEmptyTextBlocks(body)
}

func (adapter *openAINativeAnthropicAdapter) FilterSearch(body []byte, model string) []byte {
	return searchtools.FilterWebSearchHistoryBlocks(body, modelidentity.ResolveThinkingProtocol(model) == modelidentity.ThinkingProtocolPassbackRequired)
}

func (adapter *openAINativeAnthropicAdapter) CacheLimit(body []byte) []byte {
	return anthropic.EnforceCacheControlLimit(body)
}

// CacheTTL rewrites existing ephemeral cache markers to a 1h lifetime when the
// authenticated API Key enables forced Claude 1h caching for the selected
// upstream model. Ineligible platforms and passback models keep their input bytes.
func (adapter *openAINativeAnthropicAdapter) CacheTTL(ctx context.Context, body []byte, model string) []byte {
	if !gatewayprovider.ShouldForceClaude1hCache(ctx, adapter.provider, model) {
		return body
	}
	return anthropic.InjectAnthropicCacheControlTTL1h(body)
}

// Log writes native forwarding diagnostics under the gateway logging
// component.
func (adapter *openAINativeAnthropicAdapter) Log(format string, args ...any) {
	logging.LegacyPrintf("service.gateway", format, args...)
}

func (adapter *openAINativeAnthropicAdapter) ProtocolAPIKey() string {
	return adapter.provider.View().GetOpenAIProtocolAPIKey()
}

func (adapter *openAINativeAnthropicAdapter) TargetURL() (string, error) {
	return adapter.s.Requests.AnthropicURL(adapter.provider)
}

func (adapter *openAINativeAnthropicAdapter) StreamContext(ctx context.Context, stream bool) (context.Context, context.CancelFunc) {
	return gatewayprovider.DetachStreamUpstreamContext(ctx, stream)
}

func (adapter *openAINativeAnthropicAdapter) BuildNative(ctx context.Context, body []byte, key, url string) (*http.Request, error) {
	r, _, err := adapter.s.Requests.BuildAnthropic(ctx, adapter.c, adapter.provider, body, key, url)
	return r, err
}

func (adapter *openAINativeAnthropicAdapter) SendNative(r *http.Request) (*http.Response, error) {
	resetResponseModel(adapter.c)
	return adapter.s.Requests.Transport.Do(r, adapter.proxyURL, adapter.provider.Record.ID, adapter.provider.Record.Concurrency)
}

func (adapter *openAINativeAnthropicAdapter) TransportErrorNative(ctx context.Context, err error) error {
	return adapter.s.Requests.Failure.Handle(ctx, adapter.c, adapter.provider, err, true)
}

func (adapter *openAINativeAnthropicAdapter) InspectResponse(ctx context.Context, response *http.Response) error {
	return gatewayprovider.CheckAnthropicSemanticError(ctx, adapter.s.Output.Observer, adapter.provider, response)
}

// ResponsesEffort extracts and normalizes recorded effort from a
// Responses-shaped body.
func (adapter *openAINativeAnthropicAdapter) ResponsesEffort(body []byte, models ...string) *string {
	return protocolforward.ExtractEffort(body, false, capability.NormalizeRecordedOpenAIEffortForModel, models...)
}

func (adapter *openAINativeAnthropicAdapter) ChatEffort(body []byte, models ...string) *string {
	return protocolforward.ExtractEffort(body, true, capability.NormalizeRecordedOpenAIEffortForModel, models...)
}

func (adapter *openAINativeAnthropicAdapter) MapStatus(status int) int {
	return protocolforward.MapStatus(status)
}

// PrepareNativeMessagesReplay unpacks matching trc1 continuity envelopes or
// strips incompatible blocks on compatible Anthropic endpoints. Nil adapters
// and carrier-free payloads return body unchanged without resolving model
// catalog attributes.
func (adapter *openAINativeAnthropicAdapter) PrepareNativeMessagesReplay(ctx context.Context, model string, body []byte) ([]byte, error) {
	if adapter == nil {
		return body, nil
	}
	if ctx == nil {
		ctx = context.Background()
		if adapter.c != nil && adapter.c.Request != nil {
			ctx = adapter.c.Request.Context()
		}
	}
	rewritten, _, err := gatewayprovider.PrepareNativeReplay(
		ctx,
		adapter.provider,
		model,
		body,
		adapter.s.modelAttributes(),
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolAnthropicMessages,
	)
	return rewritten, err
}

// ResolveAnthropicDialect resolves catalog model attributes and execution rules
// from raw client bytes and builds the target Anthropic Messages convert.Dialect
// alongside passback mode. Nil contexts fall back to adapter.c.Request.Context() or
// context.Background(), and successful lookups publish adapter.provider.Capabilities.
func (adapter *openAINativeAnthropicAdapter) ResolveAnthropicDialect(ctx context.Context, model string, body []byte) (convert.Dialect, bool, error) {
	if ctx == nil {
		ctx = context.Background()
		if adapter.c != nil && adapter.c.Request != nil {
			ctx = adapter.c.Request.Context()
		}
	}
	res, err := adapter.modelResolutionFromBytes(ctx, model, body, "anthropic_messages")
	if err != nil {
		return convert.Dialect{}, false, err
	}
	return gatewayprovider.ConversionDialect(ctx, adapter.provider, res, protocol.ProtocolAnthropicMessages), res.Rules.SignatureMode == "passback", nil
}

// ConversionRuntime returns the default wall-clock and crypto/rand ID runtime
// used by convert.NewExchange.
func (*openAINativeAnthropicAdapter) ConversionRuntime() convert.Runtime {
	return convert.DefaultRuntime()
}

// SourceError writes a client-protocol rejection on adapter.c, promoting to an
// untimed terminal SSE error when waiting heartbeats already committed 200 SSE.
// Uncommitted responses mark semantic commitment before writing JSON, and nil
// Gin contexts return immediately without side effects.
func (adapter *openAINativeAnthropicAdapter) SourceError(source protocol.ProtocolID, status int, kind, message string) {
	if adapter.c == nil {
		return
	}
	if CommittedSSE(adapter.c) {
		switch {
		case source == protocol.ProtocolAnthropicMessages:
			DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(adapter.c, status, kind, message, true)
		case source == protocol.ProtocolOpenAIResponses || InboundIsResponses(adapter.c):
			if WriteResponsesFailedSSE(adapter.c, kind, "", message, ErrorRequestID(adapter.c), ErrorRequestModel(adapter.c)) {
				return
			}
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(adapter.c, status, kind, "", message, true, false)
		default:
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(adapter.c, status, kind, "", message, true, false)
		}
		return
	}
	MarkResponseCommitted(adapter.c)
	switch source {
	case protocol.ProtocolOpenAIResponses:
		writeTextResponsesError(adapter.c, status, kind, message)
	case protocol.ProtocolAnthropicMessages:
		WriteForwardAnthropicError(adapter.c, status, kind, message)
	default:
		WriteForwardChatError(adapter.c, status, kind, message)
	}
}

// Mimic returns body unchanged on OpenAI-compatible Anthropic endpoints because
// compatible targets authenticate via protocol API keys rather than Claude Code
// OAuth sessions. Callers still pass the returned slice into CacheLimit.
func (*openAINativeAnthropicAdapter) Mimic(_ context.Context, body []byte, _ json.RawMessage, _ string) []byte {
	return body
}

// BuildConvertedNative constructs an authenticated Anthropic Messages HTTP
// request and returns both the request and its adopted sanitized wire body.
// Attribute or header-policy errors return before SendNative is invoked.
func (adapter *openAINativeAnthropicAdapter) BuildConvertedNative(ctx context.Context, body []byte, key, url string) (*http.Request, []byte, error) {
	return adapter.s.Requests.BuildAnthropic(ctx, adapter.c, adapter.provider, body, key, url)
}

// IsSignatureError reports whether captured HTTP 400 bytes match an Anthropic
// thinking-block signature validation failure eligible for lossless stripping
// retry. Non-empty matcher diagnostics are logged under service.gateway.
func (*openAINativeAnthropicAdapter) IsSignatureError(_ context.Context, body []byte) bool {
	matched, diagnostic := anthropic.IsThinkingBlockSignatureError(upstream.ExtractErrorMessage(body))
	if diagnostic != "" {
		logging.LegacyPrintf("service.gateway", "%s", diagnostic)
	}
	return matched
}

// ObserveSignatureRetry records an Ops signature_error event on adapter.c before
// ForwardConvertedAnthropic re-dispatches the stripped-signature retry. Nil Gin
// contexts or providers return without recording telemetry, and body excerpts
// obey LogUpstreamErrorBodyMaxBytes when body logging is enabled.
func (adapter *openAINativeAnthropicAdapter) ObserveSignatureRetry(resp *http.Response, body []byte, msg string) {
	if adapter.c == nil || adapter.provider == nil {
		return
	}
	var status int
	var reqID string
	if resp != nil {
		status = resp.StatusCode
		reqID = resp.Header.Get("x-request-id")
	}
	detail := ""
	if adapter.s != nil && adapter.s.Output != nil && adapter.s.Output.Options.LogUpstreamErrorBody {
		maxBytes := adapter.s.Output.Options.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		detail = logredact.TruncateUTF8(string(body), maxBytes)
	}
	AppendOpsUpstreamError(adapter.c, ops.OpsUpstreamErrorEvent{
		Platform:           adapter.provider.Record.Platform,
		ProviderID:         adapter.provider.Record.ID,
		ProviderName:       adapter.provider.Record.Name,
		UpstreamStatusCode: status,
		UpstreamRequestID:  reqID,
		Kind:               "signature_error",
		Message:            msg,
		Detail:             detail,
	})
}

// ConvertedOutputOptions binds merged Anthropic conversion readers and
// single-pass stream failure classification to this attempt's HTTP context.
// Callers keep adapter.c, adapter.provider, and resp alive until reading completes.
func (adapter *openAINativeAnthropicAdapter) ConvertedOutputOptions(
	resp *http.Response,
	source protocol.ProtocolID,
	original, billing, model string,
	requestBodyLen int,
) forward.ConvertedAnthropicOutputOptions {
	return adapter.s.Output.ConvertedAnthropicOptions(adapter.c, adapter.provider, resp, source, original, billing, model, requestBodyLen)
}

// writeTextResponsesError marks terminal output committed and writes a
// Responses error as JSON, or emits an untimed streaming error frame when SSE
// headers are already committed. Nil Gin contexts are ignored.
func writeTextResponsesError(c *gin.Context, status int, code, message string) {
	if c == nil {
		return
	}
	MarkResponseCommitted(c)
	if CommittedSSE(c) {
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, code, code, message, true, false)
		return
	}
	c.JSON(status, gin.H{"error": gin.H{"code": code, "message": message}})
}

// DirectOptions binds native Messages output to this request and selected
// provider. The caller keeps both values alive until response reading completes.
func (adapter *openAINativeAnthropicAdapter) DirectOptions() forward.NativeAnthropicOptions {
	return adapter.s.Output.AnthropicDirectOptions(adapter.c, adapter.provider)
}
