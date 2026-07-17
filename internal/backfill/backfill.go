// Package backfill fetches the historical data each SWPC source offers and
// imports every record into VictoriaMetrics via /api/v1/import/prometheus,
// using the same metric names and labels as the live exporter.
package backfill

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

// Run executes the backfill command with the given command-line arguments.
//
// The default sources import what the live SWPC feeds offer: GOES 7-day
// files (~7 days), RTSW 1-minute files (~24h), planetary K-index (7 days at
// 3h cadence plus ~6h at 1m), solar regions (~30 days), solar cycle indices
// (monthly since 1749). The *_history sources go much deeper by pulling
// from GFZ Potsdam, NASA OMNI, and the NOAA NCEI/SWPC archives — decades
// for most sources — bounded by -from/-to (and by VictoriaMetrics' minimum
// timestamp of 1970-01-01).
func Run(args []string) error {
	fs := flag.NewFlagSet("backfill", flag.ExitOnError)
	vmURL := fs.String("vm", "http://localhost:8428", "VictoriaMetrics base URL")
	sourceList := fs.String("sources", "all", "comma-separated sources to backfill: goes_xray, goes_protons, goes_electrons, solar_wind, planetary_k_index, solar_regions, solar_cycle; deep-history sources (not part of \"all\", select explicitly or as \"history\"): kp_history, solar_wind_history, solar_regions_history, goes_xray_history, goes_particles_history, alerts_history")
	fromFlag := fs.String("from", "1970-01-01", "start date (YYYY-MM-DD) for deep-history sources")
	toFlag := fs.String("to", "", "end date (YYYY-MM-DD) for deep-history sources (default: now)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	from, err := time.ParseInLocation("2006-01-02", *fromFlag, time.UTC)
	if err != nil {
		return fmt.Errorf("invalid -from: %w", err)
	}
	if from.Before(vmMinTime) {
		log.Printf("backfill: -from clamped to 1970-01-01 (VictoriaMetrics' minimum timestamp)")
		from = vmMinTime
	}
	to := time.Now().UTC()
	if *toFlag != "" {
		day, err := time.ParseInLocation("2006-01-02", *toFlag, time.UTC)
		if err != nil {
			return fmt.Errorf("invalid -to: %w", err)
		}
		to = day.AddDate(0, 0, 1).Add(-time.Second)
	}

	historySources := []string{"kp_history", "solar_wind_history", "solar_regions_history", "goes_xray_history", "goes_particles_history", "alerts_history"}
	wanted := func(name string) bool {
		isHistory := strings.HasSuffix(name, "_history")
		for _, s := range strings.Split(*sourceList, ",") {
			switch strings.TrimSpace(s) {
			case name:
				return true
			case "all":
				if !isHistory {
					return true
				}
			case "history":
				if isHistory {
					return true
				}
			}
		}
		return false
	}
	anyHistory := false
	for _, name := range historySources {
		if wanted(name) {
			anyHistory = true
		}
	}

	// The quick sources finish in seconds; a deep-history run downloads
	// decades of archive files and needs room.
	timeout := 15 * time.Minute
	if anyHistory {
		timeout = 24 * time.Hour
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client := &http.Client{Timeout: 60 * time.Second}
	// Archive files run to tens of MB; give their downloads a larger budget
	// than the small live-feed JSON fetches.
	historyClient := &http.Client{Timeout: 10 * time.Minute}
	imp := &vmImporter{url: strings.TrimRight(*vmURL, "/"), client: client, ctx: ctx}

	type job struct {
		name string
		run  func() error
	}
	jobs := []job{
		{"goes_xray", func() error {
			return backfillGOES(ctx, client, imp, swpc.Base+"/json/goes/primary/xrays-7-day.json",
				"spaceweather_goes_xray_flux_watts_per_m2")
		}},
		{"goes_protons", func() error {
			return backfillGOES(ctx, client, imp, swpc.Base+"/json/goes/primary/integral-protons-7-day.json",
				"spaceweather_goes_proton_flux_particles_per_cm2_s_sr")
		}},
		{"goes_electrons", func() error {
			return backfillGOES(ctx, client, imp, swpc.Base+"/json/goes/primary/integral-electrons-7-day.json",
				"spaceweather_goes_electron_flux_particles_per_cm2_s_sr")
		}},
		{"solar_wind", func() error { return backfillSolarWind(ctx, client, imp) }},
		{"planetary_k_index", func() error { return backfillKIndex(ctx, client, imp) }},
		{"solar_regions", func() error { return backfillRegions(ctx, client, imp) }},
		{"solar_cycle", func() error { return backfillCycle(ctx, client, imp) }},
		{"kp_history", func() error { return backfillKpHistory(ctx, historyClient, imp, from, to) }},
		{"solar_wind_history", func() error { return backfillOMNI(ctx, historyClient, imp, from, to) }},
		{"solar_regions_history", func() error { return backfillSRS(ctx, historyClient, imp, from, to) }},
		{"goes_xray_history", func() error { return backfillGOESXrayHistory(ctx, historyClient, imp, from, to) }},
		{"goes_particles_history", func() error { return backfillGOESParticlesHistory(ctx, historyClient, imp, from, to) }},
		{"alerts_history", func() error { return backfillAlertsHistory(ctx, imp, from, to) }},
	}

	var failed []string
	for _, j := range jobs {
		if !wanted(j.name) {
			continue
		}
		before := imp.total
		// Transient truncated downloads from SWPC happen; retry each source
		// a few times. Re-importing the same samples is idempotent. History
		// sources retry per file instead — restarting a whole multi-hour
		// job on one bad download would be wasteful.
		attempts := 3
		if strings.HasSuffix(j.name, "_history") {
			attempts = 1
		}
		var err error
		for attempt := 1; attempt <= attempts; attempt++ {
			if err = j.run(); err == nil {
				break
			}
			log.Printf("backfill %s (attempt %d/%d): %v", j.name, attempt, attempts, err)
			time.Sleep(3 * time.Second)
		}
		if err != nil {
			failed = append(failed, j.name)
			continue
		}
		log.Printf("backfill %s: %d samples", j.name, imp.total-before)
	}
	if err := imp.flush(); err != nil {
		return fmt.Errorf("final flush: %w", err)
	}

	// Ask VM to flush its in-memory parts so the data is queryable right away.
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, imp.url+"/internal/force_flush", nil); err == nil {
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}

	if imp.skipped > 0 {
		log.Printf("backfill: skipped %d pre-1970 samples (below VictoriaMetrics' minimum timestamp)", imp.skipped)
	}
	log.Printf("backfill done: %d samples imported into %s", imp.total, imp.url)
	if len(failed) > 0 {
		return fmt.Errorf("some sources failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

func backfillGOES(ctx context.Context, client *http.Client, imp *vmImporter, url, metric string) error {
	var records []swpc.GOESRecord
	if err := swpc.FetchJSON(ctx, client, url, &records); err != nil {
		return err
	}
	for _, r := range records {
		if r.Flux == nil {
			continue
		}
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		labels := [][2]string{{"satellite", strconv.Itoa(r.Satellite)}, {"energy", r.Energy}}
		if err := imp.add(metric, labels, *r.Flux, t); err != nil {
			return err
		}
	}
	return nil
}

func backfillSolarWind(ctx context.Context, client *http.Client, imp *vmImporter) error {
	var wind []swpc.WindRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/rtsw/rtsw_wind_1m.json", &wind); err != nil {
		return err
	}
	for _, r := range wind {
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		labels := [][2]string{{"satellite", r.Source}}
		for metric, value := range map[string]*float64{
			"spaceweather_solar_wind_speed_km_per_s":     r.Speed,
			"spaceweather_solar_wind_density_per_cm3":    r.Density,
			"spaceweather_solar_wind_temperature_kelvin": r.Temperature,
		} {
			if value == nil {
				continue
			}
			if err := imp.add(metric, labels, *value, t); err != nil {
				return err
			}
		}
		active := 0.0
		if r.Active {
			active = 1.0
		}
		if err := imp.add("spaceweather_solar_wind_source_active", labels, active, t); err != nil {
			return err
		}
	}

	var mag []swpc.MagRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/rtsw/rtsw_mag_1m.json", &mag); err != nil {
		return err
	}
	for _, r := range mag {
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		satellite := [2]string{"satellite", r.Source}
		if r.Bt != nil {
			if err := imp.add("spaceweather_imf_bt_nanotesla", [][2]string{satellite}, *r.Bt, t); err != nil {
				return err
			}
		}
		for component, value := range map[string]*float64{"bx": r.BxGSM, "by": r.ByGSM, "bz": r.BzGSM} {
			if value == nil {
				continue
			}
			labels := [][2]string{satellite, {"component", component}}
			if err := imp.add("spaceweather_imf_gsm_nanotesla", labels, *value, t); err != nil {
				return err
			}
		}
	}
	return nil
}

func backfillKIndex(ctx context.Context, client *http.Client, imp *vmImporter) error {
	// 3-hourly official Kp covers ~7 days; the 1-minute estimate covers the
	// last few hours. Import the coarse series first so the finer one wins
	// wherever both have a sample at the same timestamp.
	var coarse []swpc.Kp3hRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/products/noaa-planetary-k-index.json", &coarse); err != nil {
		return err
	}
	for _, r := range coarse {
		if r.Kp == nil {
			continue
		}
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		if err := imp.add("spaceweather_planetary_k_index_estimated", nil, *r.Kp, t); err != nil {
			return err
		}
	}

	var fine []swpc.KpRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/planetary_k_index_1m.json", &fine); err != nil {
		return err
	}
	for _, r := range fine {
		if r.EstimatedKp == nil {
			continue
		}
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		if err := imp.add("spaceweather_planetary_k_index_estimated", nil, *r.EstimatedKp, t); err != nil {
			return err
		}
	}
	return nil
}

