package httpapi

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
)

func TestFirstMessageReadLogSeparatesIdleFromIncompleteMessages(t *testing.T) {
	for _, test := range []struct {
		name    string
		stats   gatewayws.FirstMessageReadStats
		err     error
		message string
		level   zap.AtomicLevel
		status  string
	}{
		{
			name:    "idle preconnection",
			err:     gatewayws.NewClientCloseError(1000, "websocket idle before first response.create message", context.DeadlineExceeded),
			message: "openai.websocket_first_message_idle_timeout", level: zap.NewAtomicLevelAt(zap.InfoLevel), status: "1000",
		},
		{
			name:    "incomplete payload",
			stats:   gatewayws.FirstMessageReadStats{MessageStarted: true, ReceivedBytes: 4096},
			err:     gatewayws.NewClientCloseError(1008, "first response.create message read timeout", context.DeadlineExceeded),
			message: "openai.websocket_read_first_message_failed", level: zap.NewAtomicLevelAt(zap.WarnLevel), status: "1008",
		},
		{
			name:    "peer closed idle connection",
			err:     fmt.Errorf("failed to read frame header: %w", io.EOF),
			message: "openai.websocket_closed_before_first_message", level: zap.NewAtomicLevelAt(zap.InfoLevel), status: "-",
		},
		{
			name:    "peer truncated a message",
			stats:   gatewayws.FirstMessageReadStats{MessageStarted: true, ReceivedBytes: 123},
			err:     fmt.Errorf("failed to read message: %w", io.EOF),
			message: "openai.websocket_read_first_message_failed", level: zap.NewAtomicLevelAt(zap.WarnLevel), status: "-",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			core, logs := observer.New(zap.DebugLevel)
			logFirstMessageReadFailure(zap.New(core), 30*time.Second, test.stats, test.err, "192.0.2.1", "-", "-")
			require.Equal(t, 1, logs.Len())
			entry := logs.All()[0]
			require.Equal(t, test.message, entry.Message)
			require.Equal(t, test.level.Level(), entry.Level)
			fields := entry.ContextMap()
			require.Equal(t, test.status, fields["close_status"])
			require.Equal(t, test.stats.MessageStarted, fields["first_message_started"])
			require.Equal(t, test.stats.ReceivedBytes, fields["first_message_received_bytes"])
			require.NotContains(t, fields, "payload")
		})
	}
}
