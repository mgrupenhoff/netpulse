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
	online := map[macaddr.MAC]bool{}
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
// solapes: funde intervalos solapados o contiguos del mismo router, y cuando
// un tramo de otro router solapa a otro conserva tanto el tramo previo como la
// cola no cubierta del intervalo más largo o abierto.
func UnionIntervals(sets [][]deviceevents.Interval) []deviceevents.Interval {
	all := make([]deviceevents.Interval, 0)
	for _, set := range sets {
		for _, iv := range set {
			if iv.EndMs != nil && *iv.EndMs <= iv.StartMs {
				continue
			}
			all = append(all, cloneInterval(iv))
		}
	}
	if len(all) == 0 {
		return []deviceevents.Interval{}
	}
	sort.Slice(all, func(i, j int) bool {
		return intervalLess(all[i], all[j])
	})

	out := make([]deviceevents.Interval, 0, len(all))
	for _, cur := range all {
		out = overlayInterval(out, cur)
	}
	return mergeAdjacentIntervals(out)
}

func intervalLess(a, b deviceevents.Interval) bool {
	if a.StartMs != b.StartMs {
		return a.StartMs < b.StartMs
	}
	// A igual inicio, el más largo (o abierto) va primero para conservar su cola
	// si un tramo más corto de otro router lo cubre al principio.
	if c := cmpEndMs(a.EndMs, b.EndMs); c != 0 {
		return c > 0
	}
	return a.RouterID < b.RouterID
}

// cmpEndMs compara extremos superiores tratando nil (abierto) como +∞.
func cmpEndMs(a, b *int64) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	case *a < *b:
		return -1
	case *a > *b:
		return 1
	default:
		return 0
	}
}

// overlayInterval inserta cur sobre una lista ordenada y disjunta, recortando
// los tramos solapados y conservando sus cabezas y colas no cubiertas.
func overlayInterval(sorted []deviceevents.Interval, cur deviceevents.Interval) []deviceevents.Interval {
	next := make([]deviceevents.Interval, 0, len(sorted)+2)
	placed := false
	for _, iv := range sorted {
		if iv.EndMs != nil && *iv.EndMs <= cur.StartMs {
			next = append(next, iv)
			continue
		}
		if cur.EndMs != nil && iv.StartMs >= *cur.EndMs {
			if !placed {
				next = append(next, cur)
				placed = true
			}
			next = append(next, iv)
			continue
		}
		if iv.StartMs < cur.StartMs {
			cut := cur.StartMs
			next = append(next, deviceevents.Interval{RouterID: iv.RouterID, StartMs: iv.StartMs, EndMs: &cut})
		}
		if !placed {
			next = append(next, cur)
			placed = true
		}
		if cur.EndMs != nil && cmpEndMs(iv.EndMs, cur.EndMs) > 0 {
			next = append(next, deviceevents.Interval{RouterID: iv.RouterID, StartMs: *cur.EndMs, EndMs: iv.EndMs})
		}
	}
	if !placed {
		next = append(next, cur)
	}
	return next
}

