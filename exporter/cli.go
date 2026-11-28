package exporter

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/alecthomas/kingpin/v2"
	"github.com/prometheus/exporter-toolkit/web"
	"github.com/prometheus/exporter-toolkit/web/kingpinflag"
)

// cliConfig holds all parsed command-line flags and resolved startup paths
// without relying on package-level global flag pointers.
type cliConfig struct {
	pgURL             string
	configPath        string
	webConfig         *web.FlagConfig
	constLabels       string
	serverTags        string
	disableCache      bool
	disableIntro      bool
	autoDiscovery     bool
	excludeDatabase   string
	includeDatabase   string
	exporterNamespace string
	failFast          bool
	connectTimeout    int
	metricPath        string
	dryRun            bool
	explainOnly       bool
	logLevel          string
	logFormat         string
}

func (c *cliConfig) exporterOpts() []ExporterOpt {
	return []ExporterOpt{
		WithConfig(c.configPath),
		WithConstLabels(c.constLabels),
		WithCacheDisabled(c.disableCache),
		WithIntroDisabled(c.disableIntro),
		WithFailFast(c.failFast),
		WithNamespace(c.exporterNamespace),
		WithAutoDiscovery(c.autoDiscovery),
		WithExcludeDatabase(c.excludeDatabase),
		WithIncludeDatabase(c.includeDatabase),
		WithTags(c.serverTags),
		WithConnectTimeout(c.connectTimeout),
	}
}

type cliExitSignal int

// newCLIApp builds a fresh kingpin application whose help output matches the
// historical kingpin.CommandLine layout: program name taken from argv[0], no
// description, and --version registered after every other flag.
func newCLIApp(cfg *cliConfig, usageWriter io.Writer) *kingpin.Application {
	app := kingpin.New(filepath.Base(os.Args[0]), "")
	if usageWriter != nil {
		app.UsageWriter(usageWriter)
		app.ErrorWriter(usageWriter)
	}
	app.Terminate(func(code int) {
		panic(cliExitSignal(code))
	})

	app.Flag("url", "postgres target url").Short('u').StringVar(&cfg.pgURL)
	app.Flag("config", "path to config dir or file").Short('c').StringVar(&cfg.configPath)
	cfg.webConfig = kingpinflag.AddFlags(app, ":9630")
	app.Flag("label", "constant labels: comma separated list of label=value pair").Short('l').Default("").Envar("PG_EXPORTER_LABEL").StringVar(&cfg.constLabels)
	app.Flag("tag", "tags,comma separated list of server tag").Default("").Short('t').Envar("PG_EXPORTER_TAG").StringVar(&cfg.serverTags)
	app.Flag("disable-cache", "force not using cache").Default("false").Short('C').Envar("PG_EXPORTER_DISABLE_CACHE").BoolVar(&cfg.disableCache)
	app.Flag("disable-intro", "disable internal/exporter self metrics (only expose query metrics)").Short('m').Default("false").Envar("PG_EXPORTER_DISABLE_INTRO").BoolVar(&cfg.disableIntro)
	app.Flag("auto-discovery", "automatically scrape all database for given server").Short('a').Default("true").Envar("PG_EXPORTER_AUTO_DISCOVERY").BoolVar(&cfg.autoDiscovery)
	app.Flag("exclude-database", "excluded databases when enabling auto-discovery").Short('x').Default("template0,template1,postgres").Envar("PG_EXPORTER_EXCLUDE_DATABASE").StringVar(&cfg.excludeDatabase)
	app.Flag("include-database", "included databases when enabling auto-discovery").Short('i').Default("").Envar("PG_EXPORTER_INCLUDE_DATABASE").StringVar(&cfg.includeDatabase)
	app.Flag("namespace", "prefix of built-in metrics, (pg|pgbouncer) by default").Short('n').Default("").Envar("PG_EXPORTER_NAMESPACE").StringVar(&cfg.exporterNamespace)
	app.Flag("fail-fast", "fail fast instead of waiting during start-up").Short('f').Envar("PG_EXPORTER_FAIL_FAST").Default("false").BoolVar(&cfg.failFast)
	app.Flag("connect-timeout", "connect timeout in ms, 100 by default").Short('T').Envar("PG_EXPORTER_CONNECT_TIMEOUT").Default("100").IntVar(&cfg.connectTimeout)

	app.Flag("web.telemetry-path", "URL path under which to expose metrics.").Short('P').Default("/metrics").Envar("PG_EXPORTER_TELEMETRY_PATH").StringVar(&cfg.metricPath)
	app.Flag("dry-run", "dry run and print raw configs").Default("false").Short('D').BoolVar(&cfg.dryRun)
	app.Flag("explain", "explain server planned queries").Default("false").Short('E').BoolVar(&cfg.explainOnly)

	app.Flag("log.level", "log level: debug|info|warn|error").Default("info").StringVar(&cfg.logLevel)
	app.Flag("log.format", "log format: logfmt|json").Default("logfmt").StringVar(&cfg.logFormat)

	app.Version(versionBanner())
	app.HelpFlag.Short('h')
	return app
}

