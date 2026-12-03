package identify

import (
	"context"
	"testing"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

func TestAwayStretches(t *testing.T) {
	base := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC).UnixMilli()
	hr := time.Hour.Milliseconds()
	min := time.Minute.Milliseconds()
	mac1 := macaddr.MustParse("02:00:00:00:00:01")
	mac2 := macaddr.MustParse("02:00:00:00:00:02")

	t.Run("ausencia de 7 horas da un tramo exacto", func(t *testing.T) {
		events := []deviceevents.Event{
			{TsMs: base, MAC: mac1, State: deviceevents.StateOnline},
			{TsMs: base + hr, MAC: mac1, State: deviceevents.StateOffline},
			{TsMs: base + 8*hr, MAC: mac1, State: deviceevents.StateOnline},
		}
		got := AwayStretches(events, base+10*hr)
		if len(got) != 1 {
			t.Fatalf("esperaba 1 ausencia, obtuve %d: %+v", len(got), got)
		}
		if got[0].StartMs != base+hr {
			t.Errorf("StartMs = %d, esperaba %d", got[0].StartMs, base+hr)
		}
		if got[0].EndMs == nil || *got[0].EndMs != base+8*hr {
			t.Errorf("EndMs = %v, esperaba %d", got[0].EndMs, base+8*hr)
		}
	})

	t.Run("hueco de 10 minutos no cuenta", func(t *testing.T) {
		events := []deviceevents.Event{
			{TsMs: base, MAC: mac1, State: deviceevents.StateOnline},
			{TsMs: base + hr, MAC: mac1, State: deviceevents.StateOffline},
			{TsMs: base + hr + 10*min, MAC: mac1, State: deviceevents.StateOnline},
		}
		got := AwayStretches(events, base+2*hr)
		if len(got) != 0 {
			t.Fatalf("esperaba 0 ausencias por hueco corto, obtuve %+v", got)
		}
	})

	t.Run("offline final sin vuelta deja EndMs nil", func(t *testing.T) {
		events := []deviceevents.Event{
			{TsMs: base, MAC: mac1, State: deviceevents.StateOnline},
			{TsMs: base + hr, MAC: mac1, State: deviceevents.StateOffline},
		}
		got := AwayStretches(events, base+3*hr)
		if len(got) != 1 {
			t.Fatalf("esperaba 1 ausencia en curso, obtuve %d: %+v", len(got), got)
		}
		if got[0].StartMs != base+hr || got[0].EndMs != nil {
			t.Fatalf("esperaba tramo abierto desde %d, obtuve %+v", base+hr, got[0])
		}
	})

	t.Run("traspaso entre dos MACs no genera ausencia", func(t *testing.T) {
		events := []deviceevents.Event{
			{TsMs: base, MAC: mac1, State: deviceevents.StateOnline},
			{TsMs: base + 2*hr, MAC: mac2, State: deviceevents.StateOnline},
			{TsMs: base + 2*hr + 2, MAC: mac1, State: deviceevents.StateOffline},
		}
		got := AwayStretches(events, base+5*hr)
		if len(got) != 0 {
			t.Fatalf("el traspaso entre MACs no debería generar ausencia, obtuve %+v", got)
		}
	})
}

