package app

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/requestcapture"
	"github.com/TokenFlux/TokenRouter/internal/infra/timingwheel"
	"github.com/TokenFlux/TokenRouter/internal/requestlog"
	"github.com/TokenFlux/TokenRouter/internal/requestlog/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/requestlog/postgres"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
)

// request_log.go constructs request recording, registers its writer lifecycle,
// and mounts administrator lookup routes. Request records use application SQL
// storage for batch writes and diagnostics. Lifecycle registration starts the
// writer and invokes its shutdown drain with the manager's stop context, while
// administrator query routes receive authentication, audit, and rate middleware
// through their route group.

// provideRequestLog constructs request recording over the supplied SQL pool
// and registers its Start and Stop hooks. The pool stays owned by the
// application; this registration manages writer work using cfg's retention
// setting and the request-record log component. Call before manager startup or
// shutdown, while hook registration remains available.
func provideRequestLog(db *sql.DB, cfg *config.Config, manager *lifecycle.Manager) *requestlog.Service {
	service := requestlog.NewService(postgres.NewStore(db), cfg.RequestLog.RetentionDays,
		func(format string, args ...any) { logging.LegacyPrintf("request.records", format, args...) })
	manager.Register(lifecycle.Hook{Name: "RequestRecords", StartOrder: 185, StopOrder: shutdownStageRequestAndSystemLogs, Start: service.Start, Stop: service.Stop})
	return service
}

// provideRequestArchive schedules expiry independently of ingress admission so
// disabling collection also leaves previously captured requests subject to retention.
func provideRequestArchive(cfg *config.Config, manager *lifecycle.Manager, wheel *timingwheel.Wheel, settings *gateway.RuntimeSettings) *requestcapture.Archive {
	base := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if base == "" {
		base = strings.TrimSpace(cfg.Storage.Dir)
	}
	if base == "" {
		base = "./data"
	}
	archive := requestcapture.NewArchive(filepath.Join(base, "request-captures"))
	days := cfg.RequestLog.RetentionDays
	if days <= 0 {
		days = 30
	}
	const task = "request_archive_retention"
	const refreshTask = "request_archive_setting"
	refresh := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := settings.RefreshRequestCapture(ctx); err != nil {
			slog.Warn("request capture setting unavailable", "error", err)
		}
	}
	manager.Register(lifecycle.Hook{
		Name: "RequestArchiveRetention", StartOrder: 185, StopOrder: shutdownStageLocalCaches,
		Start: func(context.Context) error {
			refresh()
			wheel.ScheduleRecurring(refreshTask, time.Minute, refresh)
			wheel.ScheduleRecurring(task, time.Hour, func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := archive.Prune(ctx, time.Now().UTC().AddDate(0, 0, -days)); err != nil {
					slog.Warn("request archive retention failed", "error", err)
				}
			})
			return nil
		}, Stop: func(context.Context) error { wheel.CancelAndWait(refreshTask); wheel.CancelAndWait(task); return nil },
	})
	return archive
}

// registerRequestLogRoutes mounts record lookup and writer health below
// /admin/requests. The supplied adminAuth, auditLog, and limiter run in that
// order for all three routes; the handler also checks the authenticated role.
func registerRequestLogRoutes(v1 *gin.RouterGroup, requests *requestlog.Service, adminAuth, auditLog, limiter gin.HandlerFunc) {
	handler := httpapi.NewHandler(requests)
	group := v1.Group("/admin/requests", adminAuth, auditLog, limiter)
	adminapi.Register(group, ManagementOperations["requests.list"], handler.Find)
	adminapi.Register(group, ManagementOperations["requests.health"], handler.Health)
	adminapi.Register(group, ManagementOperations["requests.get"], handler.Find)
}
