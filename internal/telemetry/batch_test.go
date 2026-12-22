package telemetry

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func valid() *Batch {
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	return &Batch{SchemaVersion: SchemaVersion, BatchID: "b1", CollectorID: "c", Epoch: "e", Target: Target{Fingerprint: "f"},
		Start: now, End: now.Add(time.Minute), Coverage: Coverage{WallSeconds: 60, CoveredSeconds: 20},
		Metrics: []Metric{{Name: "pg_sessions", Kind: KindGauge, Unit: "sessions", At: now, Value: 1, Dims: map[string]string{"state": "active"}}},
		Load:    []LoadSample{{WaitClass: "none", Seconds: 3}}}
}

func TestBatchValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(*Batch){
		"major version":      func(b *Batch) { b.SchemaVersion = "2.0.0" },
		"no id":              func(b *Batch) { b.BatchID = "" },
		"reversed":           func(b *Batch) { b.End = b.Start },
		"too long":           func(b *Batch) { b.End = b.Start.Add(time.Hour) },
		"coverage over wall": func(b *Batch) { b.Coverage.CoveredSeconds = 90 },
		"unknown metric":     func(b *Batch) { b.Metrics[0].Name = "pg_secret" },
		"free-form label":    func(b *Batch) { b.Metrics[0].Dims = map[string]string{"state": "alice@example.com"} },
		"extra label":        func(b *Batch) { b.Metrics[0].Dims["pid"] = "1" },
		"NaN":                func(b *Batch) { b.Metrics[0].Value = math.NaN() },
		"wait class":         func(b *Batch) { b.Load[0].WaitClass = "CPU" },
	} {
		b := valid()
		breakIt(b)
		if b.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDecodeIgnoresUnknownFields(t *testing.T) {
	raw, _ := json.Marshal(valid())
	raw = []byte(strings.Replace(string(raw), `{`, `{"future_field":{"x":1},`, 1))
	if _, err := Decode(raw); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceDimension(t *testing.T) {
	def := Metrics["host_disk_read"]
	for v, ok := range map[string]bool{"disk0": true, "disk15": true, "disk16": false, "sda": false, "disk01": false} {
		m := Metric{Name: "host_disk_read", Kind: def.Kind, Unit: def.Unit, At: time.Now(), Dims: map[string]string{"device": v}}
		if (m.Validate() == nil) != ok {
			t.Errorf("%s: want ok=%v", v, ok)
		}
	}
}
