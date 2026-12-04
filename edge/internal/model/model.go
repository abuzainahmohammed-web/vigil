// Package model holds the types shared by every part of the VIGIL edge.
package model

import "time"

// Severity of an event.
type Severity string

const (
	Info     Severity = "info"
	Warning  Severity = "warning"
	Critical Severity = "critical"
)

// Record is one item the edge stores and forwards to the platform.
// Kind is "state" (data points changed), "event", "health" or "devices".
type Record struct {
	Kind     string         `json:"kind"`
	Source   string         `json:"source"` // "driver" or "controller:<agent id>"
	Device   string         `json:"device,omitempty"`
	Points   map[string]any `json:"points,omitempty"`
	Severity Severity       `json:"severity,omitempty"`
	Code     string         `json:"code,omitempty"`
	Message  string         `json:"message,omitempty"`
	Data     any            `json:"data,omitempty"`
	Time     time.Time      `json:"time"`
	Replay   bool           `json:"replay,omitempty"`
}

// Sink receives records from drivers and controller agents.
type Sink interface {
	Put(r Record)
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(Record)

func (f SinkFunc) Put(r Record) { f(r) }

// Fanout sends each record to several sinks.
type Fanout []Sink

func (f Fanout) Put(r Record) {
	for _, s := range f {
		s.Put(r)
	}
}
