package requestcapture

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// http.go records the HTTP message as parsed at ingress and the fields reported
// by the upstream encoder. Entity data follows the application's own reads,
// including incomplete reads. Credential references preserve header names and
// multiplicity while letting operators supply fresh secrets during replay.

type message struct {
	RequestID        string      `json:"request_id"`
	EntryID          string      `json:"entry_id"`
	Started          time.Time   `json:"started_at"`
	Method           string      `json:"method"`
	URL              string      `json:"url"`
	Target           string      `json:"request_target"`
	Host             string      `json:"host"`
	Protocol         string      `json:"protocol,omitempty"`
	Remote           string      `json:"remote_addr,omitempty"`
	TLSVersion       string      `json:"tls_version,omitempty"`
	ALPN             string      `json:"alpn,omitempty"`
	Headers          http.Header `json:"headers"`
	WrittenHeaders   http.Header `json:"written_headers,omitempty"`
	HeadersWritten   bool        `json:"headers_written,omitempty"`
	WriteState       string      `json:"write_state,omitempty"`
	Trailers         http.Header `json:"trailers,omitempty"`
	DeclaredTrailers []string    `json:"declared_trailers,omitempty"`
	ContentLength    int64       `json:"content_length"`
	TransferEncoding []string    `json:"transfer_encoding,omitempty"`
	Body             payload     `json:"body"`
	Attempt          int         `json:"gateway_attempt,omitempty"`
	ProviderID       int64       `json:"provider_id,omitempty"`
	APIKeyID         int64       `json:"api_key_id,omitempty"`
	Status           int         `json:"status,omitempty"`
	UpstreamIDHeader string      `json:"upstream_id_header,omitempty"`
	UpstreamID       string      `json:"upstream_request_id,omitempty"`
	Outcome          string      `json:"outcome"`
}

type exchange struct {
	mu      sync.Mutex
	session *Session
	name    string
	message message
}

type observedBody struct {
	io.ReadCloser
	mu       sync.Mutex
	exchange *exchange
	bind     func() *exchange
	trailers http.Header
}

// Begin returns an inbound request and a finalizer. It never drains the request
// or changes a response on storage failure. Call only after checking the setting.
func (a *Archive) Begin(req *http.Request, enabled func() bool) (*http.Request, func(int64, int)) {
	if enabled != nil && !enabled() {
		return req, nil
	}
	id := telemetry.RequestIDValue(req.Context())
	s, err := a.start(id)
	if err != nil {
		slog.Warn("gateway request archive unavailable", "request_id", id, "error", err)
		return req, nil
	}
	s.enabled = enabled
	clone := req.WithContext(context.WithValue(req.Context(), contextKey{}, s))
	entry := s.newExchange(clone, "ingress")
	entry.message.Protocol = req.Proto
	entry.message.Remote = req.RemoteAddr
	entry.message.setTLS(req.TLS)
	if req.ProtoMajor == 2 {
		entry.message.Headers[":authority"] = []string{req.Host}
		entry.message.Headers[":method"] = []string{req.Method}
		entry.message.Headers[":path"] = []string{entry.message.Target}
		scheme := "http"
		if req.TLS != nil {
			scheme = "https"
		}
		entry.message.Headers[":scheme"] = []string{scheme}
	} else if req.Host != "" {
		entry.message.Headers.Set("Host", req.Host)
	}
	if req.ContentLength > 0 && entry.message.Headers.Get("Content-Length") == "" {
		entry.message.Headers.Set("Content-Length", strconv.FormatInt(req.ContentLength, 10))
	}
	if len(req.TransferEncoding) > 0 {
		entry.message.Headers["Transfer-Encoding"] = req.TransferEncoding
	}
	entry.persist()
	if req.Body != nil && req.Body != http.NoBody {
		clone.Body = &observedBody{ReadCloser: req.Body, exchange: entry, trailers: req.Trailer}
	}
	return clone, func(keyID int64, status int) {
		entry.mu.Lock()
		defer entry.mu.Unlock()
		entry.finishBody(false)
		entry.message.APIKeyID = keyID
		entry.message.Status = status
		entry.message.Outcome = "finished"
		entry.persist()
	}
}

