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
	StartMs  int64  `json:"startMs"`
	EndMs    *int64 `json:"endMs"`
}

// ConnectGraceMs: lo que puede tardar el poller en ver online a un cliente
// tras su CONNECTED en el feed de roaming (ticks de ~30 s más el filtro de
// MACs de menos de un minuto, #1818), con margen.
const ConnectGraceMs int64 = 5 * 60 * 1000

// BuildIntervals construye los tramos de presencia de una MAC fundiendo los
// eventos de estado (device_events) con los AP-STA-CONNECTED (roam_events),
// ambos en orden ascendente por timestamp. Si openAt > 0, el primer tramo
// entra abierto en openAt sobre openRouter (el cliente ya estaba online antes
// de la ventana, #1493). Un online en el mismo router que el tramo abierto es
// no-op; un conectado en otro router cierra el tramo actual y abre otro.
// Un CONNECTED con el cliente offline para el poller abre un tramo sin
// confirmar: el online que llega después (el poller va por detrás del feed)
// lo confirma; si no llega en ConnectGraceMs, el tramo termina ahí.
func BuildIntervals(devEv, roamConnected []Event, openAt int64, openRouter string) []Interval {
	out := []Interval{}
	curIdx := -1      // índice del tramo abierto en out (-1 = ninguno)
	confirmed := true // el tramo abierto lo respalda un online del poller
	open := func(router string, ts int64, byState bool) {
		iv := Interval{RouterID: router, StartMs: ts}
		if !byState {
			deadline := ts + ConnectGraceMs
			iv.EndMs = &deadline
		}
		out = append(out, iv)
		curIdx = len(out) - 1
		confirmed = byState
	}
	closeAt := func(ts int64) {
		if curIdx >= 0 {
			out[curIdx].EndMs = &ts
			curIdx = -1
		}
	}
	if openAt > 0 {
		open(openRouter, openAt, true)
	}
	i, j := 0, 0
	for i < len(devEv) || j < len(roamConnected) {
		var ts int64
		var kind string // "online" | "offline" | "connected"
		var router string
		switch {
		case j >= len(roamConnected) || (i < len(devEv) && devEv[i].TsMs <= roamConnected[j].TsMs):
			ts, kind, router = devEv[i].TsMs, devEv[i].State, devEv[i].RouterID
			i++
		default:
			ts, kind, router = roamConnected[j].TsMs, "connected", roamConnected[j].RouterID
			j++
		}
		// Un tramo sin confirmar ya terminó en su plazo (EndMs puesto al abrirlo).
		if curIdx >= 0 && !confirmed && ts >= *out[curIdx].EndMs {
			curIdx = -1
		}
		switch kind {
		case StateOnline:
			if curIdx >= 0 && !confirmed {
				out[curIdx].EndMs = nil
				confirmed = true
			}
			if curIdx < 0 {
				open(router, ts, true)
			} else if router != "" && out[curIdx].RouterID != router {
				closeAt(ts)
				open(router, ts, true)
			}
		case "connected":
			if curIdx < 0 {
				open(router, ts, false)
			} else if out[curIdx].RouterID != router {
				wasConfirmed := confirmed
				closeAt(ts)
				open(router, ts, wasConfirmed)
			}
		case StateOffline:
			closeAt(ts)
		}
	}
	return out
}

// Intervals construye los tramos de presencia de una MAC a partir de
// device_events (online/offline del poller, #184) fundidos con los
// AP-STA-CONNECTED de roam_events (#14.5).
func Intervals(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs int64) ([]Interval, error) {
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
	return BuildIntervals(devEv, roamEv, openAt, openRouter), nil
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
func ListConnectedAsc(ctx context.Context, db *sql.DB, mac macaddr.MAC, sinceMs int64) ([]Event, error) {
	rows, err := db.QueryContext(ctx, `SELECT ts_ms, router_id FROM roam_events
		WHERE mac = ? AND type = 'connected' AND ts_ms >= ? ORDER BY ts_ms ASC`, mac, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		ev := Event{MAC: mac, State: "connected"}
		if err := rows.Scan(&ev.TsMs, &ev.RouterID); err == nil {
			out = append(out, ev)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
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
