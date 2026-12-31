package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/andreazorzetto/yh/highlight"
	"github.com/hokaccha/go-prettyjson"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"gopkg.in/yaml.v3"

	_ "time/tzdata"

	sdk "go.opentelemetry.io/otel/sdk/metric"

	"github.com/looplj/axonhub/conf"
	"github.com/looplj/axonhub/internal/build"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/metrics"
	"github.com/looplj/axonhub/internal/server"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/llm/transformer/antigravity"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "reload":
			handleReload()
			return
		case "config":
			handleConfigCommand()
			return
		case "version", "--version", "-v":
			showVersion()
			return
		case "help", "--help", "-h":
			showHelp()
			return
		case "build-info":
			showBuildInfo()
			return
		}
	}

	startServer()
}

func showBuildInfo() {
	fmt.Println(build.GetBuildInfo())
}

type logger struct {
	stderr io.Writer
}

func (l *logger) LogEvent(event fxevent.Event) {
	log.Debug(context.Background(), "fx event", log.Any("event", event))

	// fx only reports a startup failure through this event and then exits with
	// code 1. The log config may not be applied yet, so also write to stderr.
	if e, ok := event.(*fxevent.Started); ok && e.Err != nil {
		log.Error(context.Background(), "failed to start server", log.Cause(e.Err))
		fmt.Fprintf(l.stderr, "failed to start server: %v\n", e.Err)
	}
}

func startServer() {
	server.Run(
		fx.StartTimeout(60*time.Second),
		fx.StopTimeout(30*time.Second),
		fx.WithLogger(func() fxevent.Logger {
			return &logger{stderr: os.Stderr}
		}),
		conf.Module,
		fx.Provide(metrics.NewProvider),
		fx.Invoke(func(lc fx.Lifecycle, cfg server.Config) {
			lc.Append(fx.Hook{
				OnStart: func(ctx context.Context) error {
					if cfg.PidFile == "" {
						return nil
					}
					pidFile := expandHome(cfg.PidFile)
					if err := writePidFile(pidFile); err != nil {
						return fmt.Errorf("write PID file %s: %w", pidFile, err)
					}
					return nil
				},
				OnStop: func(ctx context.Context) error {
					if cfg.PidFile == "" {
						return nil
					}
					pidFile := expandHome(cfg.PidFile)
					if err := os.Remove(pidFile); err != nil && !os.IsNotExist(err) {
						return fmt.Errorf("remove PID file %s: %w", pidFile, err)
					}
					return nil
				},
			})
		}),
		fx.Invoke(func(lc fx.Lifecycle, server *server.Server, provider *sdk.MeterProvider, ent *ent.Client, requestSvc *biz.RequestService) {
			lc.Append(fx.Hook{
				OnStart: func(ctx context.Context) error {
					if provider != nil {
						return metrics.SetupMetrics(provider, server.Config.Name)
					}

					return nil
				},
				OnStop: func(ctx context.Context) error {
					if provider != nil {
						return provider.Shutdown(ctx)
					}

					return nil
				},
			})
			lc.Append(fx.Hook{
				OnStart: func(ctx context.Context) error {
					// Run cleanup asynchronously with timeout to avoid blocking startup
					go func() {
						cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second) //nolint:gosec // intentional detached context
						defer cancel()

						if err := requestSvc.ClearStaleProcessingOnStartup(cleanupCtx); err != nil {
							log.Warn(context.Background(), "failed to cancel stale processing records on startup", log.Cause(err))
						}
					}()

					go func() {
						err := server.Run()
						if err != nil {
							log.Error(context.Background(), "server run error:", log.Cause(err))
							os.Exit(1)
						}
					}()
					go antigravity.InitVersion(context.Background()) //nolint:gosec // intentional detached context

					return nil
				},
				OnStop: func(ctx context.Context) error {
					err := server.Shutdown(ctx)
					if err != nil {
						log.Error(context.Background(), "server shutdown error:", log.Cause(err))
					}

					err = ent.Close()
					if err != nil {
						log.Error(context.Background(), "ent close error:", log.Cause(err))
					}

					return nil
				},
			})
		}),
		// Register this hook after the server hook so Fx stops the signal loop
		// before closing the HTTP server and database connections.
		fx.Invoke(func(lc fx.Lifecycle, loader *conf.Loader, ipAccessControl *middleware.IPAccessControlConfig) {
			registerConfigReload(lc, loader, ipAccessControl)
		}),
	)
}

func handleReload() {
	cfg, err := conf.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Reload failed: load config: %v\n", err)
		os.Exit(1)
	}
	if cfg.APIServer.PidFile == "" {
		fmt.Fprintf(os.Stderr, "Reload failed: pid_file not configured\n")
		os.Exit(1)
	}
	pidFile := expandHome(cfg.APIServer.PidFile)
	if err := reloadRunningServer(pidFile); err != nil {
		fmt.Fprintf(os.Stderr, "Reload failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Config reload signal sent successfully")
}

