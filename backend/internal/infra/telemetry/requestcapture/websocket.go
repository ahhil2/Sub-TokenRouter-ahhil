package requestcapture

import (
	"context"
	"net/url"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// websocket.go records application messages around the WebSocket codec.
// A pooled connection can serve unrelated callers, so admission and logical
// request identity always come from the current operation, never the dialer.

type socketMessage struct {
	EntryID          string    `json:"entry_id"`
	RequestID        string    `json:"request_id"`
	Time             time.Time `json:"time"`
	Type             int       `json:"message_type"`
	Peer             string    `json:"peer,omitempty"`
	ProviderID       int64     `json:"provider_id,omitempty"`
	HandshakeEntryID string    `json:"handshake_entry_id,omitempty"`
	Outcome          string    `json:"outcome"`
	Body             payload   `json:"body"`
}

// InboundFrame records the client's original application payload before normalization.
func InboundFrame(ctx context.Context, typ int, data []byte, err error) {
	if s := FromContext(ctx); s != nil && (err == nil || len(data) != 0) {
		s.frame(ctx, "client-message", typ, data, "", "", err)
	}
}

// EntryID identifies the handshake that opened a connection, even after reuse.
func (s *Session) EntryID() string {
	if s == nil {
		return ""
	}
	return s.id
}

// OutboundFrame records exactly the application bytes passed to the socket write.
// A failed write is retained as attempted input, with delivery marked incomplete.
func OutboundFrame(ctx context.Context, typ int, data []byte, peer, handshakeID string, err error) {
	if s := FromContext(ctx); s != nil {
		s.frame(ctx, "upstream-message", typ, data, peer, handshakeID, err)
	}
}

func (s *Session) frame(ctx context.Context, kind string, typ int, data []byte, peer, handshakeID string, err error) {
	name := s.nextName(kind)
	msg := socketMessage{EntryID: s.id, RequestID: telemetry.RequestIDValue(ctx), Time: time.Now().UTC(), Type: typ, ProviderID: telemetry.RequestProvider(ctx).ProviderID, HandshakeEntryID: handshakeID, Outcome: "complete"}
	if addr, parseErr := url.Parse(peer); parseErr == nil {
		if addr.User != nil {
			addr.User = url.User("[credential]")
		}
		addr.RawQuery = safeQuery(addr.RawQuery)
		msg.Peer = addr.String()
	}
	if err != nil {
		msg.Outcome = "incomplete"
	}
	msg.Body.append(s, name+".body.age", data)
	msg.Body.finish(s, err == nil)
	s.save(name, &msg)
}