// parseCLIArgs parses CLI arguments into a fresh cliConfig without global flag state.
// If kingpin handles --help or --version, handled is true and exitCode carries its exit status.
func parseCLIArgs(args []string, usageWriter io.Writer) (cfg *cliConfig, exitCode int, handled bool, err error) {
	cfg = &cliConfig{}
	app := newCLIApp(cfg, usageWriter)

	defer func() {
		if r := recover(); r != nil {
			if code, ok := r.(cliExitSignal); ok {
				cfg = nil
				exitCode = int(code)
				handled = true
				err = nil
				return
			}
			panic(r)
		}
	}()

	normalized := normalizeKingpinBoolEqualsArgs(args, app.Model())
	if _, parseErr := app.Parse(normalized); parseErr != nil {
		if usageWriter != nil {
			app.Errorf("%s, try --help", parseErr.Error())
		}
		return nil, 1, false, parseErr
	}
	return cfg, 0, false, nil
}

// resolve resolves target URL and config path using injected environment and filesystem access.
func (c *cliConfig) resolve(getenv func(string) string, stat func(string) (os.FileInfo, error)) error {
	resolvedURL, err := resolvePGURL(c.pgURL, getenv)
	if err != nil {
		return err
	}
	c.pgURL = resolvedURL
	c.configPath = resolveConfigPath(c.configPath, getenv, stat)
	return nil
}

// normalizeKingpinBoolEqualsArgs rewrites known boolean flags passed as
// `--flag=false` or `-f=false` into kingpin's `--no-flag` syntax.
func normalizeKingpinBoolEqualsArgs(args []string, model *kingpin.ApplicationModel) []string {
	if len(args) == 0 || model == nil || model.FlagGroupModel == nil {
		return args
	}

	boolFlags := make(map[string]struct{})
	shortToLong := make(map[byte]string)
	for _, f := range model.Flags {
		if f == nil || !f.IsBoolFlag() {
			continue
		}
		boolFlags[f.Name] = struct{}{}
		if f.Short != 0 && f.Short <= 0x7f {
			shortToLong[byte(f.Short)] = f.Name
		}
	}
	if len(boolFlags) == 0 {
		return args
	}

	out := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			if name, val, ok := strings.Cut(arg[2:], "="); ok {
				if _, isBool := boolFlags[name]; isBool {
					if b, err := strconv.ParseBool(val); err == nil {
						if b {
							out = append(out, "--"+name)
						} else {
							out = append(out, "--no-"+name)
						}
						continue
					}
				}
			}
		} else if strings.HasPrefix(arg, "-") {
			if name, val, ok := strings.Cut(arg[1:], "="); ok && len(name) == 1 {
				if long, exists := shortToLong[name[0]]; exists {
					if b, err := strconv.ParseBool(val); err == nil {
						if b {
							out = append(out, "-"+name)
						} else {
							out = append(out, "--no-"+long)
						}
						continue
					}
				}
			}
		}
		out = append(out, arg)
	}
	return out
}
