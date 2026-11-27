package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/appconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/httptransport"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpinfo"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/redisinspect"
	"github.com/olaola-chat/ps-devtools-mcp/internal/slacknotify"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testapi"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdb"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testredis"
	"github.com/olaola-chat/ps-devtools-mcp/internal/usersnapshot"
)

const (
	defaultQueryURL  = "http://127.0.0.1/gk/v1/external/testEnvQuery"
	defaultTimeout   = 12 * time.Second
	defaultMaxBodyMB = 2
	shutdownTimeout  = 10 * time.Second
	deploymentWindow = 15 * time.Minute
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
	var notifier testdeploy.DeploymentNotifier
	var smokeChecker *testdeploy.SmokeChecker
	if config.SlackDeployWebhookURL != "" {
		webhookClient := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		webhook, err := slacknotify.NewWebhook(config.SlackDeployWebhookURL, webhookClient)
		if err != nil {
			logger.Fatal(err)
		}
		notifier = webhook
	}
	if config.DeploySmokeConfig != "" {
		smoke, err := testdeploy.LoadSmokeConfig(config.DeploySmokeConfig)
		if err != nil {
			logger.Fatal(err)
		}
		smokeChecker = smoke
	}
	deployService := testdeploy.NewServiceWithOptions(nil, notifier, smokeChecker, logger)
	deployManager := testdeploy.NewManager(deployService)
	if config.DeployHistoryPath != "" {
		deployManager = testdeploy.NewManagerWithHistory(deployService, config.DeployHistoryPath, logger)
	}
	defer func() {
		// 自部署时脚本正在等 supervisorctl restart 完成，取消或等待部署
		// goroutine 都会死锁或把脚本杀死在 stop/start 之间；部署脚本在独立
		// 进程组中继续执行，日志提示其 ID 便于事后排查。
		for _, id := range deployManager.ShutdownDetached() {
			logger.Printf("deployment_manager_shutdown action=detached deployment=%s", id)
		}
	}()
	services := mcpserver.Services{
		DB: service, Redis: redisService,
		UserSnapshot:   usersnapshot.NewService(dbClient, logger),
		RedisInspector: redisinspect.NewService(redisService, logger),
		TestLogs:       testlogs.Unavailable{},
		TestBot:        testbot.Unavailable{},
		TestDeploy:     deployService, TestDeployJobs: deployManager,
		MCPInfo:     mcpinfo.NewService(mcpserver.Version, resolveRevision(), config.Transport, config.ListenAddress),
		ProcessLogs: processlogs.Unavailable{},
	}
	if raw := os.Getenv("PS_MCP_TESTBOT_RUN_NUMBERS_JSON"); raw != "" {
		if config.Transport != appconfig.TransportHTTP || len(config.AuthTokens) == 0 {
			logger.Fatal("TestBot run requires HTTP and MCP token authentication")
		}
		var numbers []string
		if json.Unmarshal([]byte(raw), &numbers) != nil {
			logger.Fatal("PS_MCP_TESTBOT_RUN_NUMBERS_JSON must be a JSON array of reserved test numbers")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		var routeRoots []string
		if roots := os.Getenv("PS_MCP_TESTBOT_RUN_ROUTE_PREFIXES_JSON"); roots != "" {
			if json.Unmarshal([]byte(roots), &routeRoots) != nil || len(routeRoots) == 0 {
				logger.Fatal("PS_MCP_TESTBOT_RUN_ROUTE_PREFIXES_JSON must be a nonempty JSON array of App route prefixes")
			}
		}
		services.TestBotRun, err = testbot.NewDevRun(&http.Client{Timeout: defaultTimeout, Transport: transport}, os.Getenv("PS_MCP_TESTBOT_RUN_AREA"), numbers, os.Getenv("PS_MCP_TESTBOT_RUN_VERIFY_CODE"), routeRoots...)
		if err != nil {
			logger.Fatal(err)
		}
		services.TestBotPrincipal = httptransport.Principal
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
	}
	if config.ProcessLogsConfig != "" {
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

	server := mcpserver.New(services)
	if config.Transport == appconfig.TransportHTTP {
		if err := runHTTP(config, server, logger); err != nil {
			logger.Fatal(err)
		}
		return
	}

	// STDIO carries MCP JSON-RPC on stdout. Diagnostics must stay on stderr or
	// they corrupt the protocol stream and disconnect the client.
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		logger.Fatal(err)
	}
}

func runHTTP(config appconfig.Config, server *mcp.Server, logger *log.Logger) error {
	tokens := make(map[string]string, len(config.AuthTokens)+1)
	for name, token := range config.AuthTokens {
		tokens[name] = token
	}
	if config.AuthToken != "" {
		tokens["legacy"] = config.AuthToken
	}
	handler := httptransport.NewHandler(server, tokens, config.MaxConcurrent, logger)
	httpServer := &http.Server{
		Addr:              config.ListenAddress,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		// Deployment is an authenticated, bounded operation but compiling a legacy
		// Go service can take several minutes on 004.
		WriteTimeout: deploymentWindow,
		IdleTimeout:  60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
