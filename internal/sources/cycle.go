package sources

import (
	"context"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

type cycleSource struct {
	mu     sync.RWMutex
	ssn    *float64
	f107   *float64
	newest time.Time
}

func NewCycle() Source { return &cycleSource{} }

func (s *cycleSource) Name() string            { return "solar_cycle" }
func (s *cycleSource) Interval() time.Duration { return 6 * time.Hour }

func (s *cycleSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *cycleSource) Register(meter metric.Meter) error {
	ssn, err := meter.Float64ObservableGauge("spaceweather_sunspot_number_monthly",
		metric.WithDescription("Observed monthly mean sunspot number (SSN), latest available month"))
	if err != nil {
		return err
	}
	f107, err := meter.Float64ObservableGauge("spaceweather_f107_radio_flux_sfu",
		metric.WithDescription("Observed monthly mean 10.7cm solar radio flux, latest available month (sfu)"))
	if err != nil {
		return err
	}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.ssn != nil {
			o.ObserveFloat64(ssn, *s.ssn)
		}
		if s.f107 != nil {
			o.ObserveFloat64(f107, *s.f107)
		}
		return nil
	}, ssn, f107)
	return err
}

func (s *cycleSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.CycleRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/solar-cycle/observed-solar-cycle-indices.json", &records); err != nil {
		return err
	}

	var ssn, f107 *float64
	var newest time.Time
	for _, r := range records {
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		// Negative values are the feed's "not yet available" sentinel.
		if r.SSN != nil && *r.SSN >= 0 && (newest.IsZero() || t.After(newest)) {
			ssn = r.SSN
			f107 = nil
			if r.F107 != nil && *r.F107 >= 0 {
				f107 = r.F107
			}
			newest = t
		}
	}

	s.mu.Lock()
	s.ssn = ssn
	s.f107 = f107
	s.newest = newest
	s.mu.Unlock()
	return nil
}
