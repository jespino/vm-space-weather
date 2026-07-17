package sources

import (
	"context"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

type kIndexSource struct {
	mu     sync.RWMutex
	kp     float64
	hasKp  bool
	newest time.Time
}

func NewKIndex() Source { return &kIndexSource{} }

func (s *kIndexSource) Name() string            { return "planetary_k_index" }
func (s *kIndexSource) Interval() time.Duration { return time.Minute }

func (s *kIndexSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *kIndexSource) Register(meter metric.Meter) error {
	gauge, err := meter.Float64ObservableGauge("spaceweather_planetary_k_index_estimated",
		metric.WithDescription("Estimated planetary K-index (1-minute cadence)"))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.hasKp && time.Since(s.newest) <= 2*time.Hour {
			o.ObserveFloat64(gauge, s.kp)
		}
		return nil
	}, gauge)
	return err
}

func (s *kIndexSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.KpRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/planetary_k_index_1m.json", &records); err != nil {
		return err
	}

	var kp float64
	var hasKp bool
	var newest time.Time
	for _, r := range records {
		if r.EstimatedKp == nil {
			continue
		}
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		if t.After(newest) {
			newest = t
			kp = *r.EstimatedKp
			hasKp = true
		}
	}

	s.mu.Lock()
	s.kp = kp
	s.hasKp = hasKp
	s.newest = newest
	s.mu.Unlock()
	return nil
}
