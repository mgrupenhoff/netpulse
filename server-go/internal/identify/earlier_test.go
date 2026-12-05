package identify

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/db"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

func TestMatchEarlier(t *testing.T) {
	var (
		targetMAC = macaddr.MustParse("02:00:00:00:00:01")
		univMAC   = macaddr.MustParse("00:11:22:33:44:55")
		cand2     = macaddr.MustParse("02:00:00:00:00:02")
		cand3     = macaddr.MustParse("02:00:00:00:00:03")
		cand4     = macaddr.MustParse("02:00:00:00:00:04")
	)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).UnixMilli()
	target := Seen{
		MAC:         targetMAC,
		FirstSeenMs: base,
		LastSeenMs:  base + 60_000,
		FirstRouter: "ap-1",
		LastRouter:  "ap-1",
	}
	cand := func(mac macaddr.MAC, firstDelta, lastDelta int64, router string) Seen {
		return Seen{
			MAC:         mac,
			FirstSeenMs: base + firstDelta,
			LastSeenMs:  base + lastDelta,
			LastRouter:  router,
		}
	}
	dayMs := (24 * time.Hour).Milliseconds()
	noOne := func(macaddr.MAC) bool { return false }

	t.Run("traspaso con 2 ms de solape", func(t *testing.T) {
		rows := []Seen{cand(cand2, -5*dayMs, 2, "ap-1")}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusOK {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusOK)
		}
		if len(got.Candidates) != 1 || got.Candidates[0].MAC != cand2 {
			t.Fatalf("candidatas inesperadas: %+v", got.Candidates)
		}
		if got.Candidates[0].Linked {
			t.Errorf("esperaba Linked=false")
		}
	})

	t.Run("llegó después del objetivo", func(t *testing.T) {
		rows := []Seen{cand(cand2, 1_000, 30_000, "ap-1")}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusNone || len(got.Candidates) != 0 {
			t.Fatalf("esperaba none sin candidatas, obtuve %+v", got)
		}
	})

	t.Run("otro router", func(t *testing.T) {
		rows := []Seen{cand(cand2, -5*dayMs, 2, "ap-2")}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusNone || len(got.Candidates) != 0 {
			t.Fatalf("esperaba none por distinto router, obtuve %+v", got)
		}
	})

	t.Run("router desconocido", func(t *testing.T) {
		rows := []Seen{cand(cand2, -5*dayMs, 2, "")}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusNone || len(got.Candidates) != 0 {
			t.Fatalf("esperaba none con router desconocido, obtuve %+v", got)
		}
	})

	t.Run("sigue online", func(t *testing.T) {
		rows := []Seen{cand(cand2, -5*dayMs, 2, "ap-1")}
		online := func(m macaddr.MAC) bool { return m == cand2 }
		got := MatchEarlier(target, rows, online, noOne)
		if got.Status != StatusNone || len(got.Candidates) != 0 {
			t.Fatalf("esperaba none si la candidata sigue online, obtuve %+v", got)
		}
	})

	t.Run("fuera de ventana", func(t *testing.T) {
		rows := []Seen{
			cand(cand2, -5*dayMs, -(3 * time.Minute).Milliseconds(), "ap-1"),
			cand(cand3, -5*dayMs, (6 * time.Minute).Milliseconds(), "ap-1"),
		}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusNone || len(got.Candidates) != 0 {
			t.Fatalf("esperaba none fuera de ventana, obtuve %+v", got)
		}
	})

	t.Run("dos candidatos", func(t *testing.T) {
		rows := []Seen{
			cand(cand2, -5*dayMs, -30_000, "ap-1"),
			cand(cand3, -5*dayMs, 10_000, "ap-1"),
		}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusOK {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusOK)
		}
		if len(got.Candidates) != 2 {
			t.Fatalf("esperaba 2 candidatas, obtuve %d", len(got.Candidates))
		}
		if got.Candidates[0].MAC != cand3 || got.Candidates[1].MAC != cand2 {
			t.Fatalf("esperaba la más cercana primero, obtuve %+v", got.Candidates)
		}
	})

	t.Run("tres candidatos", func(t *testing.T) {
		rows := []Seen{
			cand(cand2, -5*dayMs, -10_000, "ap-1"),
			cand(cand3, -5*dayMs, 5_000, "ap-1"),
			cand(cand4, -5*dayMs, 20_000, "ap-1"),
		}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusAmbiguous {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusAmbiguous)
		}
		if got.Ambiguous != 3 {
			t.Fatalf("Ambiguous = %d, esperaba 3", got.Ambiguous)
		}
		if len(got.Candidates) != 0 {
			t.Fatalf("esperaba lista vacía en ambiguous, obtuve %+v", got.Candidates)
		}
	})

	t.Run("objetivo no privado", func(t *testing.T) {
		univTarget := target
		univTarget.MAC = univMAC
		rows := []Seen{cand(cand2, -5*dayMs, 2, "ap-1")}
		got := MatchEarlier(univTarget, rows, noOne, noOne)
		if got.Status != StatusNotApplicable {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusNotApplicable)
		}
	})

	t.Run("ya enlazada", func(t *testing.T) {
		rows := []Seen{cand(cand2, -5*dayMs, 2, "ap-1")}
		linked := func(m macaddr.MAC) bool { return m == cand2 }
		got := MatchEarlier(target, rows, noOne, linked)
		if got.Status != StatusOK || len(got.Candidates) != 1 || !got.Candidates[0].Linked {
			t.Fatalf("esperaba candidata enlazada con status ok, obtuve %+v", got)
		}
	})

	t.Run("universal no cuenta", func(t *testing.T) {
		rows := []Seen{cand(univMAC, -5*dayMs, 2, "ap-1")}
		got := MatchEarlier(target, rows, noOne, noOne)
		if got.Status != StatusNone || len(got.Candidates) != 0 {
			t.Fatalf("una MAC universal no debería contar como candidata, obtuve %+v", got)
		}
	})
}

func openIdentifyDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("abrir DB de prueba: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d.DB
}

func TestLoadEarlier(t *testing.T) {
	sqldb := openIdentifyDB(t)
	ctx := context.Background()

	var (
		oldMAC = macaddr.MustParse("02:00:00:00:00:10")
		newMAC = macaddr.MustParse("02:00:00:00:00:11")
	)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	oldFirst := base - (10 * 24 * time.Hour).Milliseconds()
	oldLast := base + 2 // 2 ms después del primer avistamiento de la nueva MAC

	if _, err := sqldb.Exec(
		`INSERT INTO device_seen (mac, first_seen, last_seen) VALUES (?, ?, ?), (?, ?, ?)`,
		oldMAC, oldFirst, oldLast,
		newMAC, base, base+60_000,
	); err != nil {
		t.Fatalf("insertar device_seen: %v", err)
	}
	if _, err := sqldb.Exec(
		`INSERT INTO device_events (ts_ms, mac, router_id, state) VALUES (?, ?, ?, ?), (?, ?, ?, ?)`,
		oldLast, oldMAC, "ap-1", deviceevents.StateOffline,
		base, newMAC, "ap-1", deviceevents.StateOnline,
	); err != nil {
		t.Fatalf("insertar device_events: %v", err)
	}

	offline := func(macaddr.MAC) bool { return false }

	t.Run("empareja usando device_events", func(t *testing.T) {
		got, err := LoadEarlier(ctx, sqldb, newMAC, nil, offline)
		if err != nil {
			t.Fatalf("LoadEarlier: %v", err)
		}
		if got.Status != StatusOK || len(got.Candidates) != 1 || got.Candidates[0].MAC != oldMAC {
			t.Fatalf("esperaba 1 candidata (%s), obtuve %+v", oldMAC, got)
		}
		if got.Candidates[0].RouterID != "ap-1" {
			t.Errorf("router = %q, esperaba ap-1", got.Candidates[0].RouterID)
		}
	})

	t.Run("respaldo en device_attrib si faltan device_events de la anterior", func(t *testing.T) {
		if _, err := sqldb.Exec(`DELETE FROM device_events WHERE mac = ?`, oldMAC); err != nil {
			t.Fatalf("borrar device_events de la anterior: %v", err)
		}
		if _, err := sqldb.Exec(
			`INSERT INTO device_attrib (mac, router_id, band, signal_dbm, last_seen) VALUES (?, ?, ?, ?, ?)`,
			oldMAC, "ap-1", "5GHz", -60, oldLast,
		); err != nil {
			t.Fatalf("insertar device_attrib: %v", err)
		}

		got, err := LoadEarlier(ctx, sqldb, newMAC, nil, offline)
		if err != nil {
			t.Fatalf("LoadEarlier con device_attrib: %v", err)
		}
		if got.Status != StatusOK || len(got.Candidates) != 1 || got.Candidates[0].MAC != oldMAC {
			t.Fatalf("esperaba emparejar vía device_attrib, obtuve %+v", got)
		}
	})

	t.Run("alias del objetivo resuelve al canónico y marca enlazadas", func(t *testing.T) {
		if _, err := sqldb.Exec(
			`INSERT INTO device_links (mac, canonical) VALUES (?, ?)`,
			oldMAC, newMAC,
		); err != nil {
			t.Fatalf("insertar device_links: %v", err)
		}
		links, err := LoadLinks(ctx, sqldb)
		if err != nil {
			t.Fatalf("LoadLinks: %v", err)
		}
		got, err := LoadEarlier(ctx, sqldb, oldMAC, links, offline)
		if err != nil {
			t.Fatalf("LoadEarlier con alias: %v", err)
		}
		if got.Status != StatusOK || len(got.Candidates) != 1 || !got.Candidates[0].Linked {
			t.Fatalf("esperaba candidata marcada como enlazada, obtuve %+v", got)
		}
	})
}

