package sources

import (
	"context"
	"net/http"
	"regexp"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

var messageCodeRe = regexp.MustCompile(`Space Weather Message Code: ([A-Z0-9]+)`)

type alertsSource struct {
	mu         sync.RWMutex
	lastIssued map[string]time.Time // by message code
	recent     map[string]float64   // issued in last 24h, by message code
	newest     time.Time
}

func NewAlerts() Source { return &alertsSource{} }

func (s *alertsSource) Name() string            { return "alerts" }
func (s *alertsSource) Interval() time.Duration { return 5 * time.Minute }

func (s *alertsSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *alertsSource) Register(meter metric.Meter) error {
	lastIssued, err := meter.Float64ObservableGauge("spaceweather_alert_last_issued_timestamp_seconds",
		metric.WithDescription("Unix timestamp of the most recent SWPC alert/watch/warning with this message code"))
	if err != nil {
		return err
	}
	recent, err := meter.Float64ObservableGauge("spaceweather_alerts_issued_24h",
		metric.WithDescription("SWPC alerts/watches/warnings with this message code issued in the last 24 hours"))
	if err != nil {
		return err
	}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for code, t := range s.lastIssued {
			o.ObserveFloat64(lastIssued, float64(t.Unix()),
				metric.WithAttributes(attribute.String("code", code)))
		}
		for code, count := range s.recent {
			o.ObserveFloat64(recent, count,
				metric.WithAttributes(attribute.String("code", code)))
		}
		return nil
	}, lastIssued, recent)
	return err
}

func (s *alertsSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.AlertRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/products/alerts.json", &records); err != nil {
		return err
	}

	lastIssued := make(map[string]time.Time)
	recent := make(map[string]float64)
	var newest time.Time
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	for _, r := range records {
		m := messageCodeRe.FindStringSubmatch(r.Message)
		if m == nil {
			continue
		}
		code := m[1]
		t, err := swpc.ParseTime(r.IssueDatetime)
		if err != nil {
			continue
		}
		if t.After(lastIssued[code]) {
			lastIssued[code] = t
		}
		if t.After(cutoff) {
			recent[code]++
		}
		if t.After(newest) {
			newest = t
		}
	}

	s.mu.Lock()
	s.lastIssued = lastIssued
	s.recent = recent
	s.newest = newest
	s.mu.Unlock()
	return nil
}
