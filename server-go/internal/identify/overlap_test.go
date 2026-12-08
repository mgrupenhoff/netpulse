package identify

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

func TestScoreOverlap(t *testing.T) {
	loc := time.UTC
	mkStretch := func(day, startH, endH int) Stretch {
		s := time.Date(2026, 12, day, startH, 0, 0, 0, loc).UnixMilli()
		e := time.Date(2026, 12, day, endH, 0, 0, 0, loc).UnixMilli()
		return Stretch{StartMs: s, EndMs: &e}
	}
	threeDays := []Stretch{
		mkStretch(1, 8, 16),
		mkStretch(2, 9, 17),
		mkStretch(3, 8, 15),
	}
	alwaysAway := func(macaddr.MAC, int) bool { return true }
	neverAway := func(macaddr.MAC, int) bool { return false }
	noExclude := map[macaddr.MAC]bool{}
	macAA := macaddr.MustParse("02:00:00:00:00:AA")
	macBB := macaddr.MustParse("02:00:00:00:00:BB")
	mac01 := macaddr.MustParse("02:00:00:00:00:01")

	bg := context.Background()

	t.Run("compañero real", func(t *testing.T) {
		near := [][]macaddr.MAC{
			{macAA},
			{macAA},
			{macAA},
		}
		names := func(_ context.Context, mac macaddr.MAC) (string, string, bool) {
			if mac == macAA {
				return "Phone", "known_mac", true
			}
			return "", "", false
		}
		got := ScoreOverlap(bg, threeDays, near, make([]bool, 3), noExclude, alwaysAway, names, loc)
		if got.Status != StatusOK {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusOK)
		}
		if len(got.Matches) != 1 || got.Matches[0].Matched != 3 || got.Matches[0].Counted != 3 {
			t.Fatalf("coincidencia inesperada: %+v", got.Matches)
		}
		if got.Matches[0].MAC != macAA || got.Matches[0].Name != "Phone" {
			t.Fatalf("datos del compañero inesperados: %+v", got.Matches[0])
		}
	})

	t.Run("dispositivo que parpadea", func(t *testing.T) {
		near := [][]macaddr.MAC{
			{macBB},
			{macBB},
			{macBB},
		}
		names := func(context.Context, macaddr.MAC) (string, string, bool) { return "Flapper", "dhcp", true }
		got := ScoreOverlap(bg, threeDays, near, make([]bool, 3), noExclude, neverAway, names, loc)
		if got.Status != StatusOK {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusOK)
		}
		if len(got.Matches) != 0 {
			t.Fatalf("un dispositivo que parpadea no debe puntuar, obtuve %+v", got.Matches)
		}
	})

	t.Run("éxodo de oficina", func(t *testing.T) {
		near := [][]macaddr.MAC{
			{macAA},
			{macAA},
			{macAA},
		}
		crowded := []bool{true, true, true}
		names := func(context.Context, macaddr.MAC) (string, string, bool) { return "Laptop", "dhcp", true }
		got := ScoreOverlap(bg, threeDays, near, crowded, noExclude, alwaysAway, names, loc)
		if got.Status != StatusCrowded {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusCrowded)
		}
		if got.Dropped != 3 {
			t.Fatalf("Dropped = %d, esperaba 3", got.Dropped)
		}
		if len(got.Matches) != 0 {
			t.Fatalf("esperaba sin coincidencias en crowded, obtuve %+v", got.Matches)
		}
	})

	t.Run("un solo día", func(t *testing.T) {
		sameDay := []Stretch{
			mkStretch(1, 8, 10),
			mkStretch(1, 14, 16),
		}
		near := [][]macaddr.MAC{
			{macAA},
			{macAA},
		}
		names := func(context.Context, macaddr.MAC) (string, string, bool) { return "Phone", "dhcp", true }
		got := ScoreOverlap(bg, sameDay, near, make([]bool, 2), noExclude, alwaysAway, names, loc)
		if got.Status != StatusOK || len(got.Matches) != 0 {
			t.Fatalf("coincidir solo un día no debe puntuar, obtuve %+v", got)
		}
	})

	t.Run("excluye las MACs propias", func(t *testing.T) {
		near := [][]macaddr.MAC{
			{mac01},
			{mac01},
			{mac01},
		}
		exclude := map[macaddr.MAC]bool{mac01: true}
		names := func(context.Context, macaddr.MAC) (string, string, bool) { return "Self", "manual", true }
		got := ScoreOverlap(bg, threeDays, near, make([]bool, 3), exclude, alwaysAway, names, loc)
		if got.Status != StatusOK || len(got.Matches) != 0 {
			t.Fatalf("las MACs excluidas no deben aparecer, obtuve %+v", got)
		}
	})

	t.Run("sin nombre", func(t *testing.T) {
		near := [][]macaddr.MAC{
			{macAA},
			{macAA},
			{macAA},
		}
		names := func(context.Context, macaddr.MAC) (string, string, bool) { return "", "", false }
		got := ScoreOverlap(bg, threeDays, near, make([]bool, 3), noExclude, alwaysAway, names, loc)
		if got.Status != StatusOK || len(got.Matches) != 0 {
			t.Fatalf("dispositivos sin nombre no deben puntuar, obtuve %+v", got)
		}
	})

	t.Run("lleva la fuente del nombre", func(t *testing.T) {
		near := [][]macaddr.MAC{
			{macAA},
			{macAA},
			{macAA},
		}
		names := func(context.Context, macaddr.MAC) (string, string, bool) { return "iPhone", "dhcp", true }
		got := ScoreOverlap(bg, threeDays, near, make([]bool, 3), noExclude, alwaysAway, names, loc)
		if len(got.Matches) != 1 || got.Matches[0].NameSource != "dhcp" {
			t.Fatalf("esperaba NameSource=\"dhcp\", obtuve %+v", got.Matches)
		}
	})

	t.Run("top 3", func(t *testing.T) {
		fiveDays := []Stretch{
			mkStretch(1, 8, 16),
			mkStretch(2, 8, 16),
			mkStretch(3, 8, 16),
			mkStretch(4, 8, 16),
			mkStretch(5, 8, 16),
		}
		// 5 candidatas con 5, 4, 3, 2 y 2 coincidencias.
		cands := []macaddr.MAC{
			macaddr.MustParse("02:00:00:00:00:A1"), // 2
			macaddr.MustParse("02:00:00:00:00:A2"), // 5
			macaddr.MustParse("02:00:00:00:00:A3"), // 3
			macaddr.MustParse("02:00:00:00:00:A4"), // 4
			macaddr.MustParse("02:00:00:00:00:A5"), // 2
		}
		near := [][]macaddr.MAC{
			{cands[0], cands[1], cands[2], cands[3], cands[4]},
			{cands[0], cands[1], cands[2], cands[3], cands[4]},
			{cands[1], cands[2], cands[3]},
			{cands[1], cands[3]},
			{cands[1]},
		}
		names := func(_ context.Context, mac macaddr.MAC) (string, string, bool) {
			return fmt.Sprintf("dev-%02X", mac.As6()[5]), "dhcp", true
		}
		got := ScoreOverlap(bg, fiveDays, near, make([]bool, 5), noExclude, alwaysAway, names, loc)
		if got.Status != StatusOK {
			t.Fatalf("estado = %q, esperaba %q", got.Status, StatusOK)
		}
		if len(got.Matches) != 3 {
			t.Fatalf("esperaba top 3, obtuve %d: %+v", len(got.Matches), got.Matches)
		}
		if got.Matches[0].MAC != cands[1] || got.Matches[1].MAC != cands[3] || got.Matches[2].MAC != cands[2] {
			t.Fatalf("orden top 3 inesperado: %+v", got.Matches)
		}
	})
}

