package identify

import (
	"context"
	"database/sql"
	"sort"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

// Stretch representa una ausencia continua del dispositivo. EndMs == nil indica
// que la ausencia sigue en curso.
type Stretch struct {
	StartMs int64  `json:"startMs"`
	EndMs   *int64 `json:"endMs"` // nil = sigue fuera
}

// Mobility resume si el cliente se mueve entre APs o permanece fijo.
type Mobility string

const (
	MobilityPortable   Mobility = "portable"
	MobilityStationary Mobility = "stationary"
)

// Presence es el resultado de la sección de presencia del diálogo de
// identificación.
type Presence struct {
	Status         Status                  `json:"status"` // ok | insufficient | wired
	Intervals      []deviceevents.Interval `json:"intervals"`
	Away           []Stretch               `json:"away"`
	Mobility       Mobility                `json:"mobility"`
	APs            int                     `json:"aps"` // routers distintos vistos
	LeavesPremises bool                    `json:"leavesPremises"`
}

// AwayStretches calcula las ausencias del conjunto de MACs a partir de sus
// eventos online/offline (ordenados por timestamp). El conjunto se considera
// fuera solo cuando todas sus MACs están offline; huecos menores que MinAwayGap
// no cuentan.
func AwayStretches(events []deviceevents.Event, nowMs int64) []Stretch {
	sorted := make([]deviceevents.Event, 0, len(events))
	for _, ev := range events {
		if ev.State != deviceevents.StateOnline && ev.State != deviceevents.StateOffline {
			continue
		}
		sorted = append(sorted, ev)
	}
	// A igual timestamp procesamos online antes que offline para no abrir un
	// hueco artificial durante un traspaso entre MACs.
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].TsMs != sorted[j].TsMs {
			return sorted[i].TsMs < sorted[j].TsMs
		}
		return sorted[i].State == deviceevents.StateOnline && sorted[j].State != deviceevents.StateOnline
	})

	minGapMs := MinAwayGap.Milliseconds()
	online := map[string]bool{}
	awayStart := int64(-1)
	out := []Stretch{}

	for _, ev := range sorted {
		key := ev.MAC
		switch ev.State {
		case deviceevents.StateOnline:
			online[key] = true
			if awayStart >= 0 {
				if ev.TsMs-awayStart >= minGapMs {
					end := ev.TsMs
					out = append(out, Stretch{StartMs: awayStart, EndMs: &end})
				}
				awayStart = -1
			}
		case deviceevents.StateOffline:
			delete(online, key)
			if len(online) == 0 && awayStart < 0 {
				awayStart = ev.TsMs
			}
		}
	}

	if awayStart >= 0 && nowMs-awayStart >= minGapMs {
		out = append(out, Stretch{StartMs: awayStart, EndMs: nil})
	}
	return out
}

// UnionIntervals combina intervalos de varias MACs en una línea temporal sin
// solapes: funde intervalos solapados o contiguos del mismo router y recorta el
// tramo anterior cuando dos routers distintos se solapan.
func UnionIntervals(sets [][]deviceevents.Interval) []deviceevents.Interval {
	queue := make([]deviceevents.Interval, 0)
	for _, set := range sets {
		for _, iv := range set {
			if iv.EndMs != nil && *iv.EndMs <= iv.StartMs {
				continue
			}
			queue = append(queue, cloneInterval(iv))
		}
	}
	if len(queue) == 0 {
		return []deviceevents.Interval{}
	}
	sort.Slice(queue, func(i, j int) bool {
		if queue[i].StartMs != queue[j].StartMs {
			return queue[i].StartMs < queue[j].StartMs
		}
		return intervalEndLess(queue[i].EndMs, queue[j].EndMs)
	})

	out := []deviceevents.Interval{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if len(out) == 0 {
			out = append(out, cur)
			continue
		}
		last := &out[len(out)-1]
		if last.EndMs != nil && cur.StartMs > *last.EndMs {
			out = append(out, cur)
			continue
		}

		sameRouter := last.RouterID == cur.RouterID || last.RouterID == "" || cur.RouterID == ""
		if sameRouter {
			if last.RouterID == "" {
				last.RouterID = cur.RouterID
			}
			last.EndMs = maxEndMs(last.EndMs, cur.EndMs)
			continue
		}

		// Routers distintos: si solo se tocan en el borde, se conservan aparte.
		if last.EndMs != nil && cur.StartMs == *last.EndMs {
			out = append(out, cur)
			continue
		}

		// Solape real entre dos routers distintos.
		prevRouter := last.RouterID
		prevEnd := copyInt64Ptr(last.EndMs)

		if cur.StartMs == last.StartMs {
			if last.EndMs == nil {
				continue
			}
			if cur.EndMs == nil || *cur.EndMs > *last.EndMs {
				cur.StartMs = *last.EndMs
				queue = insertIntervalSorted(queue, cur)
			}
			continue
		}

		cut := cur.StartMs
		last.EndMs = &cut
		out = append(out, cur)
		if cur.EndMs != nil && (prevEnd == nil || *prevEnd > *cur.EndMs) {
			tail := deviceevents.Interval{
				RouterID: prevRouter,
				StartMs:  *cur.EndMs,
				EndMs:    prevEnd,
			}
			queue = insertIntervalSorted(queue, tail)
		}
	}
	return out
}

