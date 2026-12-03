package identify

import (
	"context"
	"database/sql"
	"errors"
	"sort"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

// Seen resume las marcas temporales y routers de extremo de una MAC para
// buscar la MAC privada a la que sustituyó.
type Seen struct {
	MAC         string
	FirstSeenMs int64
	LastSeenMs  int64
	FirstRouter string // "" = desconocido
	LastRouter  string // "" = desconocido
}

// EarlierCandidate describe una MAC privada anterior compatible con el objetivo.
type EarlierCandidate struct {
	MAC           string `json:"mac"`
	FirstSeenMs   int64  `json:"firstSeenMs"`
	LastSeenMs    int64  `json:"lastSeenMs"`
	RouterID      string `json:"routerId"`
	Linked        bool   `json:"linked"`
	Name          string `json:"name,omitempty"`
	NameSource    string `json:"nameSource,omitempty"`
	NameGenerated bool   `json:"nameGenerated,omitempty"`
}

// Earlier es el resultado de la sección «MAC privada anterior».
type Earlier struct {
	Status     Status             `json:"status"`
	Candidates []EarlierCandidate `json:"candidates"` // más cercano primero; vacío si ambiguous
	Ambiguous  int                `json:"ambiguousCount,omitempty"`
}

// MatchEarlier decide si alguna fila de rows corresponde a la MAC privada que
// precedió a target. Es pura: espera MACs normalizadas; online indica si una
// MAC sigue conectada ahora y linked indica si ya está enlazada al objetivo.
func MatchEarlier(target Seen, rows []Seen, online func(string) bool, linked func(string) bool) Earlier {
	if !macaddr.IsLocallyAdministered(target.MAC) {
		return Earlier{Status: StatusNotApplicable, Candidates: []EarlierCandidate{}}
	}
	if target.FirstRouter == "" {
		return Earlier{Status: StatusNone, Candidates: []EarlierCandidate{}}
	}

	minLast := target.FirstSeenMs - HandoffBefore.Milliseconds()
	maxLast := target.FirstSeenMs + HandoffAfter.Milliseconds()

	seen := make(map[string]bool, len(rows))
	candidates := []EarlierCandidate{}
	unlinked := 0

	for _, row := range rows {
		mac := row.MAC
		if mac == "" || mac == target.MAC || seen[mac] {
			continue
		}
		if !macaddr.IsLocallyAdministered(mac) {
			continue
		}
		if row.FirstSeenMs >= target.FirstSeenMs {
			continue
		}
		if row.LastSeenMs < minLast || row.LastSeenMs > maxLast {
			continue
		}
		if online != nil && online(mac) {
			continue
		}
		if row.LastRouter == "" || row.LastRouter != target.FirstRouter {
			continue
		}
		seen[mac] = true

		isLinked := linked != nil && linked(mac)
		if !isLinked {
			unlinked++
			if unlinked >= EarlierAmbiguousAt {
				return Earlier{
					Status:     StatusAmbiguous,
					Candidates: []EarlierCandidate{},
					Ambiguous:  unlinked,
				}
			}
		}
		candidates = append(candidates, EarlierCandidate{
			MAC:         mac,
			FirstSeenMs: row.FirstSeenMs,
			LastSeenMs:  row.LastSeenMs,
			RouterID:    row.LastRouter,
			Linked:      isLinked,
		})
	}

	if len(candidates) == 0 {
		return Earlier{Status: StatusNone, Candidates: []EarlierCandidate{}}
	}

	sort.Slice(candidates, func(i, j int) bool {
		di := abs64(candidates[i].LastSeenMs - target.FirstSeenMs)
		dj := abs64(candidates[j].LastSeenMs - target.FirstSeenMs)
		if di != dj {
			return di < dj
		}
		return candidates[i].MAC < candidates[j].MAC
	})
	return Earlier{Status: StatusOK, Candidates: candidates}
}

// LoadLinks carga la tabla device_links completa como mapa alias → canónico.
func LoadLinks(ctx context.Context, db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT mac, canonical FROM device_links`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var alias, canonical string
		if err := rows.Scan(&alias, &canonical); err != nil {
			return nil, err
		}
		a := macaddr.Normalize(alias)
		c := macaddr.Normalize(canonical)
		if a != "" && c != "" {
			out[a] = c
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// LinkSet resuelve la MAC canónica de mac y devuelve todas las alias que
// apuntan a ella (incluida la propia mac si era alias).
func LinkSet(links map[string]string, mac string) (canonical string, aliases []string) {
	m := macaddr.Normalize(mac)
	if m == "" {
		return "", nil
	}
	canonical = resolveCanonical(links, m)
	for alias, target := range links {
		if alias == canonical {
			continue
		}
		if resolveCanonical(links, target) == canonical {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	return canonical, aliases
}

// resolveCanonical sigue la cadena alias → canónico protegiéndose de ciclos.
func resolveCanonical(links map[string]string, mac string) string {
	cur := mac
	for range 8 {
		next, ok := links[cur]
		if !ok || next == "" || next == cur {
			break
		}
		cur = next
	}
	return cur
}

// LoadEarlier busca en la base de datos la MAC privada que desapareció al
// aparecer target: resuelve alias con links, lee la ventana de last_seen
// acotada por EarlierProbeLimit, resuelve los routers y delega en MatchEarlier.
func LoadEarlier(ctx context.Context, db *sql.DB, target string, links map[string]string, online func(string) bool) (Earlier, error) {
	canonical, aliases := LinkSet(links, target)
	if !macaddr.IsLocallyAdministered(canonical) {
		return Earlier{Status: StatusNotApplicable, Candidates: []EarlierCandidate{}}, nil
	}

	targetSeen, ok, err := loadSeenRow(ctx, db, canonical)
	if err != nil {
		return Earlier{}, err
	}
	if !ok {
		return Earlier{Status: StatusNone, Candidates: []EarlierCandidate{}}, nil
	}

	firstRouter, err := firstRouterFor(ctx, db, canonical, targetSeen.FirstSeenMs)
	if err != nil {
		return Earlier{}, err
	}
	targetSeen.FirstRouter = firstRouter
	if firstRouter == "" {
		return Earlier{Status: StatusNone, Candidates: []EarlierCandidate{}}, nil
	}

	windowRows, err := loadCandidateWindow(ctx, db, canonical, targetSeen.FirstSeenMs)
	if err != nil {
		return Earlier{}, err
	}

	linkedSet := make(map[string]bool, len(aliases))
	for _, a := range aliases {
		linkedSet[a] = true
	}

	// Solo acotamos las consultas de router: omitimos MACs no privadas u
	// online (nunca serán candidatas, y no deben agotar el cupo de parada) y
	// paramos al encontrar EarlierAmbiguousAt no enlazadas en el mismo router;
	// toda la decisión queda en MatchEarlier.
	enriched := make([]Seen, 0, len(windowRows))
	matchedUnlinked := 0
	for _, row := range windowRows {
		if !macaddr.IsLocallyAdministered(row.MAC) || (online != nil && online(row.MAC)) {
			continue
		}
		lastRouter, err := lastRouterFor(ctx, db, row.MAC)
		if err != nil {
			return Earlier{}, err
		}
		row.LastRouter = lastRouter
		enriched = append(enriched, row)

		if lastRouter == firstRouter && !linkedSet[row.MAC] {
			matchedUnlinked++
			if matchedUnlinked >= EarlierAmbiguousAt {
				break
			}
		}
	}

	return MatchEarlier(targetSeen, enriched, online, func(m string) bool { return linkedSet[m] }), nil
}

func loadSeenRow(ctx context.Context, db *sql.DB, mac string) (Seen, bool, error) {
	s := Seen{MAC: mac}
	err := db.QueryRowContext(ctx,
		`SELECT first_seen, last_seen FROM device_seen WHERE mac = ?`,
		mac,
	).Scan(&s.FirstSeenMs, &s.LastSeenMs)
	if errors.Is(err, sql.ErrNoRows) {
		return Seen{}, false, nil
	}
	if err != nil {
		return Seen{}, false, err
	}
	return s, true, nil
}

// firstRouterFor devuelve el router del primer evento de la MAC solo si ese
// evento es online y cae cerca de firstSeenMs (dentro de HandoffAfter).
func firstRouterFor(ctx context.Context, db *sql.DB, mac string, firstSeenMs int64) (string, error) {
	var state, routerID string
	var tsMs int64
	err := db.QueryRowContext(ctx,
		`SELECT state, COALESCE(router_id,''), ts_ms FROM device_events
		 WHERE mac = ? ORDER BY ts_ms ASC LIMIT 1`,
		mac,
	).Scan(&state, &routerID, &tsMs)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if state != deviceevents.StateOnline || routerID == "" {
		return "", nil
	}
	if abs64(tsMs-firstSeenMs) > HandoffAfter.Milliseconds() {
		return "", nil
	}
	return routerID, nil
}

// loadCandidateWindow lee la ventana de last_seen en device_seen y cierra el
// cursor antes de resolver los routers (la BD solo permite 1 conexión abierta).
func loadCandidateWindow(ctx context.Context, db *sql.DB, canonical string, firstSeenMs int64) ([]Seen, error) {
	minLast := firstSeenMs - HandoffBefore.Milliseconds()
	maxLast := firstSeenMs + HandoffAfter.Milliseconds()
	rows, err := db.QueryContext(ctx,
		`SELECT mac, first_seen, last_seen FROM device_seen
		 WHERE last_seen BETWEEN ? AND ? AND first_seen < ? AND mac != ?
		 ORDER BY ABS(last_seen - ?) ASC LIMIT ?`,
		minLast, maxLast, firstSeenMs, canonical, firstSeenMs, EarlierProbeLimit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Seen{}
	for rows.Next() {
		var s Seen
		if err := rows.Scan(&s.MAC, &s.FirstSeenMs, &s.LastSeenMs); err != nil {
			return nil, err
		}
		if s.MAC = macaddr.Normalize(s.MAC); s.MAC != "" {
			out = append(out, s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// lastRouterFor devuelve el router del último evento de device_events de mac,
// o en su defecto device_attrib.router_id.
func lastRouterFor(ctx context.Context, db *sql.DB, mac string) (string, error) {
	var routerID string
	err := db.QueryRowContext(ctx,
		`SELECT COALESCE(router_id,'') FROM device_events
		 WHERE mac = ? ORDER BY ts_ms DESC LIMIT 1`,
		mac,
	).Scan(&routerID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if routerID != "" {
		return routerID, nil
	}
	err = db.QueryRowContext(ctx,
		`SELECT COALESCE(router_id,'') FROM device_attrib WHERE mac = ?`,
		mac,
	).Scan(&routerID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return routerID, nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