func backfillRegions(ctx context.Context, client *http.Client, imp *vmImporter) error {
	var records []swpc.RegionRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/solar_regions.json", &records); err != nil {
		return err
	}
	type totals struct {
		regions float64
		spots   float64
	}
	perDay := make(map[time.Time]*totals)
	for _, r := range records {
		t, err := swpc.ParseTime(r.ObservedDate)
		if err != nil {
			continue
		}
		day := perDay[t]
		if day == nil {
			day = &totals{}
			perDay[t] = day
		}
		day.regions++

		region := strconv.Itoa(r.Region)
		fullLabels := [][2]string{
			{"region", region}, {"location", r.Location},
			{"spot_class", r.SpotClass}, {"mag_class", r.MagClass},
		}
		if r.Area != nil {
			if err := imp.add("spaceweather_solar_region_area_millionths", fullLabels, *r.Area, t); err != nil {
				return err
			}
		}
		if r.NumberSpots != nil {
			day.spots += *r.NumberSpots
			if err := imp.add("spaceweather_solar_region_spots", fullLabels, *r.NumberSpots, t); err != nil {
				return err
			}
		}
		for class, value := range map[string]*float64{
			"C": r.CFlareProbability, "M": r.MFlareProbability,
			"X": r.XFlareProbability, "proton": r.ProtonProbability,
		} {
			if value == nil {
				continue
			}
			labels := [][2]string{{"region", region}, {"class", class}}
			if err := imp.add("spaceweather_solar_region_flare_probability_percent", labels, *value, t); err != nil {
				return err
			}
		}
		for class, value := range map[string]*float64{
			"C": r.CXrayEvents, "M": r.MXrayEvents, "X": r.XXrayEvents,
		} {
			if value == nil {
				continue
			}
			labels := [][2]string{{"region", region}, {"class", class}}
			if err := imp.add("spaceweather_solar_region_xray_events", labels, *value, t); err != nil {
				return err
			}
		}
	}
	for t, day := range perDay {
		if err := imp.add("spaceweather_solar_regions_total", nil, day.regions, t); err != nil {
			return err
		}
		if err := imp.add("spaceweather_sunspots_total", nil, day.spots, t); err != nil {
			return err
		}
	}
	return nil
}

func backfillCycle(ctx context.Context, client *http.Client, imp *vmImporter) error {
	var records []swpc.CycleRecord
	if err := swpc.FetchJSON(ctx, client, swpc.Base+"/json/solar-cycle/observed-solar-cycle-indices.json", &records); err != nil {
		return err
	}
	for _, r := range records {
		t, err := swpc.ParseTime(r.TimeTag)
		if err != nil {
			continue
		}
		if r.SSN != nil && *r.SSN >= 0 {
			if err := imp.add("spaceweather_sunspot_number_monthly", nil, *r.SSN, t); err != nil {
				return err
			}
		}
		if r.F107 != nil && *r.F107 >= 0 {
			if err := imp.add("spaceweather_f107_radio_flux_sfu", nil, *r.F107, t); err != nil {
				return err
			}
		}
	}
	return nil
}
