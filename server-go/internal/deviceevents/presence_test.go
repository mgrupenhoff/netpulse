package deviceevents

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
)

// openTestDB crea SQLite en memoria con el schema mínimo de eventos.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_, err = d.Exec(`CREATE TABLE device_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, ts_ms INTEGER NOT NULL, mac TEXT NOT NULL,
		router_id TEXT, state TEXT NOT NULL, signal_dbm INTEGER, detail TEXT);
	CREATE TABLE roam_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT, ts_ms INTEGER NOT NULL, router_id TEXT NOT NULL,
		type TEXT NOT NULL, mac TEXT, iface TEXT, detail TEXT, content_hash TEXT NOT NULL)`)
	if err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func insertDev(t *testing.T, db *sql.DB, ts int64, mac macaddr.MAC, router, state string) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO device_events (ts_ms, mac, router_id, state) VALUES (?,?,?,?)", ts, mac, router, state); err != nil {
		t.Fatalf("insert device_event: %v", err)
	}
}

func insertRoam(t *testing.T, db *sql.DB, ts int64, mac macaddr.MAC, router, typ string) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO roam_events (ts_ms, router_id, type, mac, content_hash) VALUES (?,?,?,?,?)", ts, router, typ, mac, typ+router); err != nil {
		t.Fatalf("insert roam_event: %v", err)
	}
}

func TestIntervalsOnlineOffline(t *testing.T) {
	db := openTestDB(t)
	base := time.Now().Add(-time.Hour).UnixMilli()
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:01")
	insertDev(t, db, base, mac, "rt1", StateOnline)
	end := base + 30*60*1000
	insertDev(t, db, end, mac, "rt1", StateOffline)

	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 1 {
		t.Fatalf("len(intervals) = %d, want 1", len(ivs))
	}
	if ivs[0].RouterID != "rt1" || ivs[0].StartMs != base {
		t.Fatalf("intervalo = %+v", ivs[0])
	}
	if ivs[0].EndMs == nil || *ivs[0].EndMs != end {
		t.Fatalf("EndMs = %v, want %d", ivs[0].EndMs, end)
	}
}

func TestIntervalsOpenEndsNil(t *testing.T) {
	db := openTestDB(t)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:02")
	insertDev(t, db, 1000, mac, "rt1", StateOnline)
	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 1 || ivs[0].EndMs != nil {
		t.Fatalf("intervalo abierto: %+v", ivs)
	}
}

func TestIntervalsRoamSplitsInterval(t *testing.T) {
	db := openTestDB(t)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:03")
	base := int64(1000000)
	insertDev(t, db, base, mac, "rt1", StateOnline)
	// El cliente salta a rt2: CONNECTED en rt2 cierra el tramo y abre otro.
	insertRoam(t, db, base+10*60*1000, mac, "rt2", "connected")

	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 2 {
		t.Fatalf("len(intervals) = %d, want 2 (roam divide)", len(ivs))
	}
	if ivs[0].RouterID != "rt1" || ivs[1].RouterID != "rt2" {
		t.Fatalf("routers = [%s %s], want [rt1 rt2]", ivs[0].RouterID, ivs[1].RouterID)
	}
	if ivs[0].EndMs == nil || ivs[1].StartMs != base+10*60*1000 {
		t.Fatalf("corte de roam incorrecto: %+v / %+v", ivs[0], ivs[1])
	}
	if ivs[1].EndMs != nil {
		t.Fatalf("el segundo tramo debe quedar abierto: %+v", ivs[1])
	}
}

func TestIntervalsSameRouterOnlineIsNoop(t *testing.T) {
	db := openTestDB(t)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:04")
	insertDev(t, db, 1000, mac, "rt1", StateOnline)
	insertDev(t, db, 2000, mac, "rt1", StateOnline) // reconexión rápida: no-op
	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 1 {
		t.Fatalf("len(intervals) = %d, want 1 (mismo router no divide)", len(ivs))
	}
}

func TestRoamCountsAndPrune(t *testing.T) {
	db := openTestDB(t)
	now := time.Now().UnixMilli()
	old := now - 40*24*3600*1000
	m5 := macaddr.MustParse("AA:BB:CC:DD:EE:05")
	m6 := macaddr.MustParse("AA:BB:CC:DD:EE:06")
	// MAC flap: 5 connects recientes; MAC estable: 1 (no entra, HAVING > 1).
	for i := 0; i < 5; i++ {
		insertRoam(t, db, now-int64(i)*3600*1000, m5, "rt1", "connected")
	}
	insertRoam(t, db, now, m6, "rt1", "connected")
	insertRoam(t, db, old, m5, "rt1", "connected") // viejo: se poda

	rc, err := RoamCounts(db, now-24*3600*1000, 20)
	if err != nil {
		t.Fatalf("RoamCounts: %v", err)
	}
	if len(rc) != 1 || rc[0].Connects != 5 {
		t.Fatalf("RoamCounts = %+v, want 1 entrada con 5", rc)
	}
	n, err := CountConnects(context.Background(), db, m5, now-24*3600*1000)
	if err != nil || n != 5 {
		t.Fatalf("CountConnects = %d, %v; want 5", n, err)
	}

	cutoff := now - 30*24*3600*1000
	deleted, err := Prune(db, cutoff)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if deleted != 1 { // solo el roam viejo (device_events no tiene filas viejas)
		t.Fatalf("Prune deleted = %d, want 1", deleted)
	}
	rc, _ = RoamCounts(db, 0, 20)
	if len(rc) != 1 || rc[0].Connects != 5 {
		t.Fatalf("tras poda RoamCounts = %+v", rc)
	}
}

// #1493: un cliente online desde ANTES de la ventana no tiene eventos dentro
// de ella; su tramo debe entrar abierto en sinceMs (si no, el timeline sale
// vacío para casi todos los equipos fijos).
func TestIntervalsCarriesOpenSpanFromBeforeWindow(t *testing.T) {
	db := openTestDB(t)
	now := time.Now()
	mac := macaddr.MustParse("AA:BB:CC:00:00:01")
	// Se conectó hace 3 días y siguió online; la ventana es de 1 día.
	insertDev(t, db, now.Add(-72*time.Hour).UnixMilli(), mac, "gw", StateOnline)
	since := now.Add(-24 * time.Hour).UnixMilli()
	got, err := Intervals(context.Background(), db, mac, since)
	if err != nil {
		t.Fatalf("intervals: %v", err)
	}
	if len(got) != 1 || got[0].StartMs != since || got[0].EndMs != nil {
		t.Fatalf("tramos %+v, want uno abierto desde since", got)
	}
	// Y un offline dentro de la ventana lo cierra.
	off := now.Add(-2 * time.Hour).UnixMilli()
	insertDev(t, db, off, mac, "gw", StateOffline)
	got, _ = Intervals(context.Background(), db, mac, since)
	if len(got) != 1 || got[0].EndMs == nil || *got[0].EndMs != off {
		t.Fatalf("tramos tras offline %+v, want cerrado en %d", got, off)
	}
	// Si el último estado previo era offline, no se arrastra nada.
	mac2 := macaddr.MustParse("AA:BB:CC:00:00:02")
	insertDev(t, db, now.Add(-72*time.Hour).UnixMilli(), mac2, "gw", StateOffline)
	if got, _ := Intervals(context.Background(), db, mac2, since); len(got) != 0 {
		t.Fatalf("tramos %+v, want vacío (venía offline)", got)
	}
}

func TestBuildIntervalsPure(t *testing.T) {
	t.Run("roam divide tramo abierto", func(t *testing.T) {
		base := int64(1_000_000)
		devEv := []Event{{TsMs: base, RouterID: "ap-1", State: StateOnline}}
		roamEv := []Event{{TsMs: base + 10*60*1000, RouterID: "ap-2", State: "connected"}}

		ivs := BuildIntervals(devEv, roamEv, 0, "")
		if len(ivs) != 2 {
			t.Fatalf("esperaba 2 tramos tras el roam, obtuve %d: %+v", len(ivs), ivs)
		}
		if ivs[0].RouterID != "ap-1" || ivs[1].RouterID != "ap-2" {
			t.Fatalf("routers inesperados: %+v", ivs)
		}
		if ivs[0].EndMs == nil || *ivs[0].EndMs != base+10*60*1000 {
			t.Fatalf("el primer tramo debería cerrarse en el roam: %+v", ivs[0])
		}
		if ivs[1].StartMs != base+10*60*1000 || ivs[1].EndMs != nil {
			t.Fatalf("el segundo tramo debería abrirse en el roam y seguir abierto: %+v", ivs[1])
		}
	})

	t.Run("online en el mismo router no hace nada", func(t *testing.T) {
		devEv := []Event{
			{TsMs: 1000, RouterID: "ap-1", State: StateOnline},
			{TsMs: 2000, RouterID: "ap-1", State: StateOnline},
		}
		ivs := BuildIntervals(devEv, nil, 0, "")
		if len(ivs) != 1 || ivs[0].StartMs != 1000 || ivs[0].EndMs != nil {
			t.Fatalf("esperaba un único tramo abierto en ap-1, obtuve %+v", ivs)
		}
	})

	t.Run("offline cierra el tramo", func(t *testing.T) {
		devEv := []Event{
			{TsMs: 1000, RouterID: "ap-1", State: StateOnline},
			{TsMs: 5000, RouterID: "ap-1", State: StateOffline},
		}
		ivs := BuildIntervals(devEv, nil, 0, "")
		if len(ivs) != 1 || ivs[0].EndMs == nil || *ivs[0].EndMs != 5000 {
			t.Fatalf("esperaba un tramo cerrado en 5000, obtuve %+v", ivs)
		}
	})

	t.Run("openAt abre el primer tramo", func(t *testing.T) {
		devEv := []Event{{TsMs: 5000, RouterID: "ap-1", State: StateOffline}}
		ivs := BuildIntervals(devEv, nil, 1000, "ap-1")
		if len(ivs) != 1 {
			t.Fatalf("esperaba 1 tramo, obtuve %d: %+v", len(ivs), ivs)
		}
		if ivs[0].RouterID != "ap-1" || ivs[0].StartMs != 1000 || ivs[0].EndMs == nil || *ivs[0].EndMs != 5000 {
			t.Fatalf("tramo abierto desde openAt incorrecto: %+v", ivs[0])
		}
	})
}

// TestIntervalsConnectWithoutOnlineEnds: un CONNECTED del feed de roaming con
// el cliente offline para el poller abre un tramo que, si ningún online lo
// confirma, termina a los ConnectGraceMs en vez de quedar abierto para siempre.
func TestIntervalsConnectWithoutOnlineEnds(t *testing.T) {
	db := openTestDB(t)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:05")
	base := int64(1000000)
	insertDev(t, db, base, mac, "rt1", StateOffline)
	insertRoam(t, db, base+60*60*1000, mac, "rt2", "connected")

	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 1 || ivs[0].RouterID != "rt2" {
		t.Fatalf("tramos = %+v, esperaba uno en rt2", ivs)
	}
	start := base + 60*60*1000
	if ivs[0].StartMs != start || ivs[0].EndMs == nil || *ivs[0].EndMs != start+ConnectGraceMs {
		t.Fatalf("tramo sin confirmar = %+v, esperaba [%d, %d]", ivs[0], start, start+ConnectGraceMs)
	}
}

// TestIntervalsConnectConfirmedByOnline: el online del poller que llega tras
// el CONNECTED (va por detrás del feed) confirma el tramo, que conserva su
// inicio y queda abierto.
func TestIntervalsConnectConfirmedByOnline(t *testing.T) {
	db := openTestDB(t)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:06")
	base := int64(1000000)
	insertRoam(t, db, base, mac, "rt1", "connected")
	insertDev(t, db, base+90*1000, mac, "rt1", StateOnline)

	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 1 || ivs[0].RouterID != "rt1" || ivs[0].StartMs != base || ivs[0].EndMs != nil {
		t.Fatalf("tramos = %+v, esperaba uno abierto en rt1 desde %d", ivs, base)
	}
}

// TestIntervalsLateOnlineAfterGrace: un online posterior al plazo abre su
// propio tramo; el CONNECTED sin confirmar ya había terminado.
func TestIntervalsLateOnlineAfterGrace(t *testing.T) {
	db := openTestDB(t)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:07")
	base := int64(1000000)
	insertRoam(t, db, base, mac, "rt1", "connected")
	late := base + ConnectGraceMs + 60*1000
	insertDev(t, db, late, mac, "rt1", StateOnline)

	ivs, err := Intervals(context.Background(), db, mac, 0)
	if err != nil {
		t.Fatalf("Intervals: %v", err)
	}
	if len(ivs) != 2 || ivs[0].EndMs == nil || *ivs[0].EndMs != base+ConnectGraceMs || ivs[1].StartMs != late || ivs[1].EndMs != nil {
		t.Fatalf("tramos = %+v, esperaba [%d, %d] y uno abierto desde %d", ivs, base, base+ConnectGraceMs, late)
	}
}
