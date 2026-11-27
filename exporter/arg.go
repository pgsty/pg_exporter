package exporter

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/alecthomas/kingpin/v2"
	"github.com/prometheus/exporter-toolkit/web/kingpinflag"
)

var (
	pgURL             = kingpin.Flag("url", "postgres target url").Short('u').String()
	configPath        = kingpin.Flag("config", "path to config dir or file").Short('c').String()
	webConfig         = kingpinflag.AddFlags(kingpin.CommandLine, ":9630")
	constLabels       = kingpin.Flag("label", "constant labels: comma separated list of label=value pair").Short('l').Default("").Envar("PG_EXPORTER_LABEL").String()
	serverTags        = kingpin.Flag("tag", "tags,comma separated list of server tag").Default("").Short('t').Envar("PG_EXPORTER_TAG").String()
	disableCache      = kingpin.Flag("disable-cache", "force not using cache").Default("false").Short('C').Envar("PG_EXPORTER_DISABLE_CACHE").Bool()
	disableIntro      = kingpin.Flag("disable-intro", "disable internal/exporter self metrics (only expose query metrics)").Short('m').Default("false").Envar("PG_EXPORTER_DISABLE_INTRO").Bool()
	autoDiscovery     = kingpin.Flag("auto-discovery", "automatically scrape all database for given server").Short('a').Default("true").Envar("PG_EXPORTER_AUTO_DISCOVERY").Bool()
	excludeDatabase   = kingpin.Flag("exclude-database", "excluded databases when enabling auto-discovery").Short('x').Default("template0,template1,postgres").Envar("PG_EXPORTER_EXCLUDE_DATABASE").String()
	includeDatabase   = kingpin.Flag("include-database", "included databases when enabling auto-discovery").Short('i').Default("").Envar("PG_EXPORTER_INCLUDE_DATABASE").String()
	exporterNamespace = kingpin.Flag("namespace", "prefix of built-in metrics, (pg|pgbouncer) by default").Short('n').Default("").Envar("PG_EXPORTER_NAMESPACE").String()
	failFast          = kingpin.Flag("fail-fast", "fail fast instead of waiting during start-up").Short('f').Envar("PG_EXPORTER_FAIL_FAST").Default("false").Bool()
	connectTimeout    = kingpin.Flag("connect-timeout", "connect timeout in ms, 100 by default").Short('T').Envar("PG_EXPORTER_CONNECT_TIMEOUT").Default("100").Int()

	metricPath  = kingpin.Flag("web.telemetry-path", "URL path under which to expose metrics.").Short('P').Default("/metrics").Envar("PG_EXPORTER_TELEMETRY_PATH").String()
	dryRun      = kingpin.Flag("dry-run", "dry run and print raw configs").Default("false").Short('D').Bool()
	explainOnly = kingpin.Flag("explain", "explain server planned queries").Default("false").Short('E').Bool()

	logLevel  = kingpin.Flag("log.level", "log level: debug|info|warn|error").Default("info").String()
	logFormat = kingpin.Flag("log.format", "log format: logfmt|json").Default("logfmt").String()
)

// ParseArgs parses CLI flags, initializes logging, and resolves target URL and config path.
func ParseArgs() {
	kingpin.Version(fmt.Sprintf("pg_exporter %s (built with %s on %s/%s)\n", Version, runtime.Version(), runtime.GOOS, runtime.GOARCH))
	kingpin.HelpFlag.Short('h')
	_ = kingpin.MustParse(kingpin.CommandLine.Parse(normalizeKingpinBoolEqualsArgs(os.Args[1:], kingpin.CommandLine.Model())))
	Logger = configureLogger(*logLevel, *logFormat)
	logDebugf("init pg_exporter, configPath=%v constLabels=%v disableCache=%v autoDiscovery=%v excludeDatabase=%v includeDatabase=%v connectTimeout=%vms webConfig=%v metricPath=%v",
		*configPath, *constLabels, *disableCache, *autoDiscovery, *excludeDatabase, *includeDatabase, *connectTimeout, *webConfig.WebListenAddresses, *metricPath)
	*pgURL = GetPGURL()
	*configPath = GetConfig()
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
