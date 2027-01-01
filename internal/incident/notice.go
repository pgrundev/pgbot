package incident

import (
	"cmp"
	"fmt"
	"slices"
)

// Actions of a notice.
const (
	NoticeNew       = "new"       // tell people
	NoticeEscalated = "escalated" // tell them again: it is worse than they were told
	NoticeUpdated   = "updated"   // change what was sent, without a new alert
	NoticeResolved  = "resolved"  // all of it is over
)

// Notice is what to tell people about one problem after a step: its cause, and what
// follows from it. A problem has one message however many incidents it has.
type Notice struct {
	Action string `json:"action"`
	// Message names the message to send or change. It stays the same while the
	// problem lasts, also when the cause is found after a symptom was told.
	Message  string `json:"message"`
	Severity string `json:"severity"` // the highest of what is open; of a resolved one, what was told
	Lead     Member `json:"lead"`     // the cause, or the only incident
	// Symptoms are the other incidents of the message.
	Symptoms []Member `json:"symptoms"`
	NextStep string   `json:"next_step"`
	// Change is what explains the lead, when that is a change and no incident.
	Change *Ref `json:"change,omitempty"`
	// CauseFound: the message named another incident before, or no change.
	CauseFound bool `json:"cause_found,omitempty"`
	// Correction: the next step people were given is not the right one any more. Where
	// a sent message cannot be changed, this is worth another one.
	Correction bool `json:"correction,omitempty"`
}

// Member is one incident of a notice.
type Member struct {
	Ref
	Role         string `json:"role"`
	Severity     string `json:"severity"`
	Active       bool   `json:"active"`
	ObservedText string `json:"observed_text"`
	ExpectedText string `json:"expected_text"`
	Confidence   string `json:"confidence,omitempty"` // of the link to its cause
	Reason       string `json:"reason,omitempty"`     // of a resolution
}

func messageID(in *Incident) string {
	return fmt.Sprintf("%s/%s@%d", in.Kind, in.Key, in.OpenedAt.UnixMilli())
}

// finish gives every incident its message, puts the links on the transitions, and
// says what to tell people.
func (s *step) finish() []Notice {
	told := map[id]bool{}
	for _, t := range s.out {
		told[id{t.Kind, t.Key}] = true
	}
	for _, k := range sorted(s.relinked) {
		if in := s.active(k); in != nil && !told[k] {
			s.emit(Updated, in, "", nil)
		}
	}

	open := []*Incident{}
	before := map[string]string{} // message → the severity people were told
	leads, steps := map[string]string{}, map[string]string{}
	for _, in := range s.incidents {
		if in.Active {
			open = append(open, in)
		}
		if in.Message != "" {
			if old, ok := before[in.Message]; !ok || rank(in.Told) > rank(old) {
				before[in.Message] = in.Told
			}
			if in.Lead != "" {
				leads[in.Message], steps[in.Message] = in.Lead, in.ToldStep
			}
		}
	}
	// Causes first, so that a symptom finds the message of its cause.
	slices.SortFunc(open, func(a, b *Incident) int {
		return cmp.Or(cmp.Compare(s.depth(a), s.depth(b)), a.OpenedAt.Compare(b.OpenedAt), byID(a.id(), b.id()))
	})
	for _, in := range open {
		if in.Message == "" {
			in.Message = s.message(in)
		}
	}

	changed := map[string]bool{}
	for i := range s.out {
		t := &s.out[i]
		in := s.incidents[id{t.Kind, t.Key}]
		t.Role, t.Links, t.Message = in.role(), slices.Clone(in.Links), in.Message
		if lead := s.lead(in); lead.Active { // links came after the transition
			t.NextStep = s.nextStep(lead)
		}
		if t.Action != Updated || s.relinked[in.id()] {
			changed[in.Message] = true
		}
	}

	out := []Notice{}
	for _, m := range sorted(changed) {
		if m == "" { // resolved before messages existed
			continue
		}
		n := s.notice(m)
		was, known := before[m]
		found := leads[m] != "" && leads[m] != leadName(n)
		switch {
		case !known:
			n.Action = NoticeNew
		case n.Action == NoticeResolved:
			n.Severity = was
		case rank(n.Severity) > rank(was):
			n.Action = NoticeEscalated
		}
		n.CauseFound = known && found && n.Action != NoticeResolved
		n.Correction = n.CauseFound && n.NextStep != steps[m]
		highest := n.Severity
		if known && rank(was) > rank(highest) {
			highest = was
		}
		for _, in := range s.incidents {
			if in.Message == m {
				in.Told, in.Lead, in.ToldStep = highest, leadName(n), n.NextStep
			}
		}
		out = append(out, n)
	}
	return out
}

