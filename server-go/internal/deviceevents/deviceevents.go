// Package deviceevents — persistencia de transiciones offline/online de
// dispositivos detectadas por el poller WiFi (issue #184).
//
// El adapter Live detecta cuándo una MAC wireless deja de verse (tras N ticks
// de polling) y cuándo reaparece, y registra cada transición como un evento
// consultable por la API (GET /api/device-events), espejo de roam_events.
package deviceevents

import (
	"context"
	"database/sql"

	"github.com/gnacho/netpulse/agent/macaddr"
)

// Estado del dispositivo en el evento.
const (
	StateOffline = "offline"
	StateOnline  = "online"
)

// Event es una fila de device_events (transición de presencia).
type Event struct {
	ID        int64       `json:"id"`
	TsMs      int64       `json:"ts_ms"`
	MAC       macaddr.MAC `json:"mac"`
	RouterID  string      `json:"router_id,omitempty"`
	State     string      `json:"state"`
	SignalDbm *int        `json:"signal_dbm,omitempty"`
	Detail    string      `json:"detail,omitempty"`
}

// Insert registra una transición de presencia.
func Insert(db *sql.DB, ev Event) error {
	_, err := db.Exec(
		`INSERT INTO device_events (ts_ms, mac, router_id, state, signal_dbm, detail)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		ev.TsMs, ev.MAC, ev.RouterID, ev.State, ev.SignalDbm, ev.Detail,
	)
	return err
}

// ListEvents lee eventos ordenados por ts DESC. Filtros opcionales: router,
// mac y state. limit se acota a [1,1000] (default 100); sinceMs excluye
// eventos anteriores.
func ListEvents(db *sql.DB, limit int, sinceMs int64, routerID string, mac macaddr.MAC, state string) ([]Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := "SELECT id, ts_ms, mac, COALESCE(router_id,''), state, signal_dbm, COALESCE(detail,'') FROM device_events WHERE ts_ms >= ?"
	args := []any{sinceMs}
	if routerID != "" {
		q += " AND router_id = ?"
		args = append(args, routerID)
	}
	if mac.IsValid() {
		q += " AND mac = ?"
		args = append(args, mac)
	}
	if state != "" {
		q += " AND state = ?"
		args = append(args, state)
	}
	q += " ORDER BY ts_ms DESC LIMIT ?"
	args = append(args, limit)
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.ID, &ev.TsMs, &ev.MAC, &ev.RouterID, &ev.State, &ev.SignalDbm, &ev.Detail); err != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

// --- Presence timeline (#771) ------------------------------------------------

// Interval es un tramo de presencia continua de una MAC: conectada a un
// router desde StartMs hasta EndMs. EndMs == nil ⇒ sigue conectada ahora.
type Interval struct {
	RouterID string `json:"routerId"`
	// Ap (#2570): BSSID del AP dentro del router cuando se conoce (p. ej. el
	// AP de un controlador que habla por varios). Vacío con los eventos que
	// no lo dicen.
	Ap      string `json:"ap,omitempty"`
	StartMs int64  `json:"startMs"`
	EndMs   *int64 `json:"endMs"`
}

// ConnectGraceMs es el plazo máximo para confirmar un tramo provisional con un
// online del poller antes de cerrarlo: cubre lo que puede tardar el poller en
// ver al cliente tras su CONNECTED en el feed de roaming (ticks de ~30 s más
// el filtro de MACs de menos de un minuto, #1818), con margen.
const ConnectGraceMs int64 = 5 * 60 * 1000

const eventConnected = "connected"

// timelineEvent unifica un evento de device_events (online/offline del poller)
// con un AP-STA-CONNECTED de roam_events para recorrer ambos en orden.
type timelineEvent struct {
	ts       int64
	kind     string // StateOnline | StateOffline | eventConnected
	routerID string
	ap       string // BSSID del AP (#2570); solo lo traen los CONNECTED
}

// mergeTimelineEvents funde las dos listas ascendentes en orden cronológico.
// A igual timestamp entra primero device_events que roam_events.
func mergeTimelineEvents(devEv []Event, roamEv []RoamConnected) []timelineEvent {
	merged := make([]timelineEvent, 0, len(devEv)+len(roamEv))
	i, j := 0, 0
	for i < len(devEv) || j < len(roamEv) {
		if j >= len(roamEv) || (i < len(devEv) && devEv[i].TsMs <= roamEv[j].TsMs) {
			merged = append(merged, timelineEvent{
				ts:       devEv[i].TsMs,
				kind:     devEv[i].State,
				routerID: devEv[i].RouterID,
			})
			i++
		} else {
			merged = append(merged, timelineEvent{
				ts:       roamEv[j].TsMs,
				kind:     eventConnected,
				routerID: roamEv[j].RouterID,
				ap:       roamEv[j].Ap,
			})
			j++
		}
	}
	return merged
}

// intervalBuilder acumula los tramos de presencia al aplicar eventos en orden.
// Si el último tramo en out tiene EndMs == nil, está abierto; si además
// graceDeadline > 0, es un tramo provisional (abierto solo por un CONNECTED
// del feed de roaming, a la espera de que un online lo confirme antes de ese
// plazo).
type intervalBuilder struct {
	out           []Interval
	graceDeadline int64 // > 0 solo mientras hay un tramo provisional abierto
}

func (b *intervalBuilder) hasOpen() bool {
	return len(b.out) > 0 && b.out[len(b.out)-1].EndMs == nil
}

func (b *intervalBuilder) isProvisional() bool {
	return b.graceDeadline > 0
}

func (b *intervalBuilder) openConfirmed(routerID, ap string, ts int64) {
	b.out = append(b.out, Interval{RouterID: routerID, Ap: ap, StartMs: ts})
	b.graceDeadline = 0
}

func (b *intervalBuilder) openProvisional(routerID, ap string, ts int64) {
	b.out = append(b.out, Interval{RouterID: routerID, Ap: ap, StartMs: ts})
	b.graceDeadline = ts + ConnectGraceMs
}

func (b *intervalBuilder) confirm() {
	b.graceDeadline = 0
}

func (b *intervalBuilder) closeAt(ts int64) {
	if !b.hasOpen() {
		return
	}
	b.out[len(b.out)-1].EndMs = &ts
	b.graceDeadline = 0
}

// movedTo dice si el evento sitúa al cliente en otro router o, dentro del
// mismo, en otro AP conocido (#2570: un controlador que habla por varios APs).
func (b *intervalBuilder) movedTo(routerID, ap string) bool {
	if !b.hasOpen() || routerID == "" {
		return false
	}
	open := b.out[len(b.out)-1]
	return open.RouterID != routerID || (ap != "" && open.Ap != "" && open.Ap != ap)
}

// learnAP anota el AP en un tramo abierto que aún no lo conocía.
func (b *intervalBuilder) learnAP(ap string) {
	if b.hasOpen() && b.out[len(b.out)-1].Ap == "" {
		b.out[len(b.out)-1].Ap = ap
	}
}

// expireBefore cierra el tramo provisional en su plazo si venció ANTES de ts:
// un evento que llega justo en graceDeadline aún lo confirma.
func (b *intervalBuilder) expireBefore(ts int64) {
	if b.isProvisional() && b.graceDeadline < ts {
		b.closeAt(b.graceDeadline)
	}
}

func (b *intervalBuilder) apply(ev timelineEvent) {
	b.expireBefore(ev.ts)
	switch ev.kind {
	case StateOnline:
		switch {
		case !b.hasOpen():
			b.openConfirmed(ev.routerID, ev.ap, ev.ts)
		case b.movedTo(ev.routerID, ev.ap):
			b.closeAt(ev.ts)
			b.openConfirmed(ev.routerID, ev.ap, ev.ts)
		default:
			// Mismo AP (o evento sin AP): si el tramo era provisional,
			// este online lo confirma; si ya estaba confirmado, es no-op.
			b.confirm()
		}
	case eventConnected:
		switch {
		case !b.hasOpen():
			b.openProvisional(ev.routerID, ev.ap, ev.ts)
		case b.movedTo(ev.routerID, ev.ap):
			// Hereda si el tramo anterior estaba confirmado; si seguía
			// provisional, estrena plazo desde el salto.
			wasProvisional := b.isProvisional()
			b.closeAt(ev.ts)
			if wasProvisional {
				b.openProvisional(ev.routerID, ev.ap, ev.ts)
			} else {
				b.openConfirmed(ev.routerID, ev.ap, ev.ts)
			}
		default:
			b.learnAP(ev.ap)
		}
	case StateOffline:
		b.closeAt(ev.ts)
	}
}

// finish cierra el tramo provisional si su plazo ya venció en nowMs; si aún
// está dentro del plazo se devuelve abierto (EndMs == nil, sin fin futuro).
func (b *intervalBuilder) finish(nowMs int64) []Interval {
	if b.isProvisional() && b.graceDeadline <= nowMs {
		b.closeAt(b.graceDeadline)
	}
	return b.out
}

// BuildIntervals construye los tramos de presencia de una MAC, vistos en el
// instante nowMs, fundiendo los eventos de estado (device_events) con los
// AP-STA-CONNECTED (roam_events), ambos en orden ascendente por timestamp.
//
// Reglas sobre el tramo abierto:
//   - Si openAt > 0, el cliente ya estaba online antes de la ventana (#1493): se
//     arrastra un tramo confirmado abierto desde openAt sobre openRouter.
//   - Un online abre un tramo confirmado; en otro AP cierra el anterior y abre
//     uno nuevo; en el mismo AP confirma un tramo provisional (o es no-op).
//   - Un CONNECTED sin tramo abierto abre un tramo provisional: el poller va
//     por detrás del feed, así que un online en <= ConnectGraceMs lo confirma.
//     Si el plazo vence antes del siguiente evento o de nowMs, el tramo se
//     cierra en ese plazo; si nowMs aún no lo alcanza, se devuelve abierto.
//   - Un CONNECTED en otro AP parte el tramo abierto y hereda si estaba
//     confirmado (si seguía provisional, estrena plazo).
//   - Cambiar de AP dentro del mismo router (#2570) cuenta como otro AP. Un
//     tramo sin AP conocido aprende el del primer CONNECTED que lo trae.
//   - Un offline cierra el tramo abierto.
//   - Un online o CONNECTED sin router nunca parte un tramo.
func BuildIntervals(devEv []Event, roamConnected []RoamConnected, openAt int64, openRouter string, nowMs int64) []Interval {
	b := intervalBuilder{out: []Interval{}}
	if openAt > 0 {
		b.openConfirmed(openRouter, "", openAt)
	}
	for _, ev := range mergeTimelineEvents(devEv, roamConnected) {
		b.apply(ev)
	}
	return b.finish(nowMs)
}

// Intervals construye los tramos de presencia de una MAC a partir de
// device_events (online/offline del poller, #184) fundidos con los
// AP-STA-CONNECTED de roam_events (#14.5). Las reglas están en BuildIntervals.
func Intervals(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs, nowMs int64) ([]Interval, error) {
	devEv, err := ListStateEventsAsc(ctx, db, mac, sinceMs)
	if err != nil {
		return nil, err
	}
	roamEv, err := ListConnectedAsc(ctx, db, mac, sinceMs)
	if err != nil {
		return nil, err
	}
	var openAt int64
	var openRouter string
	// #1493: un cliente que ya estaba online ANTES de la ventana no tiene
	// eventos dentro de ella, así que su timeline salía vacío aunque llevara
	// días conectado (la mayoría de equipos fijos). Si su último estado previo
	// es online, el tramo entra abierto en sinceMs y los eventos de dentro lo
	// cierran o lo parten con normalidad.
	if st, router, ok := LastStateBefore(ctx, db, mac, sinceMs); ok && st == StateOnline {
		openAt = sinceMs
		openRouter = router
	}
	return BuildIntervals(devEv, roamEv, openAt, openRouter, nowMs), nil
}

// LastStateBefore devuelve el último estado de presencia del cliente ANTES de
// sinceMs (#1493). Sirve para saber si el cliente ya estaba online al abrir la
// ventana.
func LastStateBefore(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs int64) (state, routerID string, ok bool) {
	err := db.QueryRowContext(ctx,
		`SELECT state, COALESCE(router_id,'') FROM device_events
		 WHERE mac = ? AND ts_ms < ? ORDER BY ts_ms DESC LIMIT 1`,
		mac, sinceMs).Scan(&state, &routerID)
	if err != nil {
		return "", "", false
	}
	return state, routerID, true
}

// ListStateEventsAsc devuelve los device_events de la MAC desde sinceMs en
// orden ascendente por timestamp.
func ListStateEventsAsc(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs int64) ([]Event, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts_ms, COALESCE(router_id,''), state FROM device_events
		WHERE mac = ? AND ts_ms >= ? ORDER BY ts_ms ASC`, mac, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		ev := Event{MAC: mac}
		if err := rows.Scan(&ev.TsMs, &ev.RouterID, &ev.State); err == nil {
			out = append(out, ev)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ListConnectedAsc devuelve los roam_events 'connected' de la MAC en
// ascendente (el feed hostapd/DAWN tiene la MAC tal cual la loguea hostapd:
// mayúsculas con ':').
func ListConnectedAsc(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs int64) ([]RoamConnected, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts_ms, router_id, COALESCE(ap,'') FROM roam_events
		WHERE mac = ? AND type = 'connected' AND ts_ms >= ? ORDER BY ts_ms ASC`, mac, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoamConnected{}
	for rows.Next() {
		var ev RoamConnected
		if err := rows.Scan(&ev.TsMs, &ev.RouterID, &ev.Ap); err == nil {
			out = append(out, ev)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RoamConnected es un evento 'connected' de roam_events reducido a lo que
// necesita la línea de presencia: cuándo, en qué router y, si se sabe, en
// qué AP (#2570).
type RoamConnected struct {
	TsMs     int64
	RouterID string
	Ap       string
}

// RoamCount resume la actividad de roaming de una MAC en la ventana pedida.
type RoamCount struct {
	MAC      macaddr.MAC `json:"mac"`
	Connects int         `json:"connects"`
}

// RoamCounts devuelve las MACs con más eventos 'connected' en la ventana
// (una MAC estable muestra 1; cada salto de AP suma uno más). Salud de
// roaming de la flota: las primeras entradas son las que más rebotan.
func RoamCounts(db *sql.DB, sinceMs int64, limit int) ([]RoamCount, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := db.Query(`SELECT mac, COUNT(*) FROM roam_events
		WHERE type = 'connected' AND ts_ms >= ? AND mac IS NOT NULL AND mac != ''
		GROUP BY mac HAVING COUNT(*) > 1 ORDER BY COUNT(*) DESC LIMIT ?`, sinceMs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoamCount{}
	for rows.Next() {
		var rc RoamCount
		if err := rows.Scan(&rc.MAC, &rc.Connects); err == nil {
			out = append(out, rc)
		}
	}
	return out, nil
}

// HasAttribution informa de si hay alguna atribución wireless reciente
// (device_attrib.last_seen dentro de la ventana). Permite a la UI distinguir
// "no hay roams" de "ninguna unidad puede reportar roams": una flota sin
// clientes wireless no escribe nunca en roam_events (#1740).
func HasAttribution(db *sql.DB, sinceMs int64) bool {
	var one int
	err := db.QueryRow(`SELECT 1 FROM device_attrib WHERE last_seen >= ? LIMIT 1`, sinceMs).Scan(&one)
	return err == nil
}

// CountConnects cuenta los eventos 'connected' de una MAC en la ventana.
func CountConnects(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs int64) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM roam_events
		WHERE mac = ? AND type = 'connected' AND ts_ms >= ?`, mac, sinceMs).Scan(&n)
	return n, err
}

// Prune borra los eventos de presencia y roaming anteriores al corte. Es la
// retención configurable del #771: sin ella ambas tablas crecen sin límite.
func Prune(db *sql.DB, cutoffMs int64) (int64, error) {
	r1, err := db.Exec("DELETE FROM device_events WHERE ts_ms < ?", cutoffMs)
	if err != nil {
		return 0, err
	}
	n1, _ := r1.RowsAffected()
	r2, err := db.Exec("DELETE FROM roam_events WHERE ts_ms < ?", cutoffMs)
	if err != nil {
		return n1, err
	}
	n2, _ := r2.RowsAffected()
	return n1 + n2, nil
}
