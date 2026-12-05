package identify

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

// NameLookup resuelve el nombre visible y la fuente del nombre de una MAC.
// ok=false indica que el dispositivo no tiene nombre utilizable.
type NameLookup func(context.Context, macaddr.MAC) (name, source string, ok bool)

// OverlapMatch representa un dispositivo nombrado cuyas ausencias coinciden
// con las del objetivo.
type OverlapMatch struct {
	MAC        macaddr.MAC `json:"mac"`
	Name       string      `json:"name"`
	NameSource string      `json:"nameSource"`
	Matched    int         `json:"matched"`
	Counted    int         `json:"counted"`
}

// Overlap es el resultado de la sección «Ausente a la vez que».
type Overlap struct {
	Status  Status         `json:"status"` // ok | insufficient | crowded | skipped
	Matches []OverlapMatch `json:"matches"`
	Counted int            `json:"counted"`
	Dropped int            `json:"crowdDropped"`
}

// ScoreOverlap puntúa las MACs candidatas a partir de los datos ya cargados.
// near[i] son las MACs canónicas con offline cerca de la salida i y online
// cerca de la vuelta i; crowded[i] indica si la ventana de salida o vuelta
// superó el umbral de multitud; stayedAway(mac, i) verifica que no hubo ningún
// online intermedio.
func ScoreOverlap(
	ctx context.Context,
	stretches []Stretch,
	near [][]macaddr.MAC,
	crowded []bool,
	exclude map[macaddr.MAC]bool,
	stayedAway func(macaddr.MAC, int) bool,
	names NameLookup,
	loc *time.Location,
) Overlap {
	if ctx == nil {
		ctx = context.Background()
	}
	if loc == nil {
		loc = time.Local
	}
	if len(stretches) < MinMatchDays {
		return Overlap{Status: StatusInsufficient, Matches: []OverlapMatch{}}
	}

	validIdx := make([]int, 0, len(stretches))
	dropped := 0
	for i := range stretches {
		if i < len(crowded) && crowded[i] {
			dropped++
			continue
		}
		validIdx = append(validIdx, i)
	}
	counted := len(validIdx)
	if counted < MinMatchDays {
		return Overlap{
			Status:  StatusCrowded,
			Matches: []OverlapMatch{},
			Counted: counted,
			Dropped: dropped,
		}
	}

	type rawCandidate struct {
		mac       macaddr.MAC
		stretches []int
		days      map[int]bool
	}
	byMAC := map[macaddr.MAC]*rawCandidate{}
	for _, idx := range validIdx {
		if idx >= len(near) {
			continue
		}
		day := localDayKey(stretches[idx].StartMs, loc)
		seenInStretch := map[macaddr.MAC]bool{}
		for _, mac := range near[idx] {
			if !mac.IsValid() || exclude[mac] || seenInStretch[mac] {
				continue
			}
			seenInStretch[mac] = true
			c := byMAC[mac]
			if c == nil {
				c = &rawCandidate{mac: mac, days: map[int]bool{}}
				byMAC[mac] = c
			}
			c.stretches = append(c.stretches, idx)
			c.days[day] = true
		}
	}

	rawList := make([]*rawCandidate, 0, len(byMAC))
	for _, c := range byMAC {
		if len(c.days) >= MinMatchDays {
			rawList = append(rawList, c)
		}
	}
	sort.Slice(rawList, func(i, j int) bool {
		if len(rawList[i].stretches) != len(rawList[j].stretches) {
			return len(rawList[i].stretches) > len(rawList[j].stretches)
		}
		return rawList[i].mac.Compare(rawList[j].mac) < 0
	})

	type namedCandidate struct {
		raw    *rawCandidate
		name   string
		source string
	}
	named := make([]namedCandidate, 0, min(len(rawList), MaxCandidates))
	if names != nil {
		for _, c := range rawList {
			if len(named) >= MaxCandidates || ctx.Err() != nil {
				break
			}
			name, source, ok := names(ctx, c.mac)
			if !ok || name == "" {
				continue
			}
			named = append(named, namedCandidate{raw: c, name: name, source: source})
		}
	}

	matches := []OverlapMatch{}
	for _, nc := range named {
		verified := 0
		verifiedDays := map[int]bool{}
		for _, idx := range nc.raw.stretches {
			if stayedAway != nil && !stayedAway(nc.raw.mac, idx) {
				continue
			}
			verified++
			verifiedDays[localDayKey(stretches[idx].StartMs, loc)] = true
		}
		if len(verifiedDays) < MinMatchDays {
			continue
		}
		matches = append(matches, OverlapMatch{
			MAC:        nc.raw.mac,
			Name:       nc.name,
			NameSource: nc.source,
			Matched:    verified,
			Counted:    counted,
		})
	}

	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Matched != matches[j].Matched {
			return matches[i].Matched > matches[j].Matched
		}
		if matches[i].Name != matches[j].Name {
			return matches[i].Name < matches[j].Name
		}
		return matches[i].MAC.Compare(matches[j].MAC) < 0
	})
	if len(matches) > TopMatches {
		matches = matches[:TopMatches]
	}

	return Overlap{
		Status:  StatusOK,
		Matches: matches,
		Counted: counted,
		Dropped: dropped,
	}
}

