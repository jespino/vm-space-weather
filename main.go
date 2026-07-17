// spaceweather-exporter polls NOAA SWPC space weather data sources and
// exposes them as OpenTelemetry metrics on a Prometheus /metrics endpoint.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/jespino/vm-space-weather/internal/backfill"
	"github.com/jespino/vm-space-weather/internal/sources"
	"github.com/jespino/vm-space-weather/internal/swpc"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "backfill" {
		if err := backfill.Run(os.Args[2:]); err != nil {
			log.Fatalf("backfill: %v", err)
		}
		return
	}
	serve()
}

func serve() {
	listen := flag.String("listen", ":9464", "address for the metrics HTTP server")
	flag.Parse()

	exporter, err := prometheus.New(
		prometheus.WithoutUnits(),
		prometheus.WithoutScopeInfo(),
		prometheus.WithoutTargetInfo(),
	)
	if err != nil {
		log.Fatalf("creating prometheus exporter: %v", err)
	}
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(exporter))
	meter := provider.Meter("spaceweather-exporter")

	runner := sources.NewRunner(
		sources.NewGOES("goes_xray", swpc.Base+"/json/goes/primary/xrays-6-hour.json",
			"spaceweather_goes_xray_flux_watts_per_m2",
			"GOES X-ray flux by energy band (W/m2)", time.Minute, 2*time.Hour),
		sources.NewGOES("goes_protons", swpc.Base+"/json/goes/primary/integral-protons-6-hour.json",
			"spaceweather_goes_proton_flux_particles_per_cm2_s_sr",
			"GOES integral proton flux by energy threshold (particles/(cm2*s*sr))", time.Minute, 2*time.Hour),
		sources.NewGOES("goes_electrons", swpc.Base+"/json/goes/primary/integral-electrons-6-hour.json",
			"spaceweather_goes_electron_flux_particles_per_cm2_s_sr",
			"GOES integral electron flux by energy threshold (particles/(cm2*s*sr))", time.Minute, 2*time.Hour),
		sources.NewWind(),
		sources.NewMag(),
		sources.NewKIndex(),
		sources.NewRegions(),
		sources.NewAlerts(),
		sources.NewCycle(),
	)
	if err := runner.Register(meter); err != nil {
		log.Fatalf("registering metrics: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := &http.Client{Timeout: 30 * time.Second}
	runner.Start(ctx, client)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	server := &http.Server{Addr: *listen, Handler: mux}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdownCtx)
	}()

	log.Printf("serving metrics on %s/metrics", *listen)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http server: %v", err)
	}
	runner.Wait()
}
