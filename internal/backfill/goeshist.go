package backfill

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/batchatco/go-native-netcdf/netcdf"
	"github.com/batchatco/go-native-netcdf/netcdf/api"

	"github.com/jespino/vm-space-weather/internal/swpc"
)

// NCEI archives science-quality GOES X-ray flux as yearly netCDF files with
// the same two energy bands as the live SWPC feed: the legacy satellites
// (GOES 8-15) cover 1995-2020 and the GOES-R series (16-19) covers 2017 to
// yesterday. Particle data is different: only the EPEAD era (GOES 13-15,
// 2010-2020) archives the SWPC-style *integral* proton/electron flux; the
// GOES-R archives hold raw differential channels and per-telescope L2 data
// that SWPC's operational products cannot be reproduced from, so 2020-onward
// particle history (minus the live feed's 7-day window) stays a gap.
const (
	goesLegacyXrayBase = "https://www.ncei.noaa.gov/data/goes-space-environment-monitor/access/science/xrs/"
	goesRXrayBase      = "https://data.ngdc.noaa.gov/platforms/solar-space-observing-satellites/goes/"
	goesAvgBase        = "https://www.ncei.noaa.gov/data/goes-space-environment-monitor/access/avg/"
)

var (
	goesXrayEarliest      = time.Date(1995, 1, 1, 0, 0, 0, 0, time.UTC)
	goesParticlesEarliest = time.Date(2010, 4, 1, 0, 0, 0, 0, time.UTC)
	goesParticlesLatest   = time.Date(2020, 3, 31, 23, 59, 59, 0, time.UTC)
)

// ncTimeEpoch parses the reference time out of a netCDF time variable's
// units attribute (e.g. "seconds since 2000-01-01 12:00:00 UTC"). The
// reference differs between file processing versions, so it must be read
// per file, never assumed.
func ncTimeEpoch(nc api.Group) (time.Time, error) {
	vr, err := nc.GetVarGetter("time")
	if err != nil {
		return time.Time{}, fmt.Errorf("variable time: %w", err)
	}
	units, ok := vr.Attributes().Get("units")
	if !ok {
		return time.Time{}, fmt.Errorf("time variable has no units attribute")
	}
	s, ok := units.(string)
	if !ok {
		return time.Time{}, fmt.Errorf("time units attribute is %T, not string", units)
	}
	ref, ok := strings.CutPrefix(s, "seconds since ")
	if !ok {
		return time.Time{}, fmt.Errorf("unexpected time units %q", s)
	}
	epoch, err := time.Parse("2006-01-02 15:04:05 UTC", ref)
	if err != nil {
		return time.Time{}, fmt.Errorf("unexpected time units %q: %w", s, err)
	}
	return epoch, nil
}

var goesYearlyRe = regexp.MustCompile(`^(?:sci|dn)_xrsf-l2-avg1m_g\d+_y(\d{4})_[^"]*\.nc$`)

func backfillGOESXrayHistory(ctx context.Context, client *http.Client, imp *vmImporter, from, to time.Time) error {
	from, to, ok := clampRange(from, to, goesXrayEarliest, time.Now().UTC())
	if !ok {
		return nil
	}
	type root struct {
		sat int
		url string
	}
	var roots []root
	for sat := 8; sat <= 15; sat++ {
		roots = append(roots, root{sat, fmt.Sprintf("%sgoes%02d/xrsf-l2-avg1m_science/", goesLegacyXrayBase, sat)})
	}
	for sat := 16; sat <= 19; sat++ {
		roots = append(roots, root{sat, fmt.Sprintf("%sgoes%d/l2/data/xrsf-l2-avg1m/", goesRXrayBase, sat)})
	}

	for _, r := range roots {
		links, err := listLinks(ctx, client, r.url)
		if err != nil {
			if isNotFound(err) {
				continue // satellite not in this archive
			}
			return err
		}
		for _, link := range links {
			m := goesYearlyRe.FindStringSubmatch(link)
			if m == nil {
				continue
			}
			year, _ := strconv.Atoi(m[1])
			if year < from.Year() || year > to.Year() {
				continue
			}
			n, err := importGOESXrayFile(ctx, client, imp, r.url+link, r.sat, from, to)
			if err != nil {
				return fmt.Errorf("%s: %w", link, err)
			}
			log.Printf("backfill goes_xray_history: goes%d %d: %d samples", r.sat, year, n)
		}
	}
	return nil
}