func TestSummarize(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	hr := time.Hour.Milliseconds()
	min := time.Minute.Milliseconds()
	end1 := now - 2*hr
	end2 := now - hr

	t.Run("dos APs distintos es portable", func(t *testing.T) {
		ivs := []deviceevents.Interval{
			{RouterID: "ap-1", StartMs: now - 3*hr, EndMs: &end1},
			{RouterID: "ap-2", StartMs: end1, EndMs: nil},
		}
		mob, aps, leaves := Summarize(ivs, nil, now-3*hr, now, 3)
		if mob != MobilityPortable || aps != 2 || leaves {
			t.Fatalf("obtuve (%q, %d, %v), esperaba (%q, 2, false)", mob, aps, leaves, MobilityPortable)
		}
	})

	t.Run("un AP con 30 h de historial en flota de 3 APs es stationary", func(t *testing.T) {
		ivs := []deviceevents.Interval{
			{RouterID: "ap-1", StartMs: now - 30*hr, EndMs: nil},
		}
		mob, aps, leaves := Summarize(ivs, nil, now-30*hr, now, 3)
		if mob != MobilityStationary || aps != 1 || leaves {
			t.Fatalf("obtuve (%q, %d, %v), esperaba (%q, 1, false)", mob, aps, leaves, MobilityStationary)
		}
	})

	t.Run("un AP con 3 min de historial omite veredicto", func(t *testing.T) {
		ivs := []deviceevents.Interval{
			{RouterID: "ap-1", StartMs: now - 3*min, EndMs: nil},
		}
		mob, aps, _ := Summarize(ivs, nil, now-3*min, now, 3)
		if mob != "" || aps != 1 {
			t.Fatalf("obtuve (%q, %d), esperaba (\"\", 1)", mob, aps)
		}
	})

	t.Run("flota de un solo AP omite veredicto", func(t *testing.T) {
		ivs := []deviceevents.Interval{
			{RouterID: "ap-1", StartMs: now - 48*hr, EndMs: nil},
		}
		mob, aps, _ := Summarize(ivs, nil, now-48*hr, now, 1)
		if mob != "" || aps != 1 {
			t.Fatalf("obtuve (%q, %d), esperaba (\"\", 1)", mob, aps)
		}
	})

	t.Run("reconexión en el mismo AP cuenta como 1 AP", func(t *testing.T) {
		ivs := []deviceevents.Interval{
			{RouterID: "ap-1", StartMs: now - 4*hr, EndMs: &end1},
			{RouterID: "ap-1", StartMs: end2, EndMs: nil},
		}
		mob, aps, leaves := Summarize(ivs, []Stretch{{StartMs: end1, EndMs: &end2}}, now-48*hr, now, 3)
		if mob != MobilityStationary || aps != 1 || !leaves {
			t.Fatalf("obtuve (%q, %d, %v), esperaba (%q, 1, true)", mob, aps, leaves, MobilityStationary)
		}
	})
}

func TestUnionIntervals(t *testing.T) {
	p := func(v int64) *int64 { return &v }

	t.Run("dos intervalos solapados se funden en uno", func(t *testing.T) {
		got := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-1", StartMs: 1000, EndMs: p(3000)}},
			{{RouterID: "ap-1", StartMs: 2000, EndMs: p(5000)}},
		})
		if len(got) != 1 {
			t.Fatalf("esperaba 1 intervalo fundido, obtuve %d: %+v", len(got), got)
		}
		if got[0].StartMs != 1000 || got[0].EndMs == nil || *got[0].EndMs != 5000 {
			t.Fatalf("intervalo inesperado: %+v", got[0])
		}
	})

	t.Run("intervalos disjuntos se conservan", func(t *testing.T) {
		got := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-1", StartMs: 1000, EndMs: p(2000)}},
			{{RouterID: "ap-2", StartMs: 4000, EndMs: p(5000)}},
		})
		if len(got) != 2 {
			t.Fatalf("esperaba 2 intervalos disjuntos, obtuve %d: %+v", len(got), got)
		}
		if got[0].RouterID != "ap-1" || got[1].RouterID != "ap-2" {
			t.Fatalf("routers inesperados: %+v", got)
		}
	})

	t.Run("solape entre routers distintos recorta el anterior", func(t *testing.T) {
		got := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-1", StartMs: 1000, EndMs: p(3000)}},
			{{RouterID: "ap-2", StartMs: 2000, EndMs: p(5000)}},
		})
		if len(got) != 2 {
			t.Fatalf("esperaba 2 intervalos, obtuve %d: %+v", len(got), got)
		}
		if got[0].RouterID != "ap-1" || got[0].StartMs != 1000 || got[0].EndMs == nil || *got[0].EndMs != 2000 {
			t.Fatalf("primer intervalo inesperado: %+v", got[0])
		}
		if got[1].RouterID != "ap-2" || got[1].StartMs != 2000 || got[1].EndMs == nil || *got[1].EndMs != 5000 {
			t.Fatalf("segundo intervalo inesperado: %+v", got[1])
		}
	})

	t.Run("anidado en otro router conserva la cola del intervalo cerrado", func(t *testing.T) {
		got := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-1", StartMs: 1000, EndMs: p(10000)}},
			{{RouterID: "ap-2", StartMs: 2000, EndMs: p(3000)}},
		})
		if len(got) != 3 {
			t.Fatalf("esperaba 3 intervalos, obtuve %d: %+v", len(got), got)
		}
		if got[0].RouterID != "ap-1" || got[0].StartMs != 1000 || got[0].EndMs == nil || *got[0].EndMs != 2000 {
			t.Fatalf("cabeza inesperada: %+v", got[0])
		}
		if got[1].RouterID != "ap-2" || got[1].StartMs != 2000 || got[1].EndMs == nil || *got[1].EndMs != 3000 {
			t.Fatalf("tramo interno inesperado: %+v", got[1])
		}
		if got[2].RouterID != "ap-1" || got[2].StartMs != 3000 || got[2].EndMs == nil || *got[2].EndMs != 10000 {
			t.Fatalf("cola inesperada: %+v", got[2])
		}
	})

	t.Run("anidado en otro router conserva la cola del intervalo abierto", func(t *testing.T) {
		got := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-1", StartMs: 1000, EndMs: nil}},
			{{RouterID: "ap-2", StartMs: 2000, EndMs: p(3000)}},
		})
		if len(got) != 3 {
			t.Fatalf("esperaba 3 intervalos, obtuve %d: %+v", len(got), got)
		}
		if got[0].RouterID != "ap-1" || got[0].StartMs != 1000 || got[0].EndMs == nil || *got[0].EndMs != 2000 {
			t.Fatalf("cabeza inesperada: %+v", got[0])
		}
		if got[1].RouterID != "ap-2" || got[1].StartMs != 2000 || got[1].EndMs == nil || *got[1].EndMs != 3000 {
			t.Fatalf("tramo interno inesperado: %+v", got[1])
		}
		if got[2].RouterID != "ap-1" || got[2].StartMs != 3000 || got[2].EndMs != nil {
			t.Fatalf("cola abierta inesperada: %+v", got[2])
		}
	})

	t.Run("igual inicio desempata de forma determinista y conserva la cola", func(t *testing.T) {
		a := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-1", StartMs: 1000, EndMs: p(10000)}},
			{{RouterID: "ap-2", StartMs: 1000, EndMs: p(3000)}},
		})
		b := UnionIntervals([][]deviceevents.Interval{
			{{RouterID: "ap-2", StartMs: 1000, EndMs: p(3000)}},
			{{RouterID: "ap-1", StartMs: 1000, EndMs: p(10000)}},
		})
		if len(a) != 2 || len(b) != 2 {
			t.Fatalf("esperaba 2 intervalos en ambos órdenes, obtuve %+v y %+v", a, b)
		}
		for i := range a {
			if a[i].RouterID != b[i].RouterID || a[i].StartMs != b[i].StartMs || *a[i].EndMs != *b[i].EndMs {
				t.Fatalf("desempate no determinista en índice %d: %+v vs %+v", i, a[i], b[i])
			}
		}
		if a[0].RouterID != "ap-2" || *a[0].EndMs != 3000 || a[1].RouterID != "ap-1" || a[1].StartMs != 3000 || *a[1].EndMs != 10000 {
			t.Fatalf("resultado inesperado con igual inicio: %+v", a)
		}
	})
}