func writePidFile(path string) error {
	return os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
}

func expandHome(path string) string {
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func handleConfigCommand() {
	if len(os.Args) < 3 {
		fmt.Println("Usage: axonhub config <preview|validate|get>")
		os.Exit(1)
	}

	switch os.Args[2] {
	case "preview":
		configPreview()
	case "validate":
		configValidate()
	case "get":
		configGet()
	default:
		fmt.Println("Usage: axonhub config <preview|validate|get>")
		os.Exit(1)
	}
}

func configPreview() {
	format := "yml"

	for i := 3; i < len(os.Args); i++ {
		if os.Args[i] == "--format" || os.Args[i] == "-f" {
			if i+1 < len(os.Args) {
				format = os.Args[i+1]
			}
		}
	}

	config, err := conf.Load()
	if err != nil {
		fmt.Printf("Failed to load config: %v\n", err)
		os.Exit(1)
	}

	var output string

	switch format {
	case "json":
		b, err := prettyjson.Marshal(config)
		if err != nil {
			fmt.Printf("Failed to preview config: %v\n", err)
			os.Exit(1)
		}

		output = string(b)
	case "yml", "yaml":
		b, err := yaml.Marshal(config)
		if err != nil {
			fmt.Printf("Failed to preview config: %v\n", err)
			os.Exit(1)
		}

		output, err = highlight.Highlight(bytes.NewBuffer(b))
		if err != nil {
			fmt.Printf("Failed to preview config: %v\n", err)
			os.Exit(1)
		}
	default:
		fmt.Printf("Unsupported format: %s\n", format)
		os.Exit(1)
	}

	fmt.Println(output)
}

func configValidate() {
	config, err := conf.Load()
	if err != nil {
		fmt.Printf("Failed to load config: %v\n", err)
		os.Exit(1)
	}

	errors := validateConfig(config)

	if len(errors) == 0 {
		fmt.Println("Configuration is valid!")
		return
	}

	fmt.Println("Configuration validation failed:")

	for _, err := range errors {
		fmt.Printf("  - %s\n", err)
	}

	os.Exit(1)
}

func validateConfig(config conf.Config) []string {
	var errors []string

	if config.APIServer.Port <= 0 || config.APIServer.Port > 65535 {
		errors = append(errors, "server.port must be between 1 and 65535")
	}

	if config.DB.DSN == "" {
		errors = append(errors, "db.dsn cannot be empty")
	}

	if config.Log.Name == "" {
		errors = append(errors, "log.name cannot be empty")
	}

	if config.APIServer.CORS.Enabled && len(config.APIServer.CORS.AllowedOrigins) == 0 {
		errors = append(errors, "server.cors.allowed_origins cannot be empty when CORS is enabled")
	}

	return errors
}

func configGet() {
	if len(os.Args) < 4 {
		fmt.Println("Usage: axonhub config get <key>")
		fmt.Println("")
		fmt.Println("Available keys:")
		fmt.Println("  server.port    Server port number")
		fmt.Println("  server.name    Server name")
		fmt.Println("  db.dialect     Database dialect")
		fmt.Println("  db.dsn         Database DSN")
		os.Exit(1)
	}

	key := os.Args[3]

	config, err := conf.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load config: %v\n", err)
		os.Exit(1)
	}

	var value any

	switch key {
	case "server.port":
		value = config.APIServer.Port
	case "server.name":
		value = config.APIServer.Name
	case "server.base_path":
		value = config.APIServer.BasePath
	case "server.debug":
		value = config.APIServer.Debug
	case "db.dialect":
		value = config.DB.Dialect
	case "db.dsn":
		value = config.DB.DSN
	default:
		fmt.Fprintf(os.Stderr, "Unknown config key: %s\n", key)
		os.Exit(1)
	}

	fmt.Println(value)
}

func showHelp() {
	fmt.Println("AxonHub AI Gateway")
	fmt.Println("")
	fmt.Println("Usage:")
	fmt.Println("  axonhub                    Start the server (default)")
	fmt.Println("  axonhub reload             Send SIGHUP to reload configuration")
	fmt.Println("  axonhub config preview     Preview configuration")
	fmt.Println("  axonhub config validate    Validate configuration")
	fmt.Println("  axonhub config get <key>   Get a specific config value")
	fmt.Println("  axonhub version            Show version")
	fmt.Println("  axonhub help               Show this help message")
	fmt.Println("")
	fmt.Println("Options:")
	fmt.Println("  -f, --format FORMAT       Output format for config preview (yml, json)")
}

func showVersion() {
	fmt.Println(build.Version)
}
