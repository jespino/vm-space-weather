package sources

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// status tracks scrape health for the meta metrics.
type status struct {
	up          float64
	duration    time.Duration
	lastSuccess time.Time
}

// Runner owns a set of sources, polling each on its own interval and
// exposing per-source scrape meta-metrics.
type Runner struct {
	sources  []Source
	statuses map[string]*status

	mu sync.RWMutex
	wg sync.WaitGroup
}

func NewRunner(sources ...Source) *Runner {
	statuses := make(map[string]*status, len(sources))
	for _, s := range sources {
		statuses[s.Name()] = &status{}
	}
	return &Runner{sources: sources, statuses: statuses}
}

// Register creates the meta metrics and each source's own instruments.
func (r *Runner) Register(meter metric.Meter) error {
	if err := r.registerMetaMetrics(meter); err != nil {
		return err
	}
	for _, s := range r.sources {
		if err := s.Register(meter); err != nil {
			return err
		}
	}
	return nil
}

// Start launches one poller goroutine per source. The pollers stop when ctx
// is cancelled; Wait blocks until they have all returned.
func (r *Runner) Start(ctx context.Context, client *http.Client) {
	for _, s := range r.sources {
		r.wg.Add(1)
		go func(s Source) {
			defer r.wg.Done()
			r.poll(ctx, s, client)
		}(s)
	}
}

// Wait blocks until all pollers started by Start have returned.
func (r *Runner) Wait() {
	r.wg.Wait()
}

func (r *Runner) poll(ctx context.Context, s Source, client *http.Client) {
	st := r.statuses[s.Name()]
	poll := func() {
		pollCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		start := time.Now()
		err := s.Poll(pollCtx, client)
		elapsed := time.Since(start)

		r.mu.Lock()
		st.duration = elapsed
		if err != nil {
			st.up = 0
			log.Printf("poll %s: %v", s.Name(), err)
		} else {
			st.up = 1
			st.lastSuccess = time.Now()
		}
		r.mu.Unlock()
	}

	poll()
	ticker := time.NewTicker(s.Interval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			poll()
		}
	}
}

func (r *Runner) registerMetaMetrics(meter metric.Meter) error {
	up, err := meter.Float64ObservableGauge("spaceweather_scrape_up",
		metric.WithDescription("Whether the last poll of the upstream source succeeded (1) or failed (0)"))
	if err != nil {
		return err
	}
	duration, err := meter.Float64ObservableGauge("spaceweather_scrape_duration_seconds",
		metric.WithDescription("Duration of the last poll of the upstream source"))
	if err != nil {
		return err
	}
	lastSuccess, err := meter.Float64ObservableGauge("spaceweather_scrape_last_success_timestamp_seconds",
		metric.WithDescription("Unix timestamp of the last successful poll of the upstream source"))
	if err != nil {
		return err
	}
	dataTime, err := meter.Float64ObservableGauge("spaceweather_data_timestamp_seconds",
		metric.WithDescription("Unix timestamp of the newest observation reported by the upstream source"))
	if err != nil {
		return err
	}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		r.mu.RLock()
		defer r.mu.RUnlock()
		for _, s := range r.sources {
			attrs := metric.WithAttributes(attribute.String("source", s.Name()))
			st := r.statuses[s.Name()]
			o.ObserveFloat64(up, st.up, attrs)
			o.ObserveFloat64(duration, st.duration.Seconds(), attrs)
			if !st.lastSuccess.IsZero() {
				o.ObserveFloat64(lastSuccess, float64(st.lastSuccess.Unix()), attrs)
			}
			if t := s.DataTime(); !t.IsZero() {
				o.ObserveFloat64(dataTime, float64(t.Unix()), attrs)
			}
		}
		return nil
	}, up, duration, lastSuccess, dataTime)
	return err
}
