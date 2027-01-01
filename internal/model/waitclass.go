package model

import (
	"cmp"
	"slices"
	"strings"
)

// NoWait is the value of WaitBucket.Type and the like for a session that was active
// and reported no wait. It reads "CPU" for compatibility, but nothing measured that:
// the process may be waiting to run, or waiting without saying so.
const NoWait = "CPU"

// WaitText is a wait class, or class:event, as people read it.
func WaitText(s string) string {
	if s == NoWait {
		return "No reported wait"
	}
	return s
}

// CountedWait returns the class a wait is counted in, and the event under it. Both
// are PostgreSQL's own, except for a wait for a block that another process is
// reading or writing: that is time spent on storage, but PostgreSQL reports it as
// IPC:BufferIO (14 to 16), IPC:BufferIo (17 and later), LWLock:BufferIO (13) or
// LWLock:buffer_io (12 and older). It counts as IO, and its event keeps the name
// PostgreSQL gave it. This is the only place that says so.
func CountedWait(typ, event string) (class, ev string) {
	if (typ == "IPC" || typ == "LWLock") && strings.EqualFold(strings.ReplaceAll(event, "_", ""), "BufferIO") {
		return "IO", typ + ":" + event
	}
	return typ, event
}

// Counted returns the buckets with every wait in the class it counts in. New
// profiles are made that way; one from an older pgbot is regrouped, so that both
// are judged alike. Shares of single queries cannot be regrouped: their events
// were not kept.
func (w *WaitProfile) Counted() []WaitBucket {
	moved := false
	for _, b := range w.Buckets {
		for _, e := range b.Events {
			if class, _ := CountedWait(b.Type, e.Event); class != b.Type {
				moved = true
			}
		}
	}
	if !moved {
		return w.Buckets
	}
	var out []WaitBucket
	at := func(typ string) *WaitBucket {
		i := slices.IndexFunc(out, func(b WaitBucket) bool { return b.Type == typ })
		if i < 0 {
			i, out = len(out), append(out, WaitBucket{Type: typ})
		}
		return &out[i]
	}
	for _, b := range w.Buckets {
		rest := WaitBucket{Count: b.Count, Share: b.Share}
		for _, e := range b.Events {
			class, ev := CountedWait(b.Type, e.Event)
			if class == b.Type {
				rest.Events = append(rest.Events, e)
				continue
			}
			to := at(class)
			to.Count, to.Share = to.Count+e.Count, to.Share+e.Share
			to.Events = append(to.Events, WaitEvent{Event: ev, Count: e.Count, Share: e.Share})
			rest.Count, rest.Share = rest.Count-e.Count, rest.Share-e.Share
		}
		if rest.Count > 0 {
			to := at(b.Type)
			to.Count, to.Share = to.Count+rest.Count, to.Share+rest.Share
			to.Events = append(to.Events, rest.Events...)
		}
	}
	for _, b := range out {
		slices.SortFunc(b.Events, func(a, b WaitEvent) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Event, b.Event))
		})
	}
	slices.SortFunc(out, func(a, b WaitBucket) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Type, b.Type))
	})
	return out
}
