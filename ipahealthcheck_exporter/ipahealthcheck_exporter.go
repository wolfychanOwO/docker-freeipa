package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/promslog"
)

type slogKitAdapter struct {
	slogger *slog.Logger
}

// Log implements the github.com/go-kit/log.Logger interface, translating the
// key/value pairs expected by go-kit/level into slog records so the rest of
// the codebase can continue to use level.Info(logger).Log(...).
func (a *slogKitAdapter) Log(keyvals ...interface{}) error {
	if a.slogger == nil {
		return nil
	}

	// Fallbacks
	lvl := slog.LevelInfo
	msg := ""
	attrs := make([]any, 0, len(keyvals))

	if len(keyvals)%2 != 0 {
		keyvals = append(keyvals, "")
	}

	for i := 0; i < len(keyvals); i += 2 {
		k := keyvals[i]
		v := keyvals[i+1]

		ks, ok := k.(string)
		if !ok {
			// If key isn't string just append and continue
			attrs = append(attrs, k, v)
			continue
		}

		switch ks {
		case "level":
			if vs, ok := v.(string); ok {
				switch strings.ToLower(vs) {
				case "debug":
					lvl = slog.LevelDebug
				case "info":
					lvl = slog.LevelInfo
				case "warn":
					lvl = slog.LevelWarn
				case "error":
					lvl = slog.LevelError
				}
			}
		case "msg":
			msg = fmt.Sprint(v)
		default:
			attrs = append(attrs, ks, v)
		}
	}

	switch lvl {
	case slog.LevelDebug:
		a.slogger.Debug(msg, attrs...)
	case slog.LevelInfo:
		a.slogger.Info(msg, attrs...)
	case slog.LevelWarn:
		a.slogger.Warn(msg, attrs...)
	case slog.LevelError:
		a.slogger.Error(msg, attrs...)
	default:
		a.slogger.Log(context.Background(), lvl, msg, attrs...)
	}
	return nil
}

var (
	logConfig             = &promslog.Config{}
	baseLogger            = promslog.New(logConfig)
	logger     log.Logger = &slogKitAdapter{slogger: baseLogger}
	version               = "development" // overridze by goreleaser
	commit                = "none"        // override by goreleaser
	date                  = "none"        // override by goreleaser

	metricsPath           string
	ipahealthcheckPath    string
	ipahealthcheckLogPath string
	address               string
	port                  int
	sudo                  bool
	verbose               bool

	ipahealthcheckServiceStateDesc = prometheus.NewDesc(
		"ipa_service_state",
		"State of the services monitored by IPA healthcheck (1: running, 0: not running)",
		[]string{"service", "result"}, nil,
	)

	ipahealthcheckDogtagCheckDesc = prometheus.NewDesc(
		"ipa_dogtag_connectivity_check",
		"Check to verify dogtag basic connectivity. (1: success, 0: error)",
		[]string{"ipahealthcheck", "result"}, nil,
	)

	ipahealthcheckReplicationCheckDesc = prometheus.NewDesc(
		"ipa_replication_check",
		"Replication checks (1: success, 0: error)",
		[]string{"ipahealthcheck", "result"}, nil,
	)

	ipahealthcheckReplicationDesc = prometheus.NewDesc(
		"ipa_replication",
		"Replication heatlh (1: success, 0: error)",
		[]string{"ipahealthcheck", "result", "message"}, nil,
	)

	ipahealthcheckCertExpirationDesc = prometheus.NewDesc(
		"ipa_cert_expiration",
		"Expiration date of the certificates in warning or error state (unix timestamp)",
		[]string{"ipahealthcheck", "certificate_request_id", "result"}, nil,
	)

	scrapedChecks = map[string]scrapedCheck{
		"ReplicationConflictCheck": {
			scrape:      true,
			metricsDesc: ipahealthcheckReplicationCheckDesc,
		},
		"ReplicationChangelogCheck": {
			scrape:      true,
			metricsDesc: ipahealthcheckReplicationCheckDesc,
		},
		"DogtagCertsConnectivityCheck": {
			scrape:      true,
			metricsDesc: ipahealthcheckDogtagCheckDesc,
		},
	}
)

type ipaCheck struct {
	Source string
	Check  string
	Result string
	Kw     map[string]interface{}
}

type scrapedCheck struct {
	scrape      bool
	metricsDesc *prometheus.Desc
}

