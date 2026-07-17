# spaceweather-exporter

A Go service that periodically polls NOAA SWPC space weather feeds and exposes
them as OpenTelemetry metrics through a Prometheus-compatible `/metrics`
endpoint, ready to be scraped by Prometheus or VictoriaMetrics.

## Build and run

```bash
go build -o spaceweather-exporter .
./spaceweather-exporter            # serves on :9464/metrics
./spaceweather-exporter -listen :9100
```

## Backfilling historical data

The same binary can import each source's available history into
VictoriaMetrics with original timestamps, using the same metric names and
labels as the live exporter:

```bash
./spaceweather-exporter backfill -vm http://localhost:8428
./spaceweather-exporter backfill -vm http://localhost:8428 -sources goes_xray,solar_cycle
# inside the compose stack:
docker compose run --rm exporter backfill -vm http://victoriametrics:8428
```

How far back each source goes is limited by what SWPC publishes:

| Backfill source | History available |
|---|---|
| `goes_xray`, `goes_protons`, `goes_electrons` | 7 days (7-day JSON files) |
| `solar_wind` (plasma + magnetic field, all L1 satellites) | ~24 hours |
| `planetary_k_index` | 7 days at 3h cadence + last hours at 1m |
| `solar_regions` | ~30 days |
| `solar_cycle` (monthly SSN and F10.7) | since 1970* |

\* the source file goes back to 1749, but VictoriaMetrics cannot store
samples before 1970-01-01 (minimum timestamp is 0); pre-1970 samples are
skipped and reported. Note the VM retention must also cover the data you
import — the compose file uses `-retentionPeriod=100y` for this reason.

Backfill is idempotent: re-importing the same samples just overwrites them,
so it's safe to run repeatedly (e.g. weekly, to stitch the 7-day GOES files
into continuous history).

### Deep history (decades)