func (s *Session) newExchange(req *http.Request, name string) *exchange {
	address := *req.URL
	address.RawQuery = safeQuery(address.RawQuery)
	if address.User != nil {
		address.User = url.User("[credential]")
	}
	address.Fragment, address.RawFragment = "", ""
	target := address.RequestURI()
	if req.RequestURI == "*" {
		target = "*"
	}
	if address.Host == "" {
		address.Host = req.Host
		address.Scheme = "http"
		if req.TLS != nil {
			address.Scheme = "https"
		}
	}
	ref := telemetry.RequestAttemptFromContext(req.Context())
	if ref.Header == "" {
		ref = telemetry.RequestProvider(req.Context())
	}
	msg := message{EntryID: s.id, RequestID: telemetry.RequestIDValue(req.Context()), Started: time.Now().UTC(), Method: req.Method, URL: address.String(), Target: target, Host: req.Host, Headers: safeHeaders(req.Header), ContentLength: req.ContentLength, TransferEncoding: req.TransferEncoding, Outcome: "started"}
	for name := range req.Trailer {
		msg.DeclaredTrailers = append(msg.DeclaredTrailers, name)
	}
	sort.Strings(msg.DeclaredTrailers)
	if name != "ingress" {
		msg.Attempt, msg.ProviderID, msg.UpstreamIDHeader = ref.Number, ref.ProviderID, ref.Header
		if msg.Host == "" {
			msg.Host = address.Host
		}
		if msg.ContentLength == 0 && req.Body != nil && req.Body != http.NoBody {
			msg.ContentLength = -1
		}
	}
	if req.Body == nil || req.Body == http.NoBody {
		msg.Body.finish(s, true)
	}
	return &exchange{session: s, name: name, message: msg}
}

func (m *message) setTLS(state *tls.ConnectionState) {
	if state != nil {
		m.TLSVersion, m.ALPN = tls.VersionName(state.Version), state.NegotiatedProtocol
	}
}

func (e *exchange) persist() { e.session.save(e.name, &e.message) }

func (e *exchange) finishBody(eof bool) {
	length := e.message.ContentLength
	complete := eof && length <= 0 || length > 0 && e.message.Body.Bytes == length
	e.message.Body.finish(e.session, complete)
}

func (b *observedBody) Read(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.exchange == nil {
		b.exchange = b.bind()
	}
	count, err := b.ReadCloser.Read(data)
	entry := b.exchange
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.session.enabled != nil && !entry.session.enabled() {
		entry.message.Body.readFailed = true
		entry.message.Body.finish(entry.session, false)
		return count, err
	}
	entry.message.Body.append(entry.session, entry.name+".body.age", data[:count])
	if err != nil {
		eof := errors.Is(err, io.EOF)
		entry.message.Body.readFailed = !eof
		if eof {
			entry.message.Trailers = safeHeaders(b.trailers)
		}
		entry.finishBody(eof)
		if entry.message.Outcome != "started" {
			entry.persist()
		}
	}
	return count, err
}

func (b *observedBody) Close() error {
	err := b.ReadCloser.Close()
	b.mu.Lock()
	defer b.mu.Unlock()
	if entry := b.exchange; b.bind != nil && entry != nil {
		entry.mu.Lock()
		entry.finishBody(false)
		if entry.message.Outcome != "started" {
			entry.persist()
		}
		entry.mu.Unlock()
	}
	return err
}

func safeHeaders(headers http.Header) http.Header {
	fields := make(http.Header, len(headers))
	for name, values := range headers {
		for _, value := range values {
			fields[name] = append(fields[name], safeField(name, value))
		}
	}
	return fields
}

func safeField(name, value string) string {
	if value == "" {
		return value
	}
	if credentialField(name) {
		return "[credential]"
	}
	switch strings.ToLower(name) {
	case ":path", "referer", "location", "x-original-uri", "x-rewrite-url":
		if parsed, err := url.Parse(value); err == nil {
			if parsed.User != nil {
				parsed.User = url.User("[credential]")
			}
			parsed.RawQuery = safeQuery(parsed.RawQuery)
			return parsed.String()
		}
		return "[unparseable URL]"
	case "sec-websocket-protocol":
		if strings.Contains(strings.ToLower(value), "key.") || strings.Contains(strings.ToLower(value), "bearer") {
			return "[credential]"
		}
	}
	if !utf8.ValidString(value) || strings.HasPrefix(value, "base64:") {
		return "base64:" + base64.StdEncoding.EncodeToString([]byte(value))
	}
	return value
}

func credentialField(name string) bool {
	key := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	switch key {
	case "key", "sig", "signature", "code", "policy", "jwt", "auth", "password", "passwd", "credential", "proxy-authenticate", "session", "sid":
		return true
	}
	if strings.HasSuffix(key, "-key") || strings.HasPrefix(key, "x-auth-") || strings.HasSuffix(key, "-password") {
		return true
	}
	for _, marker := range []string{"authorization", "cookie", "api-key", "api_key", "apikey", "token", "secret", "signature", "credential", "private-key"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}

func safeQuery(raw string) string {
	if raw == "" {
		return ""
	}
	var result strings.Builder
	for raw != "" {
		end := strings.IndexAny(raw, "&;")
		if end < 0 {
			end = len(raw)
		}
		part := raw[:end]
		name, _, hasValue := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(name)
		if hasValue && (err != nil || credentialField(decoded)) {
			part = name + "=%5Bcredential%5D"
		}
		_, _ = result.WriteString(part)
		if end == len(raw) {
			break
		}
		_ = result.WriteByte(raw[end])
		raw = raw[end+1:]
	}
	return result.String()
}
