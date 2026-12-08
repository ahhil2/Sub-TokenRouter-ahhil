package ws

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/requestcapture"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// FirstMessageConn exposes a message reader separately from its payload so
// waiting for a client data message does not consume its transfer budget.
// CloseNow must unblock both Reader and the returned reader's Read method.
type FirstMessageConn interface {
	Reader(context.Context) (int, io.Reader, error)
	Close(int, string) error
	CloseNow() error
}

// FirstMessageReadStats retains sizes and timing without retaining client data.
// MessageStarted means a data-message header was received, even when no payload
// bytes followed it. ReceivedBytes counts decoded payload bytes, not wire bytes.
type FirstMessageReadStats struct {
	MessageStarted bool
	ReceivedBytes  int64
	WaitDuration   time.Duration
	ReadDuration   time.Duration
}

// ReadClientFirstMessage applies timeout separately to the wait for the first
// data-message header and to reading its complete payload. Each phase has an
// absolute budget; fragments and control frames cannot keep extending it.
// Idle connections close normally, while an incomplete message uses a policy
// close. Cancellation and lease loss retain their existing close instructions.
// All control closures deliver their handshake before closing and joining the
// reader. The transport remains responsible for enforcing its message limit.
func ReadClientFirstMessage(ctx context.Context, conn FirstMessageConn, timeout time.Duration) (int, []byte, FirstMessageReadStats, error) {
	if conn == nil {
		return 0, nil, FirstMessageReadStats{}, errors.New("openai websocket client connection is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	type result struct {
		clientReadResult
		stats FirstMessageReadStats
	}
	waitStarted := time.Now()
	messageStarted := make(chan time.Time, 1)
	readDone := make(chan result, 1)
	go func() {
		// Control closure must send its close frame while this reader can still
		// process the handshake, so it owns cancellation through CloseNow.
		typ, reader, err := conn.Reader(context.Background())
		startedAt := time.Now()
		stats := FirstMessageReadStats{WaitDuration: startedAt.Sub(waitStarted)}
		if err != nil {
			readDone <- result{clientReadResult: clientReadResult{err: err}, stats: stats}
			return
		}
		stats.MessageStarted = true
		messageStarted <- startedAt
		payload, err := io.ReadAll(reader)
		stats.ReceivedBytes = int64(len(payload))
		stats.ReadDuration = time.Since(startedAt)
		requestcapture.InboundFrame(ctx, typ, payload, err)
		readDone <- result{clientReadResult: clientReadResult{messageType: typ, payload: payload, err: err}, stats: stats}
	}()

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	arm := func(start time.Time) {
		if timeout <= 0 {
			return
		}
		remaining := max(time.Until(start.Add(timeout)), 0)
		if timer == nil {
			timer = time.NewTimer(remaining)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(remaining)
		}
		timeoutCh = timer.C
	}
	arm(waitStarted)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	finish := func(r result) (int, []byte, FirstMessageReadStats, error) {
		return r.messageType, r.payload, r.stats, r.err
	}
	closeAndJoin := func(status int, reason string, cause error) (int, []byte, FirstMessageReadStats, error) {
		_ = conn.Close(status, reason)
		_ = conn.CloseNow()
		r := <-readDone
		return 0, nil, r.stats, NewClientCloseError(status, reason, cause)
	}
	closeCanceled := func() (int, []byte, FirstMessageReadStats, error) {
		cause := context.Cause(ctx)
		if errors.Is(cause, scheduler.ErrOpenAIWSIngressLeaseLost) {
			return closeAndJoin(1013, "websocket ingress capacity lease lost; please reconnect", cause)
		}
		return closeAndJoin(1001, "websocket request canceled", cause)
	}

	started := false
	for {
		select {
		case r := <-readDone:
			return finish(r)
		case start := <-messageStarted:
			started = true
			arm(start)
		case <-ctx.Done():
			return closeCanceled()
		case <-timeoutCh:
			if ctx.Err() != nil {
				return closeCanceled()
			}
			// A header or completed read can arrive alongside the old wait timer.
			// Prefer that progress before deciding that the client stayed idle.
			select {
			case r := <-readDone:
				return finish(r)
			default:
			}
			if !started {
				select {
				case start := <-messageStarted:
					started = true
					arm(start)
					continue
				default:
				}
				return closeAndJoin(1000, "websocket idle before first response.create message", context.DeadlineExceeded)
			}
			return closeAndJoin(1008, "first response.create message read timeout", context.DeadlineExceeded)
		}
	}
}
