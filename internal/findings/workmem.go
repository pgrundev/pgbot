package findings

import (
	"fmt"
	"strconv"

	"github.com/pgrundev/pgbot/internal/model"
)

// workMemory is what sorts and hashes would take at the most active sessions seen.
type workMemory struct {
	workMem, shared int64
	hashFactor      float64
	hashKnown       bool
	sessions        int
	basis           string // where sessions comes from
	need            int64
}

// readWorkMemory estimates the memory for sorts and hashes. missing says what could
// not be read, and then there is no estimate.
//
// What one session uses at a time cannot be seen from outside. One sort and one hash
// is an assumption, and every text that shows the number says so.
func readWorkMemory(c *model.Context) (m workMemory, missing string) {
	var ok, okShared bool
	m.workMem, ok = parseMemBytes(settingParam(c, "work_mem"))
	m.shared, okShared = parseMemBytes(settingParam(c, "shared_buffers"))
	if !ok || !okShared {
		return m, "work_mem or shared_buffers could not be read"
	}
	m.hashFactor = 1
	if f, err := strconv.ParseFloat(settingParam(c, "hash_mem_multiplier"), 64); err == nil && f >= 1 {
		m.hashFactor, m.hashKnown = f, true
	}
	// Each source sees less than there is: another moment, another database. The
	// highest of them is therefore still not too high.
	if a := c.Activity; a != nil && a.Exactness != model.ExactnessUnavailable {
		m.sessions, m.basis = a.Active, "at one moment"
	}
	if p := c.ActivePeak; p != nil && p.Sessions >= m.sessions {
		m.sessions = p.Sessions
		if m.basis = fmt.Sprintf("in this database within %s", shortDur(int64(p.ObservedSeconds+0.5))); p.Source == model.PeakFromHistory {
			m.basis = fmt.Sprintf("in the readings of pgbot monitor run, one a minute over %s", shortDur(int64(p.ObservedSeconds)))
		}
	}
	if m.basis == "" {
		return m, "active sessions could not be read"
	}
	if m.sessions == 0 { // an idle moment says nothing about a busy one
		return m, "no other session was active while pgbot looked, so what they need is unknown"
	}
	m.need = int64(float64(m.sessions) * float64(m.workMem) * (1 + m.hashFactor))
	return m, ""
}

func (m workMemory) assumption() string {
	hash := fmt.Sprintf("hash_mem_multiplier %g", m.hashFactor)
	if !m.hashKnown {
		hash = "hash_mem_multiplier was not read and is counted as 1"
	}
	return fmt.Sprintf("assumed: each session fills one sort and one hash at the same time (work_mem %s, %s)", humanBytes(m.workMem), hash)
}

// MemoryNotChecked says why nobody knows whether work_mem fits the server's memory;
// "" when that was checked.
func MemoryNotChecked(c *model.Context) string {
	m, missing := readWorkMemory(c)
	switch {
	case missing != "":
		return "whether work_mem fits: " + missing
	case c.HostMemory == nil || c.HostMemory.TotalBytes <= 0:
		return fmt.Sprintf("whether work_mem fits: the server's memory is not known. At the %d active sessions seen (%s) sorts and hashes could take about %s beside shared_buffers (%s); %s",
			m.sessions, m.basis, humanBytes(m.need), humanBytes(m.shared), m.assumption())
	case c.Limits != nil && c.Limits.ConnectionsUnclassified > 0 && m.need <= c.HostMemory.TotalBytes-m.shared:
		return fmt.Sprintf("whether work_mem fits: the state of %d other sessions is hidden, so more may be active than the %d seen", c.Limits.ConnectionsUnclassified, m.sessions)
	}
	return ""
}

// workMemOvercommit compares that estimate with the measured memory of the host.
// Without a measurement there is no finding: MemoryNotChecked names the gap.
func workMemOvercommit(c *model.Context, add func(model.Finding)) {
	m, missing := readWorkMemory(c)
	if missing != "" || c.HostMemory == nil || c.HostMemory.TotalBytes <= 0 {
		return
	}
	left := max(0, c.HostMemory.TotalBytes-m.shared)
	if m.need <= left {
		return
	}
	add(model.Finding{
		ID: "work_mem_overcommit", Object: "setting:work_mem", Severity: model.SeverityWarn,
		Title:  fmt.Sprintf("Sorts and hashes could need %s at the observed peak; the server has %s beside shared_buffers", humanBytes(m.need), humanBytes(left)),
		Detail: "PostgreSQL gives work_mem to every sort and hash step of every session, not once per server. If the sessions seen at the same time all use it, memory can run out, and the system may then end a PostgreSQL process, which restarts the whole server. How many steps ran at once was not observed: simple queries use none, complex or parallel ones several.",
		Evidence: []string{
			fmt.Sprintf("observed: %d active sessions %s", m.sessions, m.basis),
			fmt.Sprintf("observed: %s of memory (%s), shared_buffers %s", humanBytes(c.HostMemory.TotalBytes), orText(c.HostMemory.Scope, "host"), humanBytes(m.shared)),
			m.assumption(),
		},
		Remediation: "Lower work_mem for the server and raise it only for the roles or sessions that need it, or limit how many sessions run at the same time with a pooler.",
		Impact:      impact(model.DimRisk, 45, humanBytes(m.need)+" for sorts and hashes", "observed peak of active sessions × (one sort + one hash) against measured memory"),
		Confidence:  0.55,
	})
}
