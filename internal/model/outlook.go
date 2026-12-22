package model

import "time"

// Past is what earlier runs measured on the same target. It is evidence for the
// Outlook; an inspection reads it from its local store.
type Past struct {
	DatabaseBytes []Point `json:"database_bytes,omitempty"`
	Connections   []Point `json:"connections,omitempty"` // client connections in use
	// Sequences holds last_value by "schema.sequence".
	Sequences map[string][]Point `json:"sequences,omitempty"`
}

// Point is one measured value.
type Point struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

// Outlook is where the measured trends lead. A part without enough history is
// absent, never guessed.
type Outlook struct {
	// Shares of the 2^31 limit at which PostgreSQL stops accepting writes.
	XIDShare  *float64 `json:"xid_share,omitempty"`
	MXIDShare *float64 `json:"mxid_share,omitempty"`

	DatabaseSize *SizeOutlook      `json:"database_size,omitempty"`
	Connections  *ConnectionGrowth `json:"connections,omitempty"`
	Sequences    []SequenceOutlook `json:"sequences,omitempty"`
}

// SizeOutlook is a straight line through the database's size history.
type SizeOutlook struct {
	BytesPerDay float64 `json:"bytes_per_day"`
	In30Days    float64 `json:"in_30_days"`
	In90Days    float64 `json:"in_90_days"`
	BasisDays   float64 `json:"basis_days"` // the span of the history used
}

// ConnectionGrowth is set only when the connections rose through the whole period:
// each quarter's average is above the one before.
type ConnectionGrowth struct {
	From  float64 `json:"from"` // average of the first quarter
	To    float64 `json:"to"`   // average of the last quarter
	Hours float64 `json:"hours"`
}

// SequenceOutlook is when a sequence reaches its bound at the observed rate.
type SequenceOutlook struct {
	Sequence     string  `json:"sequence"` // schema.sequence
	ValuesPerDay float64 `json:"values_per_day"`
	DaysLeft     float64 `json:"days_left"`
	BasisDays    float64 `json:"basis_days"`
}