func TestLoadPresenceCombinesEarlierMAC(t *testing.T) {
	sqldb := openIdentifyDB(t)
	ctx := context.Background()

	var (
		oldMAC = macaddr.MustParse("02:00:00:00:00:20")
		newMAC = macaddr.MustParse("02:00:00:00:00:21")
	)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).UnixMilli()
	hr := time.Hour.Milliseconds()
	since := now - 7*24*hr
	handoff := now - 2*hr

	// La MAC anterior estuvo online en ap-1, se fue 5 h, volvió en ap-2 y rotó.
	events := []deviceevents.Event{
		{TsMs: now - 48*hr, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
		{TsMs: now - 24*hr, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOffline},
		{TsMs: now - 19*hr, MAC: oldMAC, RouterID: "ap-2", State: deviceevents.StateOnline},
		{TsMs: handoff + 2, MAC: oldMAC, RouterID: "ap-2", State: deviceevents.StateOffline},
		{TsMs: handoff, MAC: newMAC, RouterID: "ap-2", State: deviceevents.StateOnline},
	}
	for _, ev := range events {
		if err := deviceevents.Insert(sqldb, ev); err != nil {
			t.Fatalf("insertar evento: %v", err)
		}
	}

	got, err := LoadPresence(ctx, sqldb, []macaddr.MAC{newMAC}, oldMAC, handoff, since, now, 3)
	if err != nil {
		t.Fatalf("LoadPresence: %v", err)
	}
	if got.Status != StatusOK {
		t.Fatalf("estado = %q, esperaba %q", got.Status, StatusOK)
	}
	if got.Mobility != MobilityPortable || got.APs != 2 {
		t.Fatalf("movilidad = %q, APs = %d; esperaba portable y 2 APs", got.Mobility, got.APs)
	}
	if len(got.Away) != 1 || !got.LeavesPremises {
		t.Fatalf("esperaba 1 ausencia de la MAC anterior y LeavesPremises=true, obtuve %+v", got)
	}
}
