package sampler

import (
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// queue is n sessions that wait for one row: each for the holder and for all ahead.
func queue(at time.Time, holder, first, n int) (rows []blockingRow) {
	for i := n - 1; i >= 0; i-- {
		for j := range i {
			rows = append(rows, blockingRow{At: at, WaiterPID: first + i, WaiterStart: t0, BlockerPID: first + j, BlockerStart: &t0, WaitS: 60})
		}
		rows = append(rows, blockingRow{At: at, WaiterPID: first + i, WaiterStart: t0, BlockerPID: holder, BlockerStart: &t0, WaitS: 60})
	}
	return rows
}

func TestALongQueueKeepsItsRoot(t *testing.T) {
	for _, n := range []int{5, 50, 160} {
		s := &Sampler{sessions: map[sessionKey]telemetry.SessionSample{}, metrics: map[metricKey]*telemetry.Metric{}}
		for i := range 30 { // a minute of the live mode
			at := sec(float64(2 * i))
			s.blocking(append(queue(at, 1, 100, n), queue(at, 2, 1000, 3)...), at)
		}
		looks := map[time.Time]map[int]bool{}
		for _, e := range s.edges {
			if looks[e.At] == nil {
				looks[e.At] = map[int]bool{}
			}
			looks[e.At][e.WaiterPID] = true
		}
		for at, w := range looks {
			if len(w) != n+3 {
				t.Errorf("%d clients: %d waiters at %s", n, len(w), at)
			}
		}
		if len(looks) != 30 || len(s.edges) > maxEdges || s.cover.DroppedItems != 0 {
			t.Errorf("%d clients: %d looks, %d edges, %d dropped", n, len(looks), len(s.edges), s.cover.DroppedItems)
		}
		if c := timeline.Chains(s.edges, nil); len(c) != 2 || c[0].Waiters+c[1].Waiters != n+3 {
			t.Errorf("%d clients: %d chains", n, len(c))
		}
	}
	// What does not fit is left out as a whole look.
	s := &Sampler{sessions: map[sessionKey]telemetry.SessionSample{}, metrics: map[metricKey]*telemetry.Metric{}}
	for i := range 30 {
		s.blocking(queue(sec(float64(i)), 1, 100, 300), sec(float64(i)))
	}
	if len(s.edges) != 16*300 || s.cover.DroppedItems != 14*300 {
		t.Errorf("%d edges, %d dropped", len(s.edges), s.cover.DroppedItems)
	}
}

func TestBlockingTree(t *testing.T) {
	row := func(w, b int) blockingRow { return blockingRow{WaiterPID: w, BlockerPID: b} }
	// 3 waits behind both roots; 5, 6 and 7 are a circle; 8 waits for the circle.
	got := map[[2]int]bool{}
	for _, r := range blockingTree([]blockingRow{row(3, 1), row(3, 2), row(4, 3), row(4, 1), row(5, 6), row(6, 7), row(7, 5), row(8, 5), row(8, 6)}) {
		got[[2]int{r.WaiterPID, r.BlockerPID}] = true
	}
	for _, want := range [][2]int{{3, 1}, {3, 2}, {4, 3}, {4, 1}, {5, 6}, {6, 7}, {7, 5}, {8, 5}} {
		if !got[want] {
			t.Errorf("%v is missing", want)
		}
	}
	if len(got) != 8 {
		t.Errorf("%v", got)
	}
}
