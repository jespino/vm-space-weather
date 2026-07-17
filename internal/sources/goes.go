package sources

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

// goesSource handles the three GOES primary-satellite feeds (x-ray, integral
// protons, integral electrons), which all share the same record shape.
type goesSource struct {
	sourceName string
	url        string
	metricName string
	desc       string
	pollEvery  time.Duration
	maxAge     time.Duration

	gauge metric.Float64ObservableGauge

	mu      sync.RWMutex
	samples map[goesKey]goesSample
	newest  time.Time
}

type goesKey struct {
	satellite int
	energy    string
}

type goesSample struct {
	flux float64
	t    time.Time
}

func NewGOES(name, url, metricName, desc string, pollEvery, maxAge time.Duration) Source {
	return &goesSource{
		sourceName: name,
		url:        url,
		metricName: metricName,
		desc:       desc,
		pollEvery:  pollEvery,
		maxAge:     maxAge,
	}
}

func (s *goesSource) Name() string            { return s.sourceName }
func (s *goesSource) Interval() time.Duration { return s.pollEvery }

func (s *goesSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *goesSource) Register(meter metric.Meter) error {
	gauge, err := meter.Float64ObservableGauge(s.metricName, metric.WithDescription(s.desc))
	if err != nil {
		return err
	}
	s.gauge = gauge
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for key, sample := range s.samples {
			if time.Since(sample.t) > s.maxAge {
				continue
			}
			o.ObserveFloat64(gauge, sample.flux, metric.WithAttributes(
				attribute.String("satellite", strconv.Itoa(key.satellite)),
				attribute.String("energy", key.energy),
			))
		}
		return nil
	}, gauge)
	return err
}

func (s *goesSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.GOESRecord
	if err := swpc.FetchJSON(ctx, client, s.url, &records); err != nil {
		return err
	}

	samples := make(map[goesKey]goesSample)
	var newest time.Time
	for _, r := range records {
		if r.Flux == nil {
			continue
		}
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		key := goesKey{satellite: r.Satellite, energy: r.Energy}
		if existing, ok := samples[key]; !ok || t.After(existing.t) {
			samples[key] = goesSample{flux: *r.Flux, t: t}
		}
		if t.After(newest) {
			newest = t
		}
	}

	s.mu.Lock()
	s.samples = samples
	s.newest = newest
	s.mu.Unlock()
	return nil
}