// LoadOverlap ejecuta las consultas de coincidencia de ausencias acotadas por
// OverlapBudget, plegando candidatas con links, y delega el ranking en ScoreOverlap.
func LoadOverlap(ctx context.Context, db *sql.DB, stretches []Stretch, links map[macaddr.MAC]macaddr.MAC, exclude map[macaddr.MAC]bool, names NameLookup, nowMs int64) Overlap {
	if ctx.Err() != nil {
		return Overlap{Status: StatusSkipped, Matches: []OverlapMatch{}}
	}

	completed := selectCompletedStretches(stretches, nowMs)
	if len(completed) < MinMatchDays {
		return Overlap{Status: StatusInsufficient, Matches: []OverlapMatch{}}
	}

	budgetCtx, cancel := context.WithTimeout(ctx, OverlapBudget)
	defer cancel()

	canonMembers := buildCanonMembers(links)

	threshold, err := crowdThreshold(budgetCtx, db, nowMs)
	if err != nil {
		return Overlap{Status: StatusSkipped, Matches: []OverlapMatch{}}
	}

	tol := MatchTolerance.Milliseconds()
	near := make([][]macaddr.MAC, len(completed))
	crowded := make([]bool, len(completed))

	for i, s := range completed {
		offMACs, err := distinctStateMACs(budgetCtx, db, deviceevents.StateOffline, s.StartMs-tol, s.StartMs+tol, threshold+1)
		if err != nil {
			return Overlap{Status: StatusSkipped, Matches: []OverlapMatch{}}
		}
		if len(offMACs) > threshold {
			crowded[i] = true
			continue
		}

		end := *s.EndMs
		onMACs, err := distinctStateMACs(budgetCtx, db, deviceevents.StateOnline, end-tol, end+tol, threshold+1)
		if err != nil {
			return Overlap{Status: StatusSkipped, Matches: []OverlapMatch{}}
		}
		if len(onMACs) > threshold {
			crowded[i] = true
			continue
		}

		near[i] = intersectFolded(offMACs, onMACs, links)
	}

	budgetExceeded := false
	stayedAway := func(canonMAC macaddr.MAC, idx int) bool {
		if budgetCtx.Err() != nil {
			budgetExceeded = true
			return false
		}
		members := canonMembers[canonMAC]
		if len(members) == 0 {
			members = []macaddr.MAC{canonMAC}
		}
		ok, err := candidateStayedAway(budgetCtx, db, members, completed[idx], tol)
		if err != nil {
			budgetExceeded = true
			return false
		}
		return ok
	}

	res := ScoreOverlap(budgetCtx, completed, near, crowded, exclude, stayedAway, names, time.Local)
	if budgetExceeded || budgetCtx.Err() != nil {
		return Overlap{Status: StatusSkipped, Matches: []OverlapMatch{}}
	}
	return res
}

// selectCompletedStretches filtra las ausencias cerradas dentro de
// OverlapWindow y conserva como máximo las MaxStretches más recientes.
func selectCompletedStretches(stretches []Stretch, nowMs int64) []Stretch {
	windowStart := int64(0)
	if nowMs > 0 {
		windowStart = nowMs - OverlapWindow.Milliseconds()
	}
	out := make([]Stretch, 0, len(stretches))
	for _, s := range stretches {
		if s.EndMs == nil {
			continue
		}
		if windowStart > 0 && s.StartMs < windowStart {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartMs < out[j].StartMs })
	if len(out) > MaxStretches {
		out = out[len(out)-MaxStretches:]
	}
	return out
}

