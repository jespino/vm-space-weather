package sources

import (
	"context"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

// The RTSW feeds report the real-time solar wind measured at L1, with one
// record per minute per satellite (SOLAR1, ACE, ...). The "active" flag marks
// which satellite SWPC forecasters currently consider primary.

// SWPC feeds occasionally lag by tens of minutes; stop exporting only when
// the data is old enough to be meaningless. Lag itself is observable via
// spaceweather_data_timestamp_seconds.
const rtswMaxAge = 2 * time.Hour

type windSample struct {
	record swpc.WindRecord
	t      time.Time
}

type windSource struct {
	mu      sync.RWMutex
	samples map[string]windSample
	newest  time.Time
}

func NewWind() Source { return &windSource{} }

func (s *windSource) Name() string            { return "solar_wind_plasma" }
func (s *windSource) Interval() time.Duration { return time.Minute }

func (s *windSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *windSource) Register(meter metric.Meter) error {
	speed, err := meter.Float64ObservableGauge("spaceweather_solar_wind_speed_km_per_s",
		metric.WithDescription("Real-time solar wind proton speed at L1 (km/s)"))
	if err != nil {
		return err
	}
	density, err := meter.Float64ObservableGauge("spaceweather_solar_wind_density_per_cm3",
		metric.WithDescription("Real-time solar wind proton density at L1 (protons/cm3)"))
	if err != nil {
		return err
	}
	temperature, err := meter.Float64ObservableGauge("spaceweather_solar_wind_temperature_kelvin",
		metric.WithDescription("Real-time solar wind proton temperature at L1 (K)"))
	if err != nil {
		return err
	}
	active, err := meter.Float64ObservableGauge("spaceweather_solar_wind_source_active",
		metric.WithDescription("Whether this satellite is the active SWPC real-time solar wind source (1) or a backup (0)"))
	if err != nil {
		return err
	}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for src, sample := range s.samples {
			if time.Since(sample.t) > rtswMaxAge {
				continue
			}
			attrs := metric.WithAttributes(attribute.String("satellite", src))
			if sample.record.Speed != nil {
				o.ObserveFloat64(speed, *sample.record.Speed, attrs)
			}
			if sample.record.Density != nil {
				o.ObserveFloat64(density, *sample.record.Density, attrs)
			}
			if sample.record.Temperature != nil {
				o.ObserveFloat64(temperature, *sample.record.Temperature, attrs)
			}
			activeVal := 0.0
			if sample.record.Active {
				activeVal = 1.0
			}
			o.ObserveFloat64(active, activeVal, attrs)
		}
		return nil
	}, speed, density, temperature, active)
	return err
}

func (s *windSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.WindRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/rtsw/rtsw_wind_1m.json", &records); err != nil {
		return err
	}

	samples := make(map[string]windSample)
	var newest time.Time
	for _, r := range records {
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		if existing, ok := samples[r.Source]; !ok || t.After(existing.t) {
			samples[r.Source] = windSample{record: r, t: t}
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

type magSample struct {
	record swpc.MagRecord
	t      time.Time
}

type magSource struct {
	mu      sync.RWMutex
	samples map[string]magSample
	newest  time.Time
}

func NewMag() Source { return &magSource{} }

func (s *magSource) Name() string            { return "solar_wind_mag" }
func (s *magSource) Interval() time.Duration { return time.Minute }

func (s *magSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *magSource) Register(meter metric.Meter) error {
	bt, err := meter.Float64ObservableGauge("spaceweather_imf_bt_nanotesla",
		metric.WithDescription("Interplanetary magnetic field total strength at L1 (nT)"))
	if err != nil {
		return err
	}
	component, err := meter.Float64ObservableGauge("spaceweather_imf_gsm_nanotesla",
		metric.WithDescription("Interplanetary magnetic field GSM components at L1 (nT)"))
	if err != nil {
		return err
	}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for src, sample := range s.samples {
			if time.Since(sample.t) > rtswMaxAge {
				continue
			}
			satellite := attribute.String("satellite", src)
			if sample.record.Bt != nil {
				o.ObserveFloat64(bt, *sample.record.Bt, metric.WithAttributes(satellite))
			}
			for axis, value := range map[string]*float64{
				"bx": sample.record.BxGSM,
				"by": sample.record.ByGSM,
				"bz": sample.record.BzGSM,
			} {
				if value != nil {
					o.ObserveFloat64(component, *value, metric.WithAttributes(
						satellite, attribute.String("component", axis)))
				}
			}
		}
		return nil
	}, bt, component)
	return err
}

func (s *magSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.MagRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/rtsw/rtsw_mag_1m.json", &records); err != nil {
		return err
	}

	samples := make(map[string]magSample)
	var newest time.Time
	for _, r := range records {
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		if existing, ok := samples[r.Source]; !ok || t.After(existing.t) {
			samples[r.Source] = magSample{record: r, t: t}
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
