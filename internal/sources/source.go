// Package sources implements the polled SWPC data sources and the machinery
// that runs them: per-source pollers and the scrape meta-metrics.
package sources

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/metric"
)

// Source is a polled upstream data feed. Poll fetches and stores a snapshot;
// Register creates the observable instruments that report from that snapshot.
type Source interface {
	Name() string
	Interval() time.Duration
	Register(meter metric.Meter) error
	Poll(ctx context.Context, client *http.Client) error
	DataTime() time.Time
}