type ipahealthcheckCollector struct {
	exporterWorkdir       string
	ipahealthcheckPath    string
	ipahealthcheckLogPath string
}

func init() {
	flag.StringVar(&metricsPath, "metrics-path", "/metrics", "Path under which to expose the metrics.")
	flag.StringVar(&ipahealthcheckPath, "ipahealthcheck-path", "/usr/bin/ipa-healthcheck", "Path to the ipa-healthcheck binary.")
	flag.StringVar(&ipahealthcheckLogPath, "ipahealthcheck-log-path", "/var/log/ipa/healthcheck/healthcheck.log", "Path to the ipa-healthcheck log file.")
	flag.StringVar(&address, "address", "0.0.0.0", "Address on which to expose metrics.")
	flag.IntVar(&port, "port", 9888, "Port on which to expose metrics.")
	flag.BoolVar(&sudo, "sudo", false, "Use privilege escalation to run the health checks")
	flag.BoolVar(&verbose, "v", false, "Verbose mode (print more logs)")
}

func (ic ipahealthcheckCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- ipahealthcheckServiceStateDesc
	ch <- ipahealthcheckDogtagCheckDesc
	ch <- ipahealthcheckReplicationCheckDesc
	ch <- ipahealthcheckReplicationDesc
	ch <- ipahealthcheckCertExpirationDesc
}

func (ic ipahealthcheckCollector) Collect(ch chan<- prometheus.Metric) {
	level.Info(logger).Log("msg", fmt.Sprintf("Scraping metrics from %v", ic.ipahealthcheckPath))

	var checks []ipaCheck

	tmpFile, err := os.CreateTemp(ic.exporterWorkdir, "ipa-healthcheck.out")
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("Cannot create tempfile: %v", err))
	}
	defer os.Remove(tmpFile.Name())

	healthCheckCmd := []string{ic.ipahealthcheckPath, "--source", "ipahealthcheck.meta.services", "--output-file", tmpFile.Name()}
	if sudo {
		healthCheckCmd = append([]string{"sudo"}, healthCheckCmd...)
	}
	cmd := exec.Command(healthCheckCmd[0], healthCheckCmd[1:]...)
	cmd.Stderr = os.Stderr

	if verbose {
		level.Info(logger).Log("msg", fmt.Sprintf("Running command: %v", healthCheckCmd))
	}

	err = cmd.Run()
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("ipa-healthcheck tool returned errors: %v", err))
	}

	jsonChecksOutput, err := os.ReadFile(tmpFile.Name())
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("Cannot read file from ipa-healthcheck tool: %v", err))
		os.Exit(1)
	}

	err = json.Unmarshal(jsonChecksOutput, &checks)
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("Cannot unmarshal json from ipa-healthcheck output: %v", err))
		os.Exit(1)
	}

	for _, check := range checks {

		if verbose {
			level.Info(logger).Log("msg", fmt.Sprintf("Found check from cmd: %v = %v\n", check.Check, check.Result))
		}

		if check.Result == "SUCCESS" {
			ch <- prometheus.MustNewConstMetric(ipahealthcheckServiceStateDesc, prometheus.GaugeValue, 1.0, check.Check, strings.ToLower(check.Result))
		} else {
			ch <- prometheus.MustNewConstMetric(ipahealthcheckServiceStateDesc, prometheus.GaugeValue, 0.0, check.Check, strings.ToLower(check.Result))
		}
	}
	level.Info(logger).Log("msg", fmt.Sprintf("Scraping metrics from %v", ic.ipahealthcheckLogPath))

	jsonChecksOutput, err = os.ReadFile(ic.ipahealthcheckLogPath)
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("Cannot read ipa-healthcheck log file: %v", err))
	}

	err = json.Unmarshal(jsonChecksOutput, &checks)
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("Cannot unmarshal json from ipa-healthcheck log file: %v", err))
	}

	for _, check := range checks {

		if scrapedChecks[check.Check].scrape {

			if verbose {
				level.Info(logger).Log("msg", fmt.Sprintf("scraped check -> add metric: %v", check.Check))
			}

			if check.Result == "SUCCESS" {
				ch <- prometheus.MustNewConstMetric(scrapedChecks[check.Check].metricsDesc, prometheus.GaugeValue, 1.0, check.Check, strings.ToLower(check.Result))
			} else {
				ch <- prometheus.MustNewConstMetric(scrapedChecks[check.Check].metricsDesc, prometheus.GaugeValue, 0.0, check.Check, strings.ToLower(check.Result))
			}
		}

		if check.Check == "ReplicationCheck" {
			message := "nil"

			if verbose {
				level.Info(logger).Log("msg", fmt.Sprintf("custom check -> add metric: %v", check.Check))
			}

			if check.Kw["msg"] != nil {
				if verbose {
					level.Info(logger).Log("msg", fmt.Sprintf("msg detected in check -> add to the metric as label: %v", check.Kw["msg"]))
				}
				message = check.Kw["msg"].(string)
			}

			if check.Result == "SUCCESS" {
				ch <- prometheus.MustNewConstMetric(ipahealthcheckReplicationDesc, prometheus.GaugeValue, 1.0, check.Check, strings.ToLower(check.Result), message)
			} else {
				ch <- prometheus.MustNewConstMetric(ipahealthcheckReplicationDesc, prometheus.GaugeValue, 0.0, check.Check, strings.ToLower(check.Result), message)
			}
		}

		if check.Source == "ipahealthcheck.ipa.certs" && check.Check == "IPACertmongerExpirationCheck" {

			if check.Result == "WARNING" || check.Result == "ERROR" {

				if verbose {
					level.Info(logger).Log("msg", fmt.Sprintf("custom check -> add metric: %v", check.Check))
				}

				timestamp, err := time.Parse("20060102150405Z", check.Kw["expiration_date"].(string))

				if err != nil {
					level.Error(logger).Log("err", fmt.Sprintf("A problem occured while getting the certificate expiration (request id: %v) : %v", check.Kw["key"].(string), err))
				} else {
					ch <- prometheus.MustNewConstMetric(ipahealthcheckCertExpirationDesc, prometheus.GaugeValue, float64(timestamp.Unix()), check.Check, check.Kw["key"].(string), strings.ToLower(check.Result))
				}
			}
		}
	}
}

