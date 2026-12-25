package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminaudit"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminconsole"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/appconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/httptransport"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpinfo"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

// wireLocalAIProjection prepares the T08 read-only local-AI projection
// backends. The caller applies them to the live server registry via
// mcpserver.RegisterProjection only when PS_DEVTOOLS_LOCAL_AI=1; the default
// (unset) keeps the stdio/HTTP MCP tool surface unchanged and returns nil.
func localAIProjectionBackends(operations adminconsole.Operations, monitorReader adminconsole.MonitorReader, store *adminstore.Store, events *adminconsole.EventBuffer) *mcpserver.ProjectionBackends {
	if os.Getenv("PS_DEVTOOLS_LOCAL_AI") != "1" {
		return nil
	}
	return &mcpserver.ProjectionBackends{
		ListMonitoredServices: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionMonitoredServices(ctx, operations)
		},
		GetSystemMetrics: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionSystemMetrics(monitorReader)
		},
		GetMetricsHistory: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionMetricsHistory(monitorReader, "host", "cpu_pct", "1h", "", "")
		},
		GetMCPCallStats: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionCallStats(ctx, store, "24h", "", "")
		},
		ListActiveAlerts: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionAlerts(events)
		},
		GetConfigDiff: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionConfigDiff(ctx, store)
		},
		GetDiagnosticSnapshot: func(ctx context.Context) (any, error) {
			return adminconsole.ProjectionDiagnosticSnapshot(ctx, operations, monitorReader, store, events)
		},
	}
}

func monitorDeviceAllowlist() monitor.DeviceAllowlist {
	parse := func(key string) []string {
		var devices []string
		for name := range strings.SplitSeq(os.Getenv(key), ",") {
			if name = strings.TrimSpace(name); name != "" {
				devices = append(devices, name)
			}
		}
		return devices
	}
	return monitor.DeviceAllowlist{
		Interfaces:   parse("PS_DEVTOOLS_MONITOR_INTERFACES"),
		BlockDevices: parse("PS_DEVTOOLS_MONITOR_BLOCK_DEVICES"),
	}
}

func withConsoleLab(opts adminconsole.Options, lab adminconsole.LabService, audit *adminstore.Store) adminconsole.Options {
	opts.Lab = lab
	opts.LabAudit = audit
	return opts
}

