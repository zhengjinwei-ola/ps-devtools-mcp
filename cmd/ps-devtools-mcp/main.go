package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"runtime/debug"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminconsole"
	"github.com/olaola-chat/ps-devtools-mcp/internal/appconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/httptransport"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpinfo"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/redisinspect"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testapi"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdb"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testredis"
	"github.com/olaola-chat/ps-devtools-mcp/internal/usersnapshot"
)

const (
	defaultQueryURL  = "http://127.0.0.1/gk/v1/external/testEnvQuery"
	defaultTimeout   = 12 * time.Second
	defaultMaxBodyMB = 2
	shutdownTimeout  = 10 * time.Second
)

// buildRevision 由部署脚本通过 -ldflags "-X main.buildRevision=<sha>" 注入；
// 本地 go build/test 未注入时回退到 VCS build info，再回退 "dev"。
var buildRevision string

func resolveRevision() string {
	if buildRevision != "" {
		return buildRevision
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return "dev"
}

func main() {
	logger := log.New(os.Stderr, "ps-devtools-mcp ", log.LstdFlags|log.LUTC)
	config, err := appconfig.Parse(os.Args[1:], os.Getenv)
	if err != nil {
		logger.Fatal(err)
	}
	endpoint := os.Getenv("PS_TEST_QUERY_URL")
	if endpoint == "" {
		endpoint = defaultQueryURL
	}

	client, err := testdb.NewHTTPClient(endpoint, &http.Client{Timeout: defaultTimeout}, defaultMaxBodyMB<<20)
	if err != nil {
		logger.Fatal(err)
	}
	var dbClient interface {
		Query(context.Context, testdb.QueryInput) (testdb.QueryOutput, error)
	} = client
	if config.DirectDBEnabled() {
		directClient, err := testdb.OpenMySQLClient(context.Background(), testdb.MySQLConfig{
			Host: config.TestDBHost, Port: config.TestDBPort,
			User: config.TestDBUser, Password: config.TestDBPassword,
			XianshiDatabase: config.XianshiDatabase, ConfigDatabase: config.ConfigDatabase,
		})
		if err != nil {
			logger.Fatal(err)
		}
		defer directClient.Close()
		dbClient = directClient
		logger.Printf("test_database=direct host=%q port=%d user=%q", config.TestDBHost, config.TestDBPort, config.TestDBUser)
	}
	service := testdb.NewService(dbClient, logger)
	var redisClient testredis.Client = testredis.NewHTTPClient(client)
	if config.DirectRedisEnabled() {
		directRedis, err := testredis.OpenDirectClient(context.Background(), testredis.DirectConfig{
			Address: config.TestRedisAddress, Password: config.TestRedisPassword, Database: config.TestRedisDatabase,
		})
		if err != nil {
			logger.Fatal(err)
		}
		defer directRedis.Close()
		redisClient = directRedis
		logger.Printf("test_redis=direct address=%q database=%d", config.TestRedisAddress, config.TestRedisDatabase)
	}
	redisService := testredis.NewService(redisClient, logger)
	processService := testdeploy.NewService(logger)
	if os.Getenv("PS_DEVTOOLS_SUPERVISOR_STATUS") == "1" {
		processService = testdeploy.NewServiceWithSupervisorStatus(logger)
	}
	// Keep the legacy history reader without wiring a local deployment runner.
	deployManager := testdeploy.NewManager(nil)
	if config.DeployHistoryPath != "" {
		deployManager = testdeploy.NewManagerWithHistory(nil, config.DeployHistoryPath, logger)
	}
	flowService, err := testdeploy.NewFlowService(os.Getenv, nil, deployManager)
	if err != nil {
		logger.Fatal(err)
	}
	services := mcpserver.Services{
		DB: service, Redis: redisService,
		UserSnapshot:   usersnapshot.NewService(dbClient, logger),
		RedisInspector: redisinspect.NewService(redisService, logger),
		TestLogs:       testlogs.Unavailable{},
		TestBot:        testbot.Unavailable{},
		TestDeploy:     processService, TestDeployJobs: deployManager, TestFlow: flowService,
		MCPInfo:     mcpinfo.NewService(mcpserver.Version, resolveRevision(), config.Transport, config.ListenAddress),
		ProcessLogs: processlogs.Unavailable{},
	}
	if raw := os.Getenv("PS_MCP_TESTBOT_PREFLIGHT_RANGES_JSON"); raw != "" && config.Transport == appconfig.TransportHTTP {
		if len(config.AuthTokens) == 0 && config.AuthToken == "" {
			logger.Fatal("TestBot preflight requires HTTP and MCP token authentication")
		}
		ranges, err := testbot.ParsePreflightRanges(raw)
		if err != nil {
			logger.Fatalf("PS_MCP_TESTBOT_PREFLIGHT_RANGES_JSON: %v", err)
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		services.TestBotPreflight, err = testbot.NewDevPreflight(&http.Client{Timeout: defaultTimeout, Transport: transport}, os.Getenv("PS_MCP_TESTBOT_PREFLIGHT_AREA"), ranges)
		if err != nil {
			logger.Fatal(err)
		}
		services.TestBotPrincipal = httptransport.Principal
		if os.Getenv("PS_MCP_TESTBOT_RUN_VERIFY_CODE") != "" {
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.Proxy = nil
			var routeRoots []string
			if roots := os.Getenv("PS_MCP_TESTBOT_RUN_ROUTE_PREFIXES_JSON"); roots != "" {
				if json.Unmarshal([]byte(roots), &routeRoots) != nil || len(routeRoots) == 0 {
					logger.Fatal("PS_MCP_TESTBOT_RUN_ROUTE_PREFIXES_JSON must be a nonempty JSON array of App route prefixes")
				}
			}
			services.TestBotMobileRun, err = testbot.NewDevMobileRun(&http.Client{Timeout: defaultTimeout, Transport: transport}, os.Getenv("PS_MCP_TESTBOT_PREFLIGHT_AREA"), ranges, os.Getenv("PS_MCP_TESTBOT_RUN_VERIFY_CODE"), os.Getenv("PS_MCP_TESTBOT_REGISTRATION_PASSWORD"), routeRoots...)
			if err != nil {
				logger.Fatal(err)
			}
			if err := services.TestBotMobileRun.ConfigureLoginMobiles(os.Getenv("PS_MCP_TESTBOT_LOGIN_MOBILES_JSON")); err != nil {
				logger.Fatalf("PS_MCP_TESTBOT_LOGIN_MOBILES_JSON: %v", err)
			}
		}

		logsConfig, err := processlogs.LoadConfig(config.ProcessLogsConfig)
		if err != nil {
			logger.Fatal(err)
		}
		services.ProcessLogs = processlogs.NewService(logsConfig, logger)
	}
	if config.TestBotEnabled() {
		botConfig, err := testbot.LoadConfig(config.TestBotConfig)
		if err != nil {
			logger.Fatal(err)
		}
		botClient := &http.Client{Timeout: defaultTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		services.TestBot, err = testbot.NewService(botConfig, testbot.Credentials{Area: config.TestBotArea, Mobile: config.TestBotMobile, Password: config.TestBotPassword}, botClient, logger)
		if err != nil {
			logger.Fatal(err)
		}
	}
	apiClient := &http.Client{Timeout: defaultTimeout}
	services.ReadOnlyAPI, err = testapi.NewService(apiClient, defaultMaxBodyMB<<20, logger)
	if err != nil {
		logger.Fatal(err)
	}
	if config.LogMCPCommand != "" {
		bridge := testlogs.NewLazy(config.LogMCPCommand, config.LogMCPArgs, logger)
		defer bridge.Close()
		services.TestLogs = bridge
	}

	if config.Transport == appconfig.TransportHTTP {
		if os.Getenv("PS_MCP_TEST_LAB_ENABLED") == "1" && services.TestBotMobileRun != nil {
			services.TestLabEnabled = true
			key := []byte(os.Getenv("PS_MCP_TEST_LAB_ACCOUNT_KEY"))
			var fixedArea, fixedMobile string
			fixed, hasFixed := services.TestBot.(*testbot.Service)
			if hasFixed {
				fixedArea, fixedMobile = config.TestBotArea, config.TestBotMobile
				fixed.ConfigureLab(nil, key)
			}
			services.TestBotMobileRun.ConfigureLabUnavailable()
			lab, err := testlab.Open(os.Getenv("PS_MCP_TEST_LAB_MYSQL_DSN"))
			if err == nil && len(key) < 32 {
				_ = lab.Close()
				err = testlab.ErrUnavailable
			} else if err == nil {
				defer lab.Close()
				ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
				err = lab.Recover(ctx)
				cancel()
			}
			if err == nil {
				err = services.TestBotMobileRun.ConfigureLab(lab, key, fixedArea, fixedMobile)
			}
			if err != nil {
				logger.Print("operation=test_lab stage=startup reason=store_unavailable")
			} else {
				if hasFixed {
					fixed.ConfigureLab(lab, key)
				}
				lab.ConfigureBotSampler(usersnapshot.NewService(dbClient, logger))
				services.TestLab = lab
				janitorCtx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go lab.RunJanitor(janitorCtx, func(error) {
					logger.Print("operation=test_lab stage=janitor reason=store_unavailable")
				})
			}
		}
		var consoleLab adminconsole.LabService
		if services.TestLab != nil {
			consoleLab = labConsoleAdapter{store: services.TestLab, mobile: services.TestBotMobileRun}
		}
		if err := serveHTTP(config, services, deployManager, logger, consoleLab); err != nil {
			logger.Fatal(err)
		}
		return
	}

	// STDIO carries MCP JSON-RPC on stdout. Diagnostics must stay on stderr or
	// they corrupt the protocol stream and disconnect the client.
	server := mcpserver.New(services)
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		logger.Fatal(err)
	}
}

func runHTTP(ctx context.Context, config appconfig.Config, server *mcp.Server, logger *log.Logger, traffic *monitor.HTTPMetrics) error {
	tokens := make(map[string]string, len(config.AuthTokens)+1)
	for name, token := range config.AuthTokens {
		tokens[name] = token
	}
	if config.AuthToken != "" {
		tokens["legacy"] = config.AuthToken
	}
	handler := httptransport.NewHandler(server, tokens, config.MaxConcurrent, logger)
	if traffic != nil {
		handler = traffic.Wrap(handler)
	}
	httpServer := &http.Server{
		Addr:              config.ListenAddress,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		// Keep the existing budget for independent Supervisor operations.
		WriteTimeout: 15 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}

	serverError := make(chan error, 1)
	go func() {
		logger.Printf("transport=http listen=%q path=/mcp", config.ListenAddress)
		serverError <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-serverError:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}
