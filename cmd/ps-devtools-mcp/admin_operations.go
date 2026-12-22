package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"strings"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminconsole"
	"github.com/olaola-chat/ps-devtools-mcp/internal/appconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdb"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testredis"
)

func adminInventory(raw, supervisorMode string, services mcpserver.Services) (*testdeploy.Inventory, error) {
	if strings.TrimSpace(raw) != "" && supervisorMode != "1" {
		return nil, errors.New("PS_DEVTOOLS_SERVICE_INVENTORY_JSON requires PS_DEVTOOLS_SUPERVISOR_STATUS=1")
	}
	var approved []string
	if logs, ok := services.ProcessLogs.(*processlogs.Service); ok {
		approved, _ = logs.Sources()
	}
	return testdeploy.NewInventory(raw, approved)
}

func adminOperations(config appconfig.Config, services mcpserver.Services, db *sql.DB, logger *log.Logger) adminconsole.Operations {
	ops := adminconsole.Operations{Processes: services.TestDeploy, Logger: logger}
	flow := adminconsole.ModuleProbe{Name: "flow"}
	if services.TestFlow != nil {
		list, _ := services.TestFlow.ListServices(context.Background(), testdeploy.ListServicesInput{})
		if len(list.Services) > 0 {
			ops.Flow = services.TestFlow
			flow.Check = func(ctx context.Context) error {
				_, err := services.TestFlow.ListServices(ctx, testdeploy.ListServicesInput{})
				return err
			}
		}
	}
	processLogs := adminconsole.ModuleProbe{Name: "process_logs"}
	var approvedLogs []string
	if logs, ok := services.ProcessLogs.(*processlogs.Service); ok {
		ops.Logs = logs
		processLogs.Check = logs.Check
		approvedLogs, _ = logs.Sources()
	}
	if os.Getenv("PS_DEVTOOLS_SUPERVISOR_STATUS") != "0" {
		ops.Discovery = testdeploy.NewAutoDiscovery(approvedLogs)
	}
	testLogs := adminconsole.ModuleProbe{Name: "test_logs"}
	if config.LogMCPCommand != "" && services.TestLogs != nil {
		ops.Runtime = services.TestLogs
		testLogs.Check = func(ctx context.Context) error {
			_, err := services.TestLogs.ListSources(ctx, testlogs.ListSourcesInput{})
			return err
		}
	}
	testBot := adminconsole.ModuleProbe{Name: "test_bot"}
	if config.TestBotEnabled() {
		testBot.Check = func(ctx context.Context) error {
			_, err := services.TestBot.List(ctx, testbot.ListInput{})
			return err
		}
	} else if services.TestBotRun != nil || services.TestBotMobileRun != nil || services.TestBotPreflight != nil {
		testBot.Mode = "configured"
		testBot.Check = func(ctx context.Context) error { return ctx.Err() }
	}
	dbMode, redisMode := "http", "http"
	if config.DirectDBEnabled() {
		dbMode = "direct"
	}
	if config.DirectRedisEnabled() {
		redisMode = "direct"
	}
	dbProbe := adminconsole.ModuleProbe{Name: "test_db", Mode: dbMode}
	if services.DB != nil {
		dbProbe.Check = func(ctx context.Context) error {
			_, err := services.DB.Query(ctx, testdb.QueryInput{Statement: "SELECT 1 LIMIT 1", Engine: testdb.EngineXianshiSQL})
			return err
		}
	}
	redisProbe := adminconsole.ModuleProbe{Name: "test_redis", Mode: redisMode}
	if services.Redis != nil {
		redisProbe.Check = func(ctx context.Context) error {
			_, err := services.Redis.Query(ctx, testredis.QueryInput{Command: "EXISTS ps_devtools_health_probe"})
			return err
		}
	}
	ops.Probes = []adminconsole.ModuleProbe{
		{Name: "admin_db", Mode: "direct", Check: db.PingContext},
		dbProbe, redisProbe, flow, processLogs, testLogs, testBot,
	}
	return ops
}