// importGOESXrayFile downloads one yearly netCDF file and imports both
// X-ray bands. The netCDF library reads from a file path, so the download
// goes through a temp file.
func importGOESXrayFile(ctx context.Context, client *http.Client, imp *vmImporter, url string, sat int, from, to time.Time) (int, error) {
	body, err := fetchBody(ctx, client, url)
	if err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp("", "goes-xray-*.nc")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return 0, err
	}
	tmp.Close()

	nc, err := netcdf.Open(tmp.Name())
	if err != nil {
		return 0, err
	}
	defer nc.Close()

	epoch, err := ncTimeEpoch(nc)
	if err != nil {
		return 0, err
	}
	times, err := ncFloat64s(nc, "time")
	if err != nil {
		return 0, err
	}
	before := imp.total
	for _, band := range []struct {
		variable, energy string
	}{
		{"xrsa_flux", "0.05-0.4nm"},
		{"xrsb_flux", "0.1-0.8nm"},
	} {
		flux, err := ncFloat64s(nc, band.variable)
		if err != nil {
			return 0, err
		}
		if len(flux) != len(times) {
			return 0, fmt.Errorf("%s: %d values for %d timestamps", band.variable, len(flux), len(times))
		}
		labels := [][2]string{{"satellite", strconv.Itoa(sat)}, {"energy", band.energy}}
		for i, v := range flux {
			if math.IsNaN(v) || v <= 0 {
				continue
			}
			t := epoch.Add(time.Duration(times[i] * float64(time.Second)))
			if t.Before(from) || t.After(to) {
				continue
			}
			if err := imp.add("spaceweather_goes_xray_flux_watts_per_m2", labels, v, t); err != nil {
				return 0, err
			}
		}
	}
	return imp.total - before, nil
}