// Summarize calcula el veredicto de movilidad, el número de APs distintos y si
// el dispositivo sale del recinto.
func Summarize(iv []deviceevents.Interval, away []Stretch, firstSeenMs, nowMs int64, fleetWirelessAPs int) (Mobility, int, bool) {
	routers := map[string]bool{}
	for _, seg := range iv {
		if seg.RouterID != "" {
			routers[seg.RouterID] = true
		}
	}
	aps := len(routers)
	leaves := len(away) > 0

	var mobility Mobility
	switch {
	case aps >= 2:
		mobility = MobilityPortable
	case aps == 1 && fleetWirelessAPs >= 2 && firstSeenMs > 0 && nowMs-firstSeenMs >= StationaryAfter.Milliseconds():
		mobility = MobilityStationary
	}
	return mobility, aps, leaves
}

// LoadPresence carga intervalos y eventos de estado del conjunto de MACs del
// objetivo (canónico y alias) y, si aplica, de su MAC privada anterior
// recortada a targetFirstSeenMs.
func LoadPresence(ctx context.Context, db *sql.DB, macs []string, earlier string, targetFirstSeenMs, sinceMs, nowMs int64, fleetWirelessAPs int) (Presence, error) {
	seen := map[string]bool{}
	targetMACs := make([]string, 0, len(macs))
	for _, raw := range macs {
		m := macaddr.Normalize(raw)
		if m != "" && !seen[m] {
			seen[m] = true
			targetMACs = append(targetMACs, m)
		}
	}
	earlierMAC := macaddr.Normalize(earlier)
	if seen[earlierMAC] {
		earlierMAC = ""
	}

	sets := make([][]deviceevents.Interval, 0, len(targetMACs)+1)
	allEvents := []deviceevents.Event{}

	for _, m := range targetMACs {
		ivs, err := deviceevents.Intervals(ctx, db, m, sinceMs)
		if err != nil {
			return Presence{}, err
		}
		sets = append(sets, ivs)

		evs, err := loadStateEventsWithCarry(ctx, db, m, sinceMs)
		if err != nil {
			return Presence{}, err
		}
		allEvents = append(allEvents, evs...)
	}

	if earlierMAC != "" {
		ivs, err := deviceevents.Intervals(ctx, db, earlierMAC, sinceMs)
		if err != nil {
			return Presence{}, err
		}
		if targetFirstSeenMs > 0 {
			ivs = capIntervalsAt(ivs, targetFirstSeenMs)
		}
		sets = append(sets, ivs)

		evs, err := loadStateEventsWithCarry(ctx, db, earlierMAC, sinceMs)
		if err != nil {
			return Presence{}, err
		}
		if targetFirstSeenMs > 0 {
			evs = capEarlierEventsAt(evs, earlierMAC, targetFirstSeenMs)
		}
		allEvents = append(allEvents, evs...)
	}

	intervals := UnionIntervals(sets)
	away := AwayStretches(allEvents, nowMs)

	effectiveFirst := targetFirstSeenMs
	if len(intervals) > 0 && (effectiveFirst <= 0 || intervals[0].StartMs < effectiveFirst) {
		effectiveFirst = intervals[0].StartMs
	}
	mobility, aps, leaves := Summarize(intervals, away, effectiveFirst, nowMs, fleetWirelessAPs)

	status := StatusOK
	if len(intervals) == 0 && len(away) == 0 {
		status = StatusInsufficient
	}

	return Presence{
		Status:         status,
		Intervals:      intervals,
		Away:           away,
		Mobility:       mobility,
		APs:            aps,
		LeavesPremises: leaves,
	}, nil
}

