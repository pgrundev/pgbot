package model

import (
	"reflect"
	"testing"
)

func TestCountedWait(t *testing.T) {
	for _, c := range [][4]string{
		{"IPC", "BufferIO", "IO", "IPC:BufferIO"},       // 14 to 16
		{"IPC", "BufferIo", "IO", "IPC:BufferIo"},       // 17 and later
		{"LWLock", "BufferIO", "IO", "LWLock:BufferIO"}, // 13
		{"LWLock", "buffer_io", "IO", "LWLock:buffer_io"},
		{"IO", "IPC:BufferIo", "IO", "IPC:BufferIo"}, // counted already
		{"IO", "DataFileRead", "IO", "DataFileRead"},
		{"LWLock", "BufferMapping", "LWLock", "BufferMapping"},
		{"Extension", "BufferIO", "Extension", "BufferIO"},
		{"", "", "", ""},
	} {
		if class, ev := CountedWait(c[0], c[1]); class != c[2] || ev != c[3] {
			t.Errorf("%s:%s → %s %s", c[0], c[1], class, ev)
		}
	}
}

func TestCountedRegroupsAnOlderProfile(t *testing.T) {
	old := WaitProfile{Buckets: []WaitBucket{
		{Type: "IPC", Count: 60, Share: 0.6, Events: []WaitEvent{{"BufferIO", 50, 0.5}, {"ParallelFinish", 10, 0.1}}},
		{Type: "CPU", Count: 20, Share: 0.2},
		{Type: "IO", Count: 20, Share: 0.2, Events: []WaitEvent{{"DataFileRead", 20, 0.2}}},
	}}
	want := []WaitBucket{
		{Type: "IO", Count: 70, Share: 0.7, Events: []WaitEvent{{"IPC:BufferIO", 50, 0.5}, {"DataFileRead", 20, 0.2}}},
		{Type: "CPU", Count: 20, Share: 0.2},
		{Type: "IPC", Count: 10, Share: 0.1, Events: []WaitEvent{{"ParallelFinish", 10, 0.1}}},
	}
	got := old.Counted()
	for i := range got { // 0.6-0.5 is not exactly 0.1
		got[i].Share = float64(int(got[i].Share*1000+0.5)) / 1000
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if old.Buckets[0].Count != 60 || len(old.Buckets[0].Events) != 2 {
		t.Error("the profile itself was changed")
	}
}