// ncFloat64s reads a whole 1-D netCDF variable as float64s.
func ncFloat64s(nc api.Group, name string) ([]float64, error) {
	vr, err := nc.GetVarGetter(name)
	if err != nil {
		return nil, fmt.Errorf("variable %s: %w", name, err)
	}
	vals, err := vr.GetSlice(0, vr.Len())
	if err != nil {
		return nil, fmt.Errorf("variable %s: %w", name, err)
	}
	switch v := vals.(type) {
	case []float64:
		return v, nil
	case []float32:
		out := make([]float64, len(v))
		for i, f := range v {
			out[i] = float64(f)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("variable %s: unexpected type %T", name, vals)
	}
}

var goesMonthSatRe = regexp.MustCompile(`^goes(1[345])/$`)

func backfillGOESParticlesHistory(ctx context.Context, client *http.Client, imp *vmImporter, from, to time.Time) error {
	from, to, ok := clampRange(from, to, goesParticlesEarliest, goesParticlesLatest)
	if !ok {
		return nil
	}
	for month := monthStart(from); !month.After(to); month = month.AddDate(0, 1, 0) {
		monthURL := fmt.Sprintf("%s%04d/%02d/", goesAvgBase, month.Year(), int(month.Month()))
		links, err := listLinks(ctx, client, monthURL)
		if err != nil {
			if isNotFound(err) {
				continue
			}
			return err
		}
		for _, link := range links {
			m := goesMonthSatRe.FindStringSubmatch(link)
			if m == nil {
				continue
			}
			sat := m[1]
			csvURL := monthURL + link + "csv/"
			csvLinks, err := listLinks(ctx, client, csvURL)
			if err != nil {
				if isNotFound(err) {
					continue
				}
				return err
			}
			protonRe := regexp.MustCompile(`^g` + sat + `_epead_cpflux_5m_\d{8}_\d{8}\.csv$`)
			electronRe := regexp.MustCompile(`^g` + sat + `_epead_e13ew_5m_\d{8}_\d{8}\.csv$`)
			for _, f := range csvLinks {
				var n int
				var err error
				switch {
				case protonRe.MatchString(f):
					n, err = importEPEADFile(ctx, client, imp, csvURL+f, sat,
						"spaceweather_goes_proton_flux_particles_per_cm2_s_sr", epeadProtonColumns, from, to)
				case electronRe.MatchString(f):
					n, err = importEPEADFile(ctx, client, imp, csvURL+f, sat,
						"spaceweather_goes_electron_flux_particles_per_cm2_s_sr", epeadElectronColumns, from, to)
				default:
					continue
				}
				if err != nil {
					return fmt.Errorf("%s: %w", f, err)
				}
				log.Printf("backfill goes_particles_history: %s: %d samples", f, n)
			}
		}
	}
	return nil
}

// epeadColumn describes one integral-flux column pair (value + quality flag)
// of an EPEAD CSV. The detectors look east and west; the westward detector
// is used, falling back to east when its sample is flagged.
type epeadColumn struct {
	west, east string
	energy     string
}

var epeadProtonColumns = []epeadColumn{
	{"ZPGT1W", "ZPGT1E", ">=1 MeV"},
	{"ZPGT5W", "ZPGT5E", ">=5 MeV"},
	{"ZPGT10W", "ZPGT10E", ">=10 MeV"},
	{"ZPGT30W", "ZPGT30E", ">=30 MeV"},
	{"ZPGT50W", "ZPGT50E", ">=50 MeV"},
	{"ZPGT60W", "ZPGT60E", ">=60 MeV"},
	{"ZPGT100W", "ZPGT100E", ">=100 MeV"},
}

var epeadElectronColumns = []epeadColumn{
	{"E1W_UNCOR_FLUX", "E1E_UNCOR_FLUX", ">=0.8 MeV"},
	{"E2W_UNCOR_FLUX", "E2E_UNCOR_FLUX", ">=2 MeV"},
	{"E3W_UNCOR_FLUX", "E3E_UNCOR_FLUX", ">=4 MeV"},
}

func importEPEADFile(ctx context.Context, client *http.Client, imp *vmImporter, url, sat, metric string, columns []epeadColumn, from, to time.Time) (int, error) {
	body, err := fetchBody(ctx, client, url)
	if err != nil {
		if isNotFound(err) {
			return 0, nil
		}
		return 0, err
	}
	lines := strings.Split(string(body), "\n")

	// The files open with a long CDL metadata header; the CSV starts after
	// a line reading "data:".
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "data:" {
			start = i + 1
			break
		}
	}
	if start < 0 || start >= len(lines) {
		return 0, fmt.Errorf("no data section found")
	}
	colIndex := map[string]int{}
	for i, name := range strings.Split(strings.TrimSpace(lines[start]), ",") {
		colIndex[strings.TrimSpace(name)] = i
	}

	value := func(fields []string, col string) (float64, bool) {
		vi, ok := colIndex[col]
		qi, qok := colIndex[qualFlagColumn(col)]
		if !ok || !qok || vi >= len(fields) || qi >= len(fields) {
			return 0, false
		}
		if strings.TrimSpace(fields[qi]) != "0" {
			return 0, false
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(fields[vi]), 64)
		if err != nil || v < 0 { // fill value is -99999
			return 0, false
		}
		return v, true
	}

	before := imp.total
	for _, line := range lines[start+1:] {
		fields := strings.Split(line, ",")
		if len(fields) < 2 {
			continue
		}
		t, err := swpc.ParseTime(strings.TrimSpace(fields[0]))
		if err != nil || t.Before(from) || t.After(to) {
			continue
		}
		for _, col := range columns {
			v, ok := value(fields, col.west)
			if !ok {
				v, ok = value(fields, col.east)
			}
			if !ok {
				continue
			}
			labels := [][2]string{{"satellite", sat}, {"energy", col.energy}}
			if err := imp.add(metric, labels, v, t); err != nil {
				return 0, err
			}
		}
	}
	return imp.total - before, nil
}

// qualFlagColumn returns the name of the quality-flag column paired with a
// flux column: protons use ZPGT10W -> ZPGT10W_QUAL_FLAG, electrons use
// E2W_UNCOR_FLUX -> E2W_QUAL_FLAG.
func qualFlagColumn(col string) string {
	if base, ok := strings.CutSuffix(col, "_UNCOR_FLUX"); ok {
		return base + "_QUAL_FLAG"
	}
	return col + "_QUAL_FLAG"
}