// loadStateEventsWithCarry carga los device_events de mac desde sinceMs y, si
// la MAC ya estaba online antes de sinceMs, antepone un online sintético en
// sinceMs para que el seguimiento multi-MAC sepa que arrancó conectada.
func loadStateEventsWithCarry(ctx context.Context, db *sql.DB, mac string, sinceMs int64) ([]deviceevents.Event, error) {
	evs, err := deviceevents.ListStateEventsAsc(ctx, db, mac, sinceMs)
	if err != nil {
		return nil, err
	}
	if sinceMs > 0 {
		if st, router, ok := deviceevents.LastStateBefore(ctx, db, mac, sinceMs); ok && st == deviceevents.StateOnline {
			carry := deviceevents.Event{
				TsMs:     sinceMs,
				MAC:      mac,
				RouterID: router,
				State:    deviceevents.StateOnline,
			}
			evs = append([]deviceevents.Event{carry}, evs...)
		}
	}
	return evs, nil
}

// capIntervalsAt recorta los intervalos de la MAC anterior al instante capMs.
func capIntervalsAt(ivs []deviceevents.Interval, capMs int64) []deviceevents.Interval {
	out := make([]deviceevents.Interval, 0, len(ivs))
	for _, iv := range ivs {
		if iv.StartMs >= capMs {
			continue
		}
		c := cloneInterval(iv)
		if c.EndMs == nil || *c.EndMs > capMs {
			end := capMs
			c.EndMs = &end
		}
		out = append(out, c)
	}
	return out
}

// capEarlierEventsAt recorta los eventos de la MAC anterior a capMs y cierra su
// presencia ahí para que no siga contando como online tras el relevo.
func capEarlierEventsAt(evs []deviceevents.Event, mac string, capMs int64) []deviceevents.Event {
	out := make([]deviceevents.Event, 0, len(evs)+1)
	lastOnline := false
	for _, ev := range evs {
		if ev.TsMs > capMs {
			break
		}
		out = append(out, ev)
		lastOnline = ev.State == deviceevents.StateOnline
	}
	if lastOnline {
		out = append(out, deviceevents.Event{
			TsMs:  capMs,
			MAC:   mac,
			State: deviceevents.StateOffline,
		})
	}
	return out
}

func cloneInterval(iv deviceevents.Interval) deviceevents.Interval {
	return deviceevents.Interval{
		RouterID: iv.RouterID,
		StartMs:  iv.StartMs,
		EndMs:    copyInt64Ptr(iv.EndMs),
	}
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func maxEndMs(a, b *int64) *int64 {
	if a == nil || b == nil {
		return nil
	}
	if *a >= *b {
		return copyInt64Ptr(a)
	}
	return copyInt64Ptr(b)
}

func intervalEndLess(a, b *int64) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return *a < *b
}

func insertIntervalSorted(queue []deviceevents.Interval, iv deviceevents.Interval) []deviceevents.Interval {
	idx := sort.Search(len(queue), func(i int) bool {
		if queue[i].StartMs != iv.StartMs {
			return queue[i].StartMs > iv.StartMs
		}
		return intervalEndLess(iv.EndMs, queue[i].EndMs)
	})
	queue = append(queue, deviceevents.Interval{})
	copy(queue[idx+1:], queue[idx:])
	queue[idx] = iv
	return queue
}
