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

type regionsSource struct {
	mu      sync.RWMutex
	regions []swpc.RegionRecord
	newest  time.Time
}

func NewRegions() Source { return &regionsSource{} }

func (s *regionsSource) Name() string            { return "solar_regions" }
func (s *regionsSource) Interval() time.Duration { return 30 * time.Minute }

func (s *regionsSource) DataTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.newest
}

func (s *regionsSource) Register(meter metric.Meter) error {
	area, err := meter.Float64ObservableGauge("spaceweather_solar_region_area_millionths",
		metric.WithDescription("Sunspot region area (millionths of solar hemisphere)"))
	if err != nil {
		return err
	}
	spots, err := meter.Float64ObservableGauge("spaceweather_solar_region_spots",
		metric.WithDescription("Number of sunspots in the region"))
	if err != nil {
		return err
	}
	flareProb, err := meter.Float64ObservableGauge("spaceweather_solar_region_flare_probability_percent",
		metric.WithDescription("Forecast probability of a flare of the given class from this region (percent)"))
	if err != nil {
		return err
	}
	xrayEvents, err := meter.Float64ObservableGauge("spaceweather_solar_region_xray_events",
		metric.WithDescription("X-ray flare events of the given class observed from this region today"))
	if err != nil {
		return err
	}
	totalRegions, err := meter.Float64ObservableGauge("spaceweather_solar_regions_total",
		metric.WithDescription("Number of numbered solar regions on the visible disk"))
	if err != nil {
		return err
	}
	totalSpots, err := meter.Float64ObservableGauge("spaceweather_sunspots_total",
		metric.WithDescription("Total sunspot count across all numbered regions"))
	if err != nil {
		return err
	}

	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if time.Since(s.newest) > 48*time.Hour {
			return nil
		}
		var spotSum float64
		for _, r := range s.regions {
			region := strconv.Itoa(r.Region)
			fullAttrs := metric.WithAttributes(
				attribute.String("region", region),
				attribute.String("location", r.Location),
				attribute.String("spot_class", r.SpotClass),
				attribute.String("mag_class", r.MagClass),
			)
			if r.Area != nil {
				o.ObserveFloat64(area, *r.Area, fullAttrs)
			}
			if r.NumberSpots != nil {
				o.ObserveFloat64(spots, *r.NumberSpots, fullAttrs)
				spotSum += *r.NumberSpots
			}
			for class, value := range map[string]*float64{
				"C": r.CFlareProbability, "M": r.MFlareProbability,
				"X": r.XFlareProbability, "proton": r.ProtonProbability,
			} {
				if value != nil {
					o.ObserveFloat64(flareProb, *value, metric.WithAttributes(
						attribute.String("region", region), attribute.String("class", class)))
				}
			}
			for class, value := range map[string]*float64{
				"C": r.CXrayEvents, "M": r.MXrayEvents, "X": r.XXrayEvents,
			} {
				if value != nil {
					o.ObserveFloat64(xrayEvents, *value, metric.WithAttributes(
						attribute.String("region", region), attribute.String("class", class)))
				}
			}
		}
		o.ObserveFloat64(totalRegions, float64(len(s.regions)))
		o.ObserveFloat64(totalSpots, spotSum)
		return nil
	}, area, spots, flareProb, xrayEvents, totalRegions, totalSpots)
	return err
}

func (s *regionsSource) Poll(ctx context.Context, client *http.Client) error {
	var records []swpc.RegionRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/solar_regions.json", &records); err != nil {
		return err
	}

	// The feed carries a rolling history; keep only the most recent
	// observation day.
	var newest time.Time
	dates := make(map[string]time.Time)
	for _, r := range records {
		t, err := swpc.ParseTime(r.ObservedDate)
		if err != nil {
			continue
		}
		dates[r.ObservedDate] = t
		if t.After(newest) {
			newest = t
		}
	}
	regions := make([]swpc.RegionRecord, 0, 16)
	for _, r := range records {
		if t, ok := dates[r.ObservedDate]; ok && t.Equal(newest) {
			regions = append(regions, r)
		}
	}

	s.mu.Lock()
	s.regions = regions
	s.newest = newest
	s.mu.Unlock()
	return nil
}