func main() {

	flag.Parse()

	workDir, err := os.MkdirTemp("/dev/shm", "ipa-healthcheck")
	if err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("Cannot create: %v", err))
	}
	if verbose {
		level.Info(logger).Log("msg", fmt.Sprintf("Created temporary working directory: %v", workDir))
	}

	go func() {
		intChan := make(chan os.Signal, 1)
		termChan := make(chan os.Signal, 1)

		signal.Notify(intChan, syscall.SIGINT)
		signal.Notify(termChan, syscall.SIGTERM)

		select {
		case <-intChan:
			level.Info(logger).Log("msg", "Received SIGINT, exiting")
			os.RemoveAll(workDir)
			os.Exit(0)
		case <-termChan:
			level.Info(logger).Log("msg", "Received SIGTERM, exiting")
			os.RemoveAll(workDir)
			os.Exit(0)
		}
	}()

	collector := ipahealthcheckCollector{
		exporterWorkdir:       workDir,
		ipahealthcheckPath:    ipahealthcheckPath,
		ipahealthcheckLogPath: ipahealthcheckLogPath,
	}

	registry := prometheus.NewPedanticRegistry()

	registry.MustRegister(
		collector,
		prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}),
		prometheus.NewGoCollector(),
	)

	http.Handle(metricsPath, promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, err := w.Write([]byte(`<html>
	            <head><title>IPA Healthcheck Exporter</title></head>
	            <body>
	            <h1>IPA Healthcheck Exporter</h1>
	            <p><a href='` + metricsPath + `'>Metrics</a></p>
	            </body>
	            </html>`))
		if err != nil {
			level.Error(logger).Log("err", fmt.Sprintf("An error occured while writing http response: %v", err))
		}
	})

	if date == "none" {
		date = time.Now().String()
	}
	level.Info(logger).Log("msg", fmt.Sprintf("Running exporter version %s, commit %s, built at %s", version, commit, date))
	level.Info(logger).Log("msg", fmt.Sprintf("ipa-healthcheck exporter listening on http://%v:%d\n", address, port))

	if err := http.ListenAndServe(fmt.Sprintf("%v:%d", address, port), nil); err != nil {
		level.Error(logger).Log("err", fmt.Sprintf("An error occured: %v", err))
	}
}