func serveHTTP(config appconfig.Config, services mcpserver.Services, history *testdeploy.Manager, logger *log.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	settings, err := loadAdminSettings()
	if err != nil {
		return err
	}
	if settings.Socket == "" {
		return runHTTP(ctx, config, mcpserver.New(services), logger, nil)
	}
	inventory, err := adminInventory(os.Getenv("PS_DEVTOOLS_SERVICE_INVENTORY_JSON"), os.Getenv("PS_DEVTOOLS_SUPERVISOR_STATUS"), services)
	if err != nil {
		return err
	}
	db, err := openAdminDB(settings.MySQLDSN)
	if err != nil {
		return err
	}
	defer db.Close()
	store := adminstore.New(db)
	state := runtimeconfig.New(true, func(ctx context.Context) (runtimeconfig.Snapshot, error) {
		version, err := store.Current(ctx)
		return runtimeconfig.Snapshot{Version: version.ID, MaxRows: version.MaxRows, Settings: version.Settings}, err
	})
	events := adminconsole.NewEventBuffer()
	audit := adminaudit.New(store, logger)
	audit.SetObserver(events.Record)
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := audit.Close(closeCtx); err != nil {
			logger.Print("operation=admin_audit stage=shutdown result=timeout")
		}
	}()
	services.Audit = audit
	services.AuditPrincipal = httptransport.Principal
	services.Snapshot = func() runtimeconfig.Snapshot { return state.Status().Snapshot }
	lab := wireLab(db, &services, config)
	var consoleLab adminconsole.LabService
	if lab.store != nil {
		consoleLab = labConsoleAdapter{store: lab.store, mobile: services.TestBotMobileRun, ready: lab.ready}
	}
	operations := adminOperations(config, services, db, logger)
	if inventory != nil {
		operations.Inventory = inventory
	}
	var sampler *monitor.Sampler
	var traffic *monitor.HTTPMetrics
	var monitorReader adminconsole.MonitorReader
	if os.Getenv("PS_DEVTOOLS_MONITOR") == "1" {
		traffic = &monitor.HTTPMetrics{}
		sampler = monitor.New(monitor.NewSystemProvider(monitorDeviceAllowlist()), operations.MonitorTargets, monitor.NewSelfProbe(db, traffic))
		sampler.SetEventHook(events.RecordAt)
		monitorReader = sampler
	}
	// T08: the local-AI projection is registered on the same live server
	// instance so audit middleware covers its calls. Default-off (unset env)
	// keeps the tool surface identical to previous releases.
	server, registry, toolNames := mcpserver.NewWithRegistry(services)
	if backends := localAIProjectionBackends(operations, monitorReader, store, events); backends != nil {
		toolNames = mcpserver.RegisterProjection(registry, *backends)
	}
	store = adminstore.New(db, toolNames...)
	refreshConfig(ctx, state, lab)
	handler, err := adminconsole.New(withConsoleLab(adminconsole.Options{
		Operations: operations,
		Monitor:    monitorReader,
		Events:     events,
		Origin:     settings.Origin,
		LocalToken: settings.LocalToken,
		Store:      store, Supported: true, BaselineRows: runtimeconfig.MaxRows,
		QueryRowsUnsupported: !config.DirectDBEnabled(), ToolNames: toolNames,
		Runtime: func(ctx context.Context) any {
			info, _ := services.MCPInfo.Get(ctx, mcpinfo.Input{})
			return info
		},
		ConfigStatus:  func() any { return state.Status() },
		TestLabStatus: lab.status,
		FlowHistory:   func(ctx context.Context) (any, error) { return recentFlow(ctx, history) },
		AuditStats:    func() any { return audit.Stats() },
	}, consoleLab, store))
	if err != nil {
		return err
	}
	listener, err := adminconsole.ListenUnix(settings.Socket)
	if err != nil {
		return fmt.Errorf("listen for admin console: %w", err)
	}
	defer listener.Close()
	admin := &http.Server{
		Handler: handler, ConnContext: adminconsole.UnixConnContext,
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 60 * time.Second,
		IdleTimeout: 30 * time.Second,
	}
	adminDone := make(chan error, 1)
	go func() { adminDone <- admin.Serve(listener) }()
	go func() {
		if err := <-adminDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Print("operation=admin_console stage=serve result=failed")
		}
	}()
	refreshCtx, cancelRefresh := context.WithCancel(ctx)
	refreshDone := make(chan struct{})
	go func() {
		defer close(refreshDone)
		pollConfig(refreshCtx, state, lab)
	}()
	janitorDone := make(chan struct{})
	go func() {
		defer close(janitorDone)
		lab.runJanitor(refreshCtx, logger)
	}()
	defer func() {
		cancelRefresh()
		<-refreshDone
		<-janitorDone
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := admin.Shutdown(closeCtx); err != nil {
			_ = admin.Close()
		}
	}()
	if sampler != nil {
		monitorCtx, cancelMonitor := context.WithCancel(ctx)
		monitorDone := make(chan struct{})
		go func() {
			defer close(monitorDone)
			sampler.Run(monitorCtx)
		}()
		defer func() {
			cancelMonitor()
			<-monitorDone
		}()
	}
	return runHTTP(ctx, config, server, logger, traffic)
}

func pollConfig(ctx context.Context, state *runtimeconfig.State, lab *labRuntime) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refreshConfig(ctx, state, lab)
		}
	}
}

func refreshConfig(ctx context.Context, state *runtimeconfig.State, lab *labRuntime) {
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	state.Refresh(queryCtx)
	cancel()
	labCtx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	lab.apply(labCtx, state.Status().Snapshot.TestLab)
}

func openAdminDB(dsn string) (*sql.DB, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil || cfg.DBName != "config" || cfg.User == "" || cfg.Passwd == "" ||
		(cfg.Net != "tcp" && cfg.Net != "unix") || cfg.MultiStatements || cfg.AllowAllFiles {
		return nil, errors.New("admin MySQL DSN requires dedicated credentials for the config database via TCP or Unix socket")
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout = 3 * time.Second
	cfg.WriteTimeout = 3 * time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("invalid admin MySQL DSN connection settings")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	return db, nil
}

func recentFlow(ctx context.Context, history *testdeploy.Manager) (any, error) {
	recent, err := history.Recent(ctx, testdeploy.RecentDeploymentsInput{Limit: 50})
	type trigger struct {
		ID        string                      `json:"deployment_id"`
		Service   string                      `json:"service"`
		Status    testdeploy.DeploymentStatus `json:"status"`
		StartedAt time.Time                   `json:"started_at"`
	}
	result := make([]trigger, 0, len(recent.Deployments))
	for _, task := range recent.Deployments {
		switch task.Status {
		case testdeploy.FlowTriggered, testdeploy.FlowRejected, testdeploy.FlowUnknown:
			result = append(result, trigger{task.DeploymentID, task.Service, task.Status, task.StartedAt})
		}
	}
	return result, err
}
