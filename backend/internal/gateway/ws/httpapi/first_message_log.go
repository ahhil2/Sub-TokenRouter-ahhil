package httpapi

import (
	"context"
	"errors"
	"io"
	"strconv"
	"time"

	coderws "github.com/coder/websocket"
	"go.uber.org/zap"

	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
)

// logFirstMessageReadFailure separates idle or closed preconnections from
// incomplete client messages. Diagnostic fields describe progress only.
func logFirstMessageReadFailure(log *zap.Logger, timeout time.Duration, stats gatewayws.FirstMessageReadStats, err error, clientIP, closeStatus, closeReason string) {
	message := "openai.websocket_read_first_message_failed"
	info := false
	if closeErr, ok := errors.AsType[*gatewayws.ClientCloseError](err); ok {
		closeStatus = strconv.Itoa(closeErr.Status)
		closeReason = closeErr.Reason
		if closeErr.Status == int(coderws.StatusNormalClosure) && errors.Is(err, context.DeadlineExceeded) {
			message = "openai.websocket_first_message_idle_timeout"
			info = true
		} else if closeErr.Status == int(coderws.StatusGoingAway) {
			message = "openai.websocket_closed_before_first_message"
			info = true
		}
	} else if !stats.MessageStarted && (errors.Is(err, io.EOF) || coderws.CloseStatus(err) == coderws.StatusNormalClosure || coderws.CloseStatus(err) == coderws.StatusGoingAway) {
		message = "openai.websocket_closed_before_first_message"
		info = true
	}
	fields := []zap.Field{
		zap.Error(err),
		zap.String("client_ip", clientIP),
		zap.String("close_status", closeStatus),
		zap.String("close_reason", closeReason),
		zap.Duration("read_timeout", timeout),
		zap.Bool("first_message_started", stats.MessageStarted),
		zap.Int64("first_message_received_bytes", stats.ReceivedBytes),
		zap.Duration("first_message_wait", stats.WaitDuration),
		zap.Duration("first_message_read", stats.ReadDuration),
	}
	if info {
		log.Info(message, fields...)
	} else {
		log.Warn(message, fields...)
	}
}