func crowdThreshold(ctx context.Context, db *sql.DB, nowMs int64) (int, error) {
	windowStart := nowMs - OverlapWindow.Milliseconds()
	var offlineCount int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM device_events
		 WHERE state = ? AND ts_ms BETWEEN ? AND ?`,
		deviceevents.StateOffline, windowStart, nowMs,
	).Scan(&offlineCount)
	if err != nil {
		return 0, err
	}
	numWindows := float64(OverlapWindow) / float64(2*MatchTolerance)
	mean := float64(offlineCount) / numWindows
	thr := int(math.Ceil(float64(CrowdMultiple) * mean))
	if thr < CrowdFloor {
		return CrowdFloor, nil
	}
	return thr, nil
}

func distinctStateMACs(ctx context.Context, db *sql.DB, state string, fromMs, toMs int64, limit int) ([]macaddr.MAC, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT mac FROM device_events
		 WHERE state = ? AND ts_ms BETWEEN ? AND ?
		 LIMIT ?`,
		state, fromMs, toMs, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []macaddr.MAC{}
	for rows.Next() {
		var mac macaddr.MAC
		if err := rows.Scan(&mac); err != nil {
			if errors.Is(err, macaddr.ErrSyntax) {
				continue
			}
			return nil, err
		}
		if mac.IsValid() {
			out = append(out, mac)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func intersectFolded(offMACs, onMACs []macaddr.MAC, links map[macaddr.MAC]macaddr.MAC) []macaddr.MAC {
	offSet := make(map[macaddr.MAC]bool, len(offMACs))
	for _, m := range offMACs {
		offSet[resolveCanonical(links, m)] = true
	}
	seen := map[macaddr.MAC]bool{}
	out := []macaddr.MAC{}
	for _, m := range onMACs {
		canon := resolveCanonical(links, m)
		if offSet[canon] && !seen[canon] {
			seen[canon] = true
			out = append(out, canon)
		}
	}
	return out
}

func buildCanonMembers(links map[macaddr.MAC]macaddr.MAC) map[macaddr.MAC][]macaddr.MAC {
	grouped := map[macaddr.MAC]map[macaddr.MAC]bool{}
	for alias, target := range links {
		canon := resolveCanonical(links, target)
		if grouped[canon] == nil {
			grouped[canon] = map[macaddr.MAC]bool{canon: true}
		}
		grouped[canon][alias] = true
	}
	out := make(map[macaddr.MAC][]macaddr.MAC, len(grouped))
	for canon, set := range grouped {
		members := make([]macaddr.MAC, 0, len(set))
		for m := range set {
			members = append(members, m)
		}
		slices.SortFunc(members, macaddr.MAC.Compare)
		out[canon] = members
	}
	return out
}

// candidateStayedAway comprueba que ninguna MAC del dispositivo candidato tuvo
// un evento online estrictamente entre su salida y su vuelta emparejadas.
func candidateStayedAway(ctx context.Context, db *sql.DB, members []macaddr.MAC, s Stretch, tol int64) (bool, error) {
	end := *s.EndMs
	depTs := int64(-1)
	retTs := int64(-1)

	for _, m := range members {
		var ts int64
		err := db.QueryRowContext(ctx,
			`SELECT ts_ms FROM device_events
			 WHERE mac = ? AND state = ? AND ts_ms BETWEEN ? AND ?
			 ORDER BY ts_ms DESC LIMIT 1`,
			m, deviceevents.StateOffline, s.StartMs-tol, s.StartMs+tol,
		).Scan(&ts)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if err == nil && (depTs < 0 || ts > depTs) {
			depTs = ts
		}

		err = db.QueryRowContext(ctx,
			`SELECT ts_ms FROM device_events
			 WHERE mac = ? AND state = ? AND ts_ms BETWEEN ? AND ?
			 ORDER BY ts_ms ASC LIMIT 1`,
			m, deviceevents.StateOnline, end-tol, end+tol,
		).Scan(&ts)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if err == nil && (retTs < 0 || ts < retTs) {
			retTs = ts
		}
	}

	if depTs < 0 || retTs < 0 || depTs >= retTs {
		return false, nil
	}

	for _, m := range members {
		var one int
		err := db.QueryRowContext(ctx,
			`SELECT 1 FROM device_events
			 WHERE mac = ? AND state = ? AND ts_ms > ? AND ts_ms < ?
			 LIMIT 1`,
			m, deviceevents.StateOnline, depTs, retTs,
		).Scan(&one)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	return true, nil
}

func localDayKey(tsMs int64, loc *time.Location) int {
	t := time.UnixMilli(tsMs).In(loc)
	y, m, d := t.Date()
	return y*10000 + int(m)*100 + d
}
