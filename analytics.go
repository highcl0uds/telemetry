package main

import (
	"encoding/json"
	"math"
	"time"
)

const windowSize = 50

type sample struct {
	Timestamp time.Time `json:"timestamp"`
	CPU       *float64  `json:"cpu"`
	RPS       *uint32   `json:"rps"`
}

func (s sample) valid() bool {
	return !s.Timestamp.IsZero() && s.CPU != nil && *s.CPU >= 0 && *s.CPU <= 100 && s.RPS != nil
}

type result struct {
	Timestamp       time.Time `json:"timestamp"`
	PreviousSamples int       `json:"previous_samples"`
	Forecast        *float64  `json:"forecast_rps"`
	Anomaly         *bool     `json:"anomaly"`
}

func analyze(s sample, previous []float64) result {
	r := result{Timestamp: s.Timestamp.UTC(), PreviousSamples: len(previous)}
	if len(previous) < windowSize {
		return r
	}
	var sum, squaredDeviation float64
	for _, v := range previous {
		sum += v
	}
	mean := sum / float64(len(previous))
	for _, v := range previous {
		squaredDeviation += (v - mean) * (v - mean)
	}
	sigma := math.Sqrt(squaredDeviation / float64(len(previous)))
	anomaly := math.Abs(float64(*s.RPS)-mean) > 2*sigma
	r.Forecast, r.Anomaly = &mean, &anomaly
	return r
}

type outcome struct {
	data     json.RawMessage
	cacheHit bool
	fresh    bool
	result   result
}