func sorted[K interface{ id | string }](set map[K]bool) []K {
	out := make([]K, 0, len(set))
	for k, in := range set {
		if in {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b K) int { return cmp.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return out
}

func (s *step) depth(in *Incident) (n int) {
	for range len(s.incidents) {
		l := in.cause()
		if l == nil || s.incidents[l.id()] == nil {
			break
		}
		in, n = s.incidents[l.id()], n+1
	}
	return n
}

// message finds the message an incident belongs to: that of its cause, else that of
// the symptom people were told of first, also one of a symptom's own, else its own.
func (s *step) message(in *Incident) string {
	if l := in.cause(); l != nil {
		if cause := s.incidents[l.id()]; cause != nil && cause.Episode == l.Episode && cause.Message != "" {
			return cause.Message
		}
	}
	var first *Incident
	seen := map[id]bool{in.id(): true}
	for next := []*Incident{in}; len(next) > 0; next = next[1:] {
		for _, l := range next[0].Links {
			x := s.incidents[l.id()]
			if l.Relation != Explains || x == nil || !x.Active || x.Episode != l.Episode || seen[l.id()] {
				continue
			}
			seen[l.id()] = true
			next = append(next, x)
			if x.Message != "" && (first == nil || x.OpenedAt.Before(first.OpenedAt)) {
				first = x
			}
		}
	}
	if first != nil {
		return first.Message
	}
	return messageID(in)
}

func leadName(n Notice) string {
	name := fmt.Sprintf("%s/%s/%d", n.Lead.Kind, n.Lead.Key, n.Lead.Episode)
	if n.Change != nil {
		name += " " + n.Change.Kind + "/" + n.Change.Key
	}
	return name
}

func (s *step) notice(message string) Notice {
	var all []*Incident
	for _, in := range s.incidents {
		if in.Message == message {
			all = append(all, in)
		}
	}
	slices.SortFunc(all, func(a, b *Incident) int {
		if a.Active != b.Active {
			if a.Active {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(s.depth(a), s.depth(b)), rank(b.Severity)-rank(a.Severity), a.OpenedAt.Compare(b.OpenedAt), byID(a.id(), b.id()))
	})
	n := Notice{Action: NoticeResolved, Message: message, Symptoms: []Member{}}
	lead := s.lead(all[0])
	n.Lead, n.NextStep = s.member(lead), s.nextStep(lead)
	if l := lead.changeOf(); l != nil {
		n.Change = &l.Ref
	}
	if !lead.Active && all[0].Active { // what is left has to be looked at by itself
		n.NextStep = s.nextStep(all[0])
	}
	for _, in := range all {
		if in.Active {
			n.Action = NoticeUpdated
			if n.Severity == "" || rank(in.Severity) > rank(n.Severity) {
				n.Severity = in.Severity
			}
		}
		if in != lead && len(n.Symptoms) < maxLinks {
			n.Symptoms = append(n.Symptoms, s.member(in))
		}
	}
	return n
}

func (s *step) member(in *Incident) Member {
	m := Member{Ref: in.ref(), Role: in.role(), Severity: in.Severity, Active: in.Active, Reason: in.Reason}
	m.ObservedText, m.ExpectedText = s.texts(in, in.Reason)
	if l := in.cause(); l != nil {
		m.Confidence = l.Confidence
	}
	return m
}
