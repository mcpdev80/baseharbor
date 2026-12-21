package hostplatform

import (
	"strings"
	"time"
)

// ObservationQuality describes how a resource value was obtained.
type ObservationQuality string

const (
	// QualityMeasured identifies a direct observation.
	QualityMeasured ObservationQuality = "measured"
	// QualityEstimated identifies a derived or incomplete estimate.
	QualityEstimated ObservationQuality = "estimated"
	// QualityUnknown identifies an unavailable observation.
	QualityUnknown ObservationQuality = "unknown"
)

// ResourceObservation carries evidence for one metric in the unit of its accessor.
// Source identifies the collector without credentials or other sensitive data.
type ResourceObservation struct {
	Value     int64
	Source    string
	Timestamp time.Time
	Quality   ObservationQuality
}

// IsStale reports whether the timestamp falls outside the inclusive freshness
// window ending at now. A missing timestamp or an invalid window is stale.
func (o ResourceObservation) IsStale(now time.Time, maxAge time.Duration) bool {
	return now.IsZero() || o.Timestamp.IsZero() || maxAge <= 0 ||
		o.Timestamp.After(now) || now.Sub(o.Timestamp) > maxAge
}

// ValidateFresh checks whether a metric supplies usable evidence. A measured
// zero is valid. Estimates remain estimates after validation.
func (o ResourceObservation) ValidateFresh(now time.Time, maxAge time.Duration) error {
	switch {
	case o.Value < 0:
		return capacityUnavailable("negative resource observation")
	case o.Quality != QualityMeasured && o.Quality != QualityEstimated:
		return capacityUnavailable("resource observation quality is unknown or invalid")
	case strings.TrimSpace(o.Source) == "":
		return capacityUnavailable("resource observation source is missing")
	case o.IsStale(now, maxAge):
		return capacityUnavailable("resource observation is outside the freshness window")
	default:
		return nil
	}
}

func capacityUnavailable(cause string) error {
	return NewUnsupported("capacity.validate", cause,
		"verify that the resource collector can observe the selected scope",
		"collect fresh resource evidence before retrying")
}