func TestLoadOverlapBudget(t *testing.T) {
	sqldb := openIdentifyDB(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).UnixMilli()
	e1 := now - (30 * time.Hour).Milliseconds()
	e2 := now - (6 * time.Hour).Milliseconds()
	stretches := []Stretch{
		{StartMs: e1 - (5 * time.Hour).Milliseconds(), EndMs: &e1},
		{StartMs: e2 - (5 * time.Hour).Milliseconds(), EndMs: &e2},
	}

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	got := LoadOverlap(ctx, sqldb, stretches, nil, nil, nil, now)
	if got.Status != StatusSkipped {
		t.Fatalf("con contexto caducado esperaba %q, obtuve %q", StatusSkipped, got.Status)
	}
	if len(got.Matches) != 0 {
		t.Fatalf("con contexto caducado esperaba sin coincidencias, obtuve %+v", got.Matches)
	}
}

func TestLoadOverlap(t *testing.T) {
	sqldb := openIdentifyDB(t)
	ctx := context.Background()

	var (
		targetMAC      = macaddr.MustParse("02:00:00:00:00:01")
		companionMAC   = macaddr.MustParse("02:00:00:00:00:AA")
		companionAlias = macaddr.MustParse("02:00:00:00:00:AC")
		flapperMAC     = macaddr.MustParse("02:00:00:00:00:BB")
		flapperAlias   = macaddr.MustParse("02:00:00:00:00:BC")
	)

	// Tres ausencias en tres días locales distintos: dos limpias y una con multitud.
	loc := time.Local
	day := func(d, h int) int64 {
		return time.Date(2026, 12, d, h, 0, 0, 0, loc).UnixMilli()
	}
	now := day(4, 12)
	s1End := day(1, 16)
	s2End := day(2, 16)
	s3End := day(3, 16)
	stretches := []Stretch{
		{StartMs: day(1, 8), EndMs: &s1End},
		{StartMs: day(2, 8), EndMs: &s2End},
		{StartMs: day(3, 8), EndMs: &s3End},
	}

	insert := func(ts int64, mac macaddr.MAC, state string) {
		t.Helper()
		if err := deviceevents.Insert(sqldb, deviceevents.Event{
			TsMs: ts, MAC: mac, RouterID: "ap-1", State: state,
		}); err != nil {
			t.Fatalf("insertar evento (%s %s): %v", mac, state, err)
		}
	}

	// Compañero real con alias enlazada: sale con una MAC y vuelve con la otra
	// para ejercitar intersectFolded, buildCanonMembers y candidateStayedAway multi-MAC.
	for i, s := range stretches {
		insert(s.StartMs, targetMAC, deviceevents.StateOffline)
		insert(*s.EndMs, targetMAC, deviceevents.StateOnline)

		depMAC, retMAC := companionAlias, companionMAC
		if i%2 == 1 {
			depMAC, retMAC = companionMAC, companionAlias
		}
		insert(s.StartMs+90_000, depMAC, deviceevents.StateOffline)
		insert(*s.EndMs-60_000, retMAC, deviceevents.StateOnline)

		// Dispositivo que parpadea: su alias vuelve online en medio de la ausencia.
		insert(s.StartMs+30_000, flapperMAC, deviceevents.StateOffline)
		insert(s.StartMs+(2*time.Hour).Milliseconds(), flapperAlias, deviceevents.StateOnline)
		insert(s.StartMs+(3*time.Hour).Milliseconds(), flapperAlias, deviceevents.StateOffline)
		insert(*s.EndMs-30_000, flapperMAC, deviceevents.StateOnline)
	}

	// 12 MACs adicionales se desconectan en la tercera salida → supera el suelo (10).
	for i := 0; i < 12; i++ {
		mac := macaddr.MustParse(fmt.Sprintf("02:00:00:00:01:%02X", i))
		insert(stretches[2].StartMs+int64(i)*1000, mac, deviceevents.StateOffline)
	}

	links := map[macaddr.MAC]macaddr.MAC{
		companionAlias: companionMAC,
		flapperAlias:   flapperMAC,
	}
	sawBudgetDeadline := false
	names := func(lookupCtx context.Context, mac macaddr.MAC) (string, string, bool) {
		if _, ok := lookupCtx.Deadline(); ok {
			sawBudgetDeadline = true
		}
		switch mac {
		case companionMAC:
			return "Phone", "known_mac", true
		case flapperMAC:
			return "Flapper", "dhcp", true
		default:
			return "", "", false
		}
	}
	exclude := map[macaddr.MAC]bool{targetMAC: true}

	got := LoadOverlap(ctx, sqldb, stretches, links, exclude, names, now)
	if !sawBudgetDeadline {
		t.Fatalf("NameLookup debería recibir el contexto acotado por OverlapBudget")
	}
	if got.Status != StatusOK {
		t.Fatalf("estado = %q, esperaba %q (%+v)", got.Status, StatusOK, got)
	}
	if got.Dropped != 1 {
		t.Fatalf("Dropped = %d, esperaba 1", got.Dropped)
	}
	if got.Counted != 2 {
		t.Fatalf("Counted = %d, esperaba 2", got.Counted)
	}
	if len(got.Matches) != 1 || got.Matches[0].MAC != companionMAC {
		t.Fatalf("esperaba solo al compañero %s, obtuve %+v", companionMAC, got.Matches)
	}
	if got.Matches[0].Matched != 2 || got.Matches[0].Counted != 2 {
		t.Fatalf("puntuación inesperada: %+v", got.Matches[0])
	}
}