Beyond the live SWPC feeds, the `*_history` sources import from long-term
archives — GFZ Potsdam, NASA OMNI, and the NOAA NCEI/SWPC warehouses — into
the same metric names and labels. They are not part of `-sources all`;
select them explicitly or all together with `-sources history`, and bound
the range with `-from`/`-to` (defaults: 1970-01-01 to now — dates before
1970 are clamped to VictoriaMetrics' minimum timestamp):

```bash
./spaceweather-exporter backfill -vm http://localhost:8428 -sources history
./spaceweather-exporter backfill -vm http://localhost:8428 \
    -sources kp_history,solar_wind_history -from 2000-01-01
# inside the compose stack (FROM bounds the range):
make backfill-history FROM=2010-01-01
```

| History source | Coverage | Archive |
|---|---|---|
| `kp_history` | 1970 → now, 3h | [GFZ Potsdam](https://kp.gfz.de/) official Kp (CC BY 4.0) |
| `solar_wind_history` | 1981 → ~3 weeks ago, 1m | [NASA OMNI](https://omniweb.gsfc.nasa.gov/) merged Wind/ACE dataset |
| `solar_regions_history` | 1996 → now, daily | NCEI mirror of SWPC Solar Region Summaries |
| `goes_xray_history` | 1995 → now, 1m | NCEI science-quality netCDF (GOES 8-19) |
| `goes_particles_history` | 2010 → 2020-03, 5m | NCEI EPEAD integral flux (GOES 13-15) |
| `alerts_history` | 2002 → now | SWPC FTP alert archive |

A full `-sources history` run downloads several GB from the archives and
takes hours; use `-from` to limit it. Runs are resumable in the sense that
re-running is idempotent.

Known limits of the archives, in case you wonder about gaps:

- **Kp**: GFZ's values are the *official* Kp (the live feed stores SWPC's
  real-time estimate). The trailing ~2 weeks are preliminary and revised by
  GFZ, so re-run `kp_history -from <last month>` occasionally.
- **Solar wind**: OMNI merges Wind and ACE (time-shifted to the bow shock
  nose), so historical `satellite` labels are `Wind`/`ACE`, not the
  ACE/DSCOVR/IMAP/SOLAR1 set the live feed reports, and there is no
  `solar_wind_source_active` history.
- **Solar regions**: the SRS reports carry no flare probabilities or
  per-region event counts — those exist in machine-readable form only in
  the live feed's 30-day window.
- **GOES particles**: SWPC-style *integral* proton/electron flux is only
  archived for the EPEAD instruments (GOES 13-15, 2010 to 2020-03). The
  GOES-R era (2020 → now) archives raw differential channels the
  operational product can't be faithfully reproduced from, so that span
  stays a gap. X-ray flux from the science files is reprocessed and
  saturation-corrected, so big historical flares read *higher* than the
  operational values reported at the time.
- **Alerts**: only `spaceweather_alert_last_issued_timestamp_seconds` is
  backfilled (a historical rolling 24h counter would be misleading).

Historical data comes from the GFZ German Research Centre for Geosciences
(CC BY 4.0), NASA's Space Physics Data Facility, and NOAA NCEI — credit
them if you publish anything derived from it.

## Full stack with Docker Compose

`docker-compose.yml` runs the whole pipeline:

- **exporter** — this service, built from the local `Dockerfile`.
- **victoriametrics** (single node, `:8428`) — scrapes the exporter every 30s
  using its built-in Prometheus scraper (`deploy/vm-scrape.yml`); data kept
  for 2 years in the `vmdata` volume.
- **grafana** (`:3000`, admin/admin on first login) — the VictoriaMetrics
  data source and the Space Weather dashboard are auto-provisioned from
  `deploy/grafana/provisioning/` and `grafana/`.

```bash
make            # = compose up --build, wait for VM health, run backfill
# Grafana:          http://localhost:3000  (dashboard "Space Weather")
# VictoriaMetrics:  http://localhost:8428/vmui
```

The default `make` target brings the stack up, blocks until VictoriaMetrics
answers its `/health` endpoint (up to 120s), and then runs the historical
backfill inside the exporter container — so a fresh checkout goes from zero
to a dashboard with 7 days of history in one command. Other targets:
`make up`, `make backfill`, `make backfill-local` (uses a locally built
binary), `make build`, `make check`, `make logs`, `make down` (keeps data),
`make clean` (removes volumes too). The Makefile auto-detects
`docker compose` vs the standalone `docker-compose` binary.

## Sources and poll cadence

| Source | Endpoint | Poll |
|---|---|---|
| GOES X-ray flux | `/json/goes/primary/xrays-6-hour.json` | 1m |
| GOES integral protons | `/json/goes/primary/integral-protons-6-hour.json` | 1m |
| GOES integral electrons | `/json/goes/primary/integral-electrons-6-hour.json` | 1m |
| Real-time solar wind plasma | `/json/rtsw/rtsw_wind_1m.json` | 1m |
| Real-time solar wind magnetic field | `/json/rtsw/rtsw_mag_1m.json` | 1m |
| Estimated planetary K-index | `/json/planetary_k_index_1m.json` | 1m |
| Sunspot regions | `/json/solar_regions.json` | 30m |
| Alerts / watches / warnings | `/products/alerts.json` | 5m |
| Solar cycle indices (SSN, F10.7) | `/json/solar-cycle/observed-solar-cycle-indices.json` | 6h |

All endpoints are relative to `https://services.swpc.noaa.gov`.

## Metrics

Data metrics (all gauges, current values from the newest observation):

- `spaceweather_goes_xray_flux_watts_per_m2{satellite,energy}`
- `spaceweather_goes_proton_flux_particles_per_cm2_s_sr{satellite,energy}`
- `spaceweather_goes_electron_flux_particles_per_cm2_s_sr{satellite,energy}`
- `spaceweather_solar_wind_speed_km_per_s{satellite}` — per L1 satellite (SOLAR1, ACE, IMAP, ...)
- `spaceweather_solar_wind_density_per_cm3{satellite}`
- `spaceweather_solar_wind_temperature_kelvin{satellite}`
- `spaceweather_solar_wind_source_active{satellite}` — 1 for the satellite SWPC currently uses
- `spaceweather_imf_bt_nanotesla{satellite}` / `spaceweather_imf_gsm_nanotesla{satellite,component}`
- `spaceweather_planetary_k_index_estimated`
- `spaceweather_solar_region_area_millionths{region,location,spot_class,mag_class}`
- `spaceweather_solar_region_spots{region,...}` plus `spaceweather_solar_regions_total`, `spaceweather_sunspots_total`
- `spaceweather_solar_region_flare_probability_percent{region,class}` (class: C, M, X, proton)
- `spaceweather_solar_region_xray_events{region,class}`
- `spaceweather_alert_last_issued_timestamp_seconds{code}` / `spaceweather_alerts_issued_24h{code}`
- `spaceweather_sunspot_number_monthly` / `spaceweather_f107_radio_flux_sfu`

Meta metrics, per upstream source:

- `spaceweather_scrape_up{source}` — last poll succeeded
- `spaceweather_scrape_duration_seconds{source}`
- `spaceweather_scrape_last_success_timestamp_seconds{source}`
- `spaceweather_data_timestamp_seconds{source}` — newest observation timestamp;
  alert on `time() - spaceweather_data_timestamp_seconds > ...` to detect
  upstream feed lag (SWPC feeds occasionally fall tens of minutes behind).

High-cadence metrics stop being exported when their data is older than two
hours, so genuinely dead feeds produce stale series instead of frozen values.

## Grafana dashboard

`grafana/spaceweather-dashboard.json` is an importable dashboard (Grafana →
Dashboards → New → Import). It prompts for a Prometheus-compatible data
source (VictoriaMetrics works) and includes:

- Current-conditions stats: estimated Kp, solar wind speed and IMF Bz from
  the active L1 satellite, long-band X-ray flux, region/sunspot counts.
- Time series with the standard physical thresholds drawn as dashed lines:
  X-ray flux with C/M/X flare-class levels, Kp with the G1 storm level,
  proton flux with the S1 radiation-storm level (10 pfu at >=10 MeV),
  electron flux with the spacecraft-charging level.
- Solar wind speed / density / temperature per satellite, with fixed colors
  per satellite (SOLAR1 blue, ACE magenta, IMAP yellow).
- M/X flare probability per active region and alerts issued in the last 24h
  (that panel shows "No data" until an alert falls inside the window).
- Exporter health: upstream feed lag and per-source poll status.

## Notes

- Instrumented with the OpenTelemetry Go SDK using observable gauges: each
  Prometheus scrape reports the current snapshot, so series for decayed
  sunspot regions or retired satellites disappear on their own.
- An OTLP push exporter can be swapped in / added alongside the Prometheus
  reader in `main.go` if you prefer pushing to a collector.
