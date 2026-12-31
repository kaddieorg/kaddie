package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const sectionOverhead = 400

const (
	maxNamespacesBytes = 4 << 10
	maxStatusBytes     = 2 << 10
)

// LiveProposals is what kaddie-tools reported of the session's proposals at
// run start. Unavailable says the read failed, so a proposal's absence means
// nothing.
type LiveProposals struct {
	Items       []api.ProposalView
	Unavailable bool
}

// RenderHeader builds the session header of harness §4.6.1 part 2, at most
// `limit` bytes. The newest message or signal is always whole. Proposals fill
// the budget next, newest first, then older messages and signals; whatever is
// cut leaves a note naming recall_records or get_proposal. The result is a
// function of the state and the live proposals alone.
func RenderHeader(st State, live LiveProposals, limit int) string {
	var top strings.Builder
	fmt.Fprintf(&top, "Session: %s\n", st.Session)
	if s := st.Started; s != nil {
		fmt.Fprintf(&top, "Started by: %s (%s)", s.RequestedBy, s.Source)
		if s.Trigger != "" {
			fmt.Fprintf(&top, ", trigger %s", s.Trigger)
		}
		top.WriteString("\n")
	}
	fmt.Fprintf(&top, "This run: %s, attempt %d\n", st.Run, st.Attempt)
	top.WriteString(waitText(st))
	top.WriteString(namespacesText(st))

	used := top.Len() + sectionOverhead
	inputs := newestFirst(st.Inputs)
	var newest string
	if len(inputs) > 0 {
		newest = inputText(inputs[0])
		used += len(newest)
	}

	props := proposalEntries(st, live)
	unavailable := live.Unavailable
	var propLines []string
	cutProps := 0
	for i, p := range props {
		line := p.render(unavailable)
		if used+len(line) > limit {
			cutProps = len(props) - i
			break
		}
		used += len(line)
		propLines = append(propLines, line)
	}
	propNote := ""
	if cutProps > 0 {
		propNote = fmt.Sprintf("[%d older proposals omitted; call get_proposal(name) for any of them.]\n", cutProps)
		used += len(propNote)
	}

	var older []string
	cutInputs := 0
	if len(inputs) > 1 {
		for i, in := range inputs[1:] {
			text := inputText(in)
			if used+len(text) > limit {
				cutInputs = len(inputs) - 1 - i
				break
			}
			used += len(text)
			older = append(older, text)
		}
	}
	inputNote := ""
	if cutInputs > 0 {
		inputNote = fmt.Sprintf("[%d older messages and signals omitted; use recall_records(fromSeq, toSeq) to read them.]\n", cutInputs)
	}

	var b strings.Builder
	b.WriteString(top.String())
	b.WriteString("\nProposals created in this session, newest first:\n")
	if len(props) == 0 {
		b.WriteString("(none)\n")
	}
	for _, l := range propLines {
		b.WriteString(l)
	}
	b.WriteString(propNote)
	b.WriteString("\nMessages and signals, newest first:\n")
	if len(inputs) == 0 {
		b.WriteString("(none)\n")
	} else {
		b.WriteString(newest)
	}
	for _, t := range older {
		b.WriteString(t)
	}
	b.WriteString(inputNote)
	return b.String()
}

func HeaderHash(header string) string {
	sum := sha256.Sum256([]byte(header))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// waitText says how the session's last wait led to this run, or nothing when
// the last run didn't wait.
func waitText(st State) string {
	w := st.LastWait
	if w == nil {
		return ""
	}
	asked := time.Duration(w.Seconds) * time.Second
	if !st.Woken {
		return fmt.Sprintf("Your last run was waiting until %s. A newer input started this run first, so that wait is over.\n", w.From.Add(asked).UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("Woken by your own wait: you asked for %s at %s, and %s passed. Waits in a row so far: %d.\n",
		asked, w.From.UTC().Format(time.RFC3339), st.QueuedAt.Sub(w.From).Round(time.Second), st.WaitsInARow)
}

func namespacesText(st State) string {
	var b strings.Builder
	b.WriteString("Namespaces read in this session: ")
	if len(st.Namespaces) == 0 {
		b.WriteString("none")
	}
	for i, ns := range st.Namespaces {
		if b.Len() > maxNamespacesBytes {
			fmt.Fprintf(&b, ", and %d more", len(st.Namespaces)-i)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(ns)
	}
	if st.ClusterWide {
		b.WriteString("; also read cluster-wide")
	}
	return b.String() + "\n"
}

func newestFirst(in []Input) []Input {
	out := make([]Input, len(in))
	for i, x := range in {
		out[len(in)-1-i] = x
	}
	return out
}

func inputText(in Input) string {
	if in.Type == session.TypeMessage {
		var m session.Message
		_ = json.Unmarshal(in.Data, &m)
		return fmt.Sprintf("[seq %d message from %s at %s]\n%s\n", in.Seq, in.Actor, in.TS, m.Text)
	}
	return fmt.Sprintf("[seq %d signal from %s at %s]\n%s\n", in.Seq, in.Actor, in.TS, in.Data)
}

type proposalEntry struct {
	name    string
	typ     string
	created time.Time
	live    *api.ProposalView
	rec     *Created
}

func proposalEntries(st State, live LiveProposals) []proposalEntry {
	byName := map[string]*proposalEntry{}
	var order []string
	get := func(name string) *proposalEntry {
		e, ok := byName[name]
		if !ok {
			e = &proposalEntry{name: name}
			byName[name] = e
			order = append(order, name)
		}
		return e
	}
	for i := range st.Created {
		c := &st.Created[i]
		e := get(c.Name)
		e.rec = c
		e.typ = specType(c.Spec)
		e.created, _ = time.Parse(time.RFC3339Nano, c.TS)
	}
	for i := range live.Items {
		it := &live.Items[i]
		e := get(it.Name)
		e.live = it
		if t := specType(it.Spec); t != "" {
			e.typ = t
		}
		if !it.CreationTimestamp.IsZero() {
			e.created = it.CreationTimestamp
		}
	}
	out := make([]proposalEntry, 0, len(order))
	for _, n := range order {
		out = append(out, *byName[n])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].created.Equal(out[j].created) {
			return out[i].created.After(out[j].created)
		}
		return out[i].name < out[j].name
	})
	return out
}

func specType(spec json.RawMessage) string {
	var s struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(spec, &s)
	return s.Type
}

func (p proposalEntry) render(liveUnavailable bool) string {
	var b strings.Builder
	typ := p.typ
	if typ == "" {
		typ = "unknown type"
	}
	fmt.Fprintf(&b, "- %s (%s)", p.name, typ)
	if p.rec != nil {
		b.WriteString(", drafted in " + p.rec.Run + " at seq " + strconv.FormatUint(p.rec.Seq, 10))
	}
	switch {
	case p.live == nil && liveUnavailable:
		b.WriteString("; live status unavailable: kaddie-tools could not be read when this run started")
	case p.live == nil:
		b.WriteString("; no longer in the cluster, or not visible to you: the session's drafted copy is all that remains")
	case len(p.live.Status) == 0 || string(p.live.Status) == "null":
		b.WriteString("; live status: none yet")
	default:
		status := string(p.live.Status)
		if len(status) > maxStatusBytes {
			status = cutUTF8(status, maxStatusBytes) + "...(cut)"
		}
		b.WriteString("; live status: " + status)
	}
	return b.String() + "\n"
}