func TestLinkSet(t *testing.T) {
	m1 := macaddr.MustParse("02:00:00:00:00:01")
	m2 := macaddr.MustParse("02:00:00:00:00:02")
	m3 := macaddr.MustParse("02:00:00:00:00:03")
	m8 := macaddr.MustParse("02:00:00:00:00:08")
	m9 := macaddr.MustParse("02:00:00:00:00:09")
	links := map[macaddr.MAC]macaddr.MAC{
		m2: m1,
		m3: m1,
		m9: m8,
	}
	canon, aliases := LinkSet(links, m2)
	if canon != m1 {
		t.Fatalf("canónico = %q, esperaba %s", canon, m1)
	}
	if len(aliases) != 2 || aliases[0] != m2 || aliases[1] != m3 {
		t.Fatalf("alias inesperadas: %v", aliases)
	}
}

// Justo tras una rotación en un AP con mucho movimiento, varias MACs privadas
// online pueden tener un last_seen más cercano que la anterior real. No son
// candidatas y no deben agotar el cupo de EarlierAmbiguousAt antes de llegar
// a ella.
func TestLoadEarlierSkipsOnlineBeforeStopping(t *testing.T) {
	sqldb := openIdentifyDB(t)
	ctx := context.Background()

	var (
		oldMAC = macaddr.MustParse("02:00:00:00:00:10")
		newMAC = macaddr.MustParse("02:00:00:00:00:11")
	)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	firstOld := base - (10 * 24 * time.Hour).Milliseconds()
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := sqldb.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO device_seen (mac, first_seen, last_seen) VALUES (?, ?, ?), (?, ?, ?)`,
		oldMAC, firstOld, base+60_000, newMAC, base, base+60_000)
	mustExec(`INSERT INTO device_events (ts_ms, mac, router_id, state) VALUES (?, ?, ?, ?), (?, ?, ?, ?)`,
		base+60_000, oldMAC, "ap-1", deviceevents.StateOffline,
		base, newMAC, "ap-1", deviceevents.StateOnline)

	busy := map[macaddr.MAC]bool{}
	for i := range EarlierAmbiguousAt {
		mac := macaddr.MustParse(fmt.Sprintf("02:00:00:00:00:%02X", 0x20+i))
		busy[mac] = true
		mustExec(`INSERT INTO device_seen (mac, first_seen, last_seen) VALUES (?, ?, ?)`, mac, firstOld, base)
		mustExec(`INSERT INTO device_events (ts_ms, mac, router_id, state) VALUES (?, ?, ?, ?)`,
			firstOld, mac, "ap-1", deviceevents.StateOnline)
	}

	got, err := LoadEarlier(ctx, sqldb, newMAC, nil, func(m macaddr.MAC) bool { return busy[m] })
	if err != nil {
		t.Fatalf("LoadEarlier: %v", err)
	}
	if got.Status != StatusOK || len(got.Candidates) != 1 || got.Candidates[0].MAC != oldMAC {
		t.Fatalf("esperaba la anterior %s pese a las MACs online más cercanas, obtuve %+v", oldMAC, got)
	}
}

func TestFirstRouterFor(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	mac := macaddr.MustParse("02:00:00:00:00:40")

	t.Run("primer evento online cerca de first_seen devuelve su router", func(t *testing.T) {
		sqldb := openIdentifyDB(t)
		if err := deviceevents.Insert(sqldb, deviceevents.Event{
			TsMs: base + 30_000, MAC: mac, RouterID: "ap-1", State: deviceevents.StateOnline,
		}); err != nil {
			t.Fatalf("insertar evento: %v", err)
		}
		got, err := firstRouterFor(ctx, sqldb, mac, base)
		if err != nil {
			t.Fatalf("firstRouterFor: %v", err)
		}
		if got != "ap-1" {
			t.Fatalf("router = %q, esperaba ap-1", got)
		}
	})

	t.Run("primer evento offline devuelve vacío", func(t *testing.T) {
		sqldb := openIdentifyDB(t)
		if err := deviceevents.Insert(sqldb, deviceevents.Event{
			TsMs: base, MAC: mac, RouterID: "ap-1", State: deviceevents.StateOffline,
		}); err != nil {
			t.Fatalf("insertar evento: %v", err)
		}
		got, err := firstRouterFor(ctx, sqldb, mac, base)
		if err != nil {
			t.Fatalf("firstRouterFor: %v", err)
		}
		if got != "" {
			t.Fatalf("router = %q, esperaba vacío cuando el primer evento es offline", got)
		}
	})

	t.Run("primer evento más allá de HandoffAfter devuelve vacío", func(t *testing.T) {
		sqldb := openIdentifyDB(t)
		tooLate := base + HandoffAfter.Milliseconds() + time.Second.Milliseconds()
		if err := deviceevents.Insert(sqldb, deviceevents.Event{
			TsMs: tooLate, MAC: mac, RouterID: "ap-1", State: deviceevents.StateOnline,
		}); err != nil {
			t.Fatalf("insertar evento: %v", err)
		}
		got, err := firstRouterFor(ctx, sqldb, mac, base)
		if err != nil {
			t.Fatalf("firstRouterFor: %v", err)
		}
		if got != "" {
			t.Fatalf("router = %q, esperaba vacío cuando el primer evento supera HandoffAfter", got)
		}
	})
}