func mergeAdjacentIntervals(sorted []deviceevents.Interval) []deviceevents.Interval {
	if len(sorted) <= 1 {
		return sorted
	}
	out := sorted[:1]
	for _, cur := range sorted[1:] {
		last := &out[len(out)-1]
		// Solo el mismo router: un tramo sin AP conocido ("") no se funde con
		// un AP, que se extendería sobre horas que nada respalda.
		if last.EndMs != nil && *last.EndMs == cur.StartMs && last.RouterID == cur.RouterID {
			last.EndMs = cur.EndMs
			continue
		}
		out = append(out, cur)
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
// recortada a targetFirstSeenMs. fleetAPs son los APs WiFi de la flota: los
// tramos bajo otro router quedan sin router (withUnknownAPs).
func LoadPresence(ctx context.Context, db *sql.DB, macs []macaddr.MAC, earlier macaddr.MAC, targetFirstSeenMs, sinceMs, nowMs int64, fleetAPs map[string]bool) (Presence, error) {
	seen := map[macaddr.MAC]bool{}
	targetMACs := make([]macaddr.MAC, 0, len(macs))
	for _, m := range macs {
		if m.IsValid() && !seen[m] {
			seen[m] = true
			targetMACs = append(targetMACs, m)
		}
	}
	earlierMAC := earlier
	if seen[earlierMAC] {
		earlierMAC = macaddr.MAC{}
	}

	sets := make([][]deviceevents.Interval, 0, len(targetMACs)+1)
	allEvents := []deviceevents.Event{}

	for _, m := range targetMACs {
		ivs, evs, err := loadMACPresence(ctx, db, m, sinceMs, nowMs)
		if err != nil {
			return Presence{}, err
		}
		sets = append(sets, withUnknownAPs(ivs, fleetAPs))
		allEvents = append(allEvents, evs...)
	}

	if earlierMAC.IsValid() {
		ivs, evs, err := loadMACPresence(ctx, db, earlierMAC, sinceMs, nowMs)
		if err != nil {
			return Presence{}, err
		}
		if targetFirstSeenMs > 0 {
			ivs = capIntervalsAt(ivs, targetFirstSeenMs)
			evs = capEarlierEventsAt(evs, earlierMAC, targetFirstSeenMs)
		}
		sets = append(sets, withUnknownAPs(ivs, fleetAPs))
		allEvents = append(allEvents, evs...)
	}

	intervals := UnionIntervals(sets)
	away := AwayStretches(allEvents, nowMs)

	effectiveFirst := targetFirstSeenMs
	if len(intervals) > 0 && (effectiveFirst <= 0 || intervals[0].StartMs < effectiveFirst) {
		effectiveFirst = intervals[0].StartMs
	}
	mobility, aps, leaves := Summarize(intervals, away, effectiveFirst, nowMs, len(fleetAPs))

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

// loadMACPresence consulta una sola vez los device_events, el estado previo a
// sinceMs y los roam_events 'connected' de mac, devolviendo tanto sus tramos
// como los eventos de estado con arrastre para AwayStretches.
func loadMACPresence(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs, nowMs int64) ([]deviceevents.Interval, []deviceevents.Event, error) {
	devEv, err := deviceevents.ListStateEventsAsc(ctx, db, mac, sinceMs)
	if err != nil {
		return nil, nil, err
	}
	roamEv, err := deviceevents.ListConnectedAsc(ctx, db, mac, sinceMs)
	if err != nil {
		return nil, nil, err
	}
	var openAt int64
	var openRouter string
	if sinceMs > 0 {
		if st, router, ok := deviceevents.LastStateBefore(ctx, db, mac, sinceMs); ok && st == deviceevents.StateOnline {
			openAt = sinceMs
			openRouter = router
		}
	}
	ivs := deviceevents.BuildIntervals(devEv, roamEv, openAt, openRouter, nowMs)
	if openAt > 0 {
		carry := deviceevents.Event{
			TsMs:     sinceMs,
			MAC:      mac,
			RouterID: openRouter,
			State:    deviceevents.StateOnline,
		}
		devEv = append([]deviceevents.Event{carry}, devEv...)
	}
	return ivs, devEv, nil
}

// withUnknownAPs deja sin router los tramos registrados bajo un router que no
// es AP WiFi de la flota: el presence tracker anotaba con el gateway a un
// cliente visto solo por DHCP/ARP antes de que su AP informara de la
// asociación. Siguen contando como presencia, pero no como AP. Sin APs
// conocidos (sin datos) no cambia nada.
func withUnknownAPs(ivs []deviceevents.Interval, fleetAPs map[string]bool) []deviceevents.Interval {
	if len(fleetAPs) == 0 {
		return ivs
	}
	out := make([]deviceevents.Interval, len(ivs))
	for i, iv := range ivs {
		if !fleetAPs[iv.RouterID] {
			iv.RouterID = ""
		}
		out[i] = iv
	}
	return out
}

// LoadWirelessAPs devuelve los routers con alguna asociación WiFi registrada
// desde sinceMs: un online con señal. Un online sin señal se registró sin
// asociación (cliente visto solo por DHCP/ARP) y no hace AP a su router.
func LoadWirelessAPs(ctx context.Context, db *sql.DB, sinceMs int64) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT router_id FROM device_events
		 WHERE state = ? AND ts_ms >= ? AND signal_dbm IS NOT NULL AND router_id <> ''`,
		deviceevents.StateOnline, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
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
func capEarlierEventsAt(evs []deviceevents.Event, mac macaddr.MAC, capMs int64) []deviceevents.Event {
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
	var end *int64
	if iv.EndMs != nil {
		v := *iv.EndMs
		end = &v
	}
	return deviceevents.Interval{
		RouterID: iv.RouterID,
		StartMs:  iv.StartMs,
		EndMs:    end,
	}
}
