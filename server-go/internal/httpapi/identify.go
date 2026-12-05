// identify.go — evidencia para el diálogo «Identificar dispositivo»
// (GET /api/devices/{mac}/identify): MAC privada anterior, presencia con
// ausencias y dispositivos nombrados ausentes a las mismas horas.
package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/adapters"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
	"github.com/gnacho/netpulse/server-go/internal/identify"
)

type identifyResponse struct {
	MAC        macaddr.MAC       `json:"mac"`
	EarlierMAC identify.Earlier  `json:"earlierMac"`
	Presence   identify.Presence `json:"presence"`
	Overlap    identify.Overlap  `json:"overlap"`
}

// handleDeviceIdentify devuelve las tres secciones de evidencia para ayudar a
// identificar un cliente desconocido. Cada sección lleva su propio status.
// Con ?sections=presence (el detalle de cualquier cliente) no calcula los
// solapes, la parte cara: overlap vuelve como skipped.
func (s *server) handleDeviceIdentify(w http.ResponseWriter, r *http.Request) {
	mac, err := macaddr.Parse(r.PathValue("mac"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_mac")
		return
	}
	now := time.Now()
	nowMs := now.UnixMilli()

	if s.cfg.DemoMode {
		writeJSON(w, http.StatusOK, demoIdentify(mac, now))
		return
	}

	ctx := r.Context()
	snap := s.newIdentifySnapshot(ctx, nowMs)

	links, err := identify.LoadLinks(ctx, s.db.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error")
		return
	}
	canonical, aliases := identify.LinkSet(links, mac)

	dev, inSnap := snap.find(canonical, mac)
	if inSnap && strings.EqualFold(dev.Band, "cable") {
		writeJSON(w, http.StatusOK, identifyResponse{
			MAC: mac,
			EarlierMAC: identify.Earlier{
				Status:     identify.StatusNotApplicable,
				Candidates: []identify.EarlierCandidate{},
			},
			Presence: identify.Presence{
				Status:    identify.StatusWired,
				Intervals: []deviceevents.Interval{},
				Away:      []identify.Stretch{},
			},
			Overlap: identify.Overlap{
				Status:  identify.StatusInsufficient,
				Matches: []identify.OverlapMatch{},
			},
		})
		return
	}

	earlier, err := identify.LoadEarlier(ctx, s.db.DB, canonical, links, snap.online)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error")
		return
	}
	for i := range earlier.Candidates {
		name, source, ok := identify.LoadStoredName(ctx, s.db.DB, earlier.Candidates[i].MAC)
		if ok {
			earlier.Candidates[i].Name = name
			earlier.Candidates[i].NameSource = source
			earlier.Candidates[i].NameGenerated = identify.IsGeneratedName(name)
		}
	}

	earlierMAC := singleUnlinkedEarlier(earlier)

	firstSeenMs := dev.FirstSeenMs
	if firstSeenMs <= 0 {
		firstSeenMs = s.lookupFirstSeenMs(ctx, canonical)
	}

	sinceMs := now.Add(-s.identifyWindow()).UnixMilli()
	targetMACs := append([]macaddr.MAC{canonical}, aliases...)
	fleetAPs, err := identify.LoadWirelessAPs(ctx, s.db.DB, sinceMs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error")
		return
	}
	for id := range snap.wirelessAPs {
		fleetAPs[id] = true
	}
	presence, err := identify.LoadPresence(ctx, s.db.DB, targetMACs, earlierMAC, firstSeenMs, sinceMs, nowMs, fleetAPs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error")
		return
	}

	exclude := map[macaddr.MAC]bool{mac: true, canonical: true}
	for _, a := range aliases {
		exclude[a] = true
	}
	if earlierMAC.IsValid() {
		exclude[earlierMAC] = true
	}
	overlap := identify.Overlap{Status: identify.StatusSkipped, Matches: []identify.OverlapMatch{}}
	if r.URL.Query().Get("sections") != "presence" {
		overlap = identify.LoadOverlap(ctx, s.db.DB, presence.Away, links, exclude, snap.names, nowMs)
	}

	// La tira del diálogo cubre 7 días; las ausencias usadas en overlap pueden
	// venir de hasta OverlapWindow (14 días).
	presence.Intervals = clipIntervalsSince(presence.Intervals, now.Add(-7*24*time.Hour).UnixMilli())
	if presence.Status == identify.StatusOK && len(presence.Intervals) == 0 && len(presence.Away) == 0 {
		presence.Status = identify.StatusInsufficient
	}

	writeJSON(w, http.StatusOK, identifyResponse{
		MAC:        mac,
		EarlierMAC: earlier,
		Presence:   presence,
		Overlap:    overlap,
	})
}

type identifySnapshot struct {
	hasOv       bool
	byMAC       map[macaddr.MAC]adapters.Device
	wirelessAPs map[string]bool // routers con clientes WiFi en el snapshot
	online      func(macaddr.MAC) bool
	names       identify.NameLookup
}

func (snap *identifySnapshot) find(canonical, mac macaddr.MAC) (adapters.Device, bool) {
	if d, ok := snap.byMAC[canonical]; ok {
		return d, true
	}
	d, ok := snap.byMAC[mac]
	return d, ok
}

// newIdentifySnapshot prepara los lookups en memoria a partir de s.lastOv() y
// los respaldos acotados en BD cuando no hay snapshot o falta una MAC.
func (s *server) newIdentifySnapshot(ctx context.Context, nowMs int64) *identifySnapshot {
	var ov *adapters.Overview
	if s.lastOv != nil {
		ov = s.lastOv()
	}

	snap := &identifySnapshot{
		hasOv: ov != nil,
		byMAC: map[macaddr.MAC]adapters.Device{},
	}

	if ov != nil {
		apSet := map[string]bool{}
		for _, d := range ov.Devices {
			// Los adaptadores aún usan MAC en texto.
			if m, err := macaddr.Parse(d.MAC); err == nil {
				snap.byMAC[m] = d
			}
			for _, rawAlias := range d.AliasMacs {
				if a, err := macaddr.Parse(rawAlias); err == nil {
					if _, exists := snap.byMAC[a]; !exists {
						snap.byMAC[a] = d
					}
				}
			}
			if d.RouterID != "" && isWirelessBand(d.Band) {
				apSet[d.RouterID] = true
			}
		}
		snap.wirelessAPs = apSet
		snap.online = func(m macaddr.MAC) bool {
			d, ok := snap.byMAC[m]
			return ok && d.Online
		}
	} else {
		// Sin snapshot aún: consideramos online si last_seen es más reciente
		// que max(2 × intervalo de poll, 90 s).
		pollSec := 30
		if s.cfg != nil && s.cfg.PollIntervalSec > 0 {
			pollSec = s.cfg.PollIntervalSec
		}
		cutoffMs := nowMs - max(int64(pollSec)*2*1000, 90_000)
		snap.online = func(m macaddr.MAC) bool {
			var lastSeen int64
			err := s.db.QueryRowContext(ctx,
				`SELECT last_seen FROM device_seen WHERE mac = ?`, m,
			).Scan(&lastSeen)
			return err == nil && lastSeen >= cutoffMs
		}
	}

	type cachedName struct {
		name   string
		source string
		ok     bool
	}
	fallbackCache := map[macaddr.MAC]cachedName{}
	fallbackQueries := 0

	snap.names = func(lookupCtx context.Context, m macaddr.MAC) (string, string, bool) {
		if !m.IsValid() {
			return "", "", false
		}
		if snap.hasOv {
			if d, ok := snap.byMAC[m]; ok {
				if d.NameSource != "" && d.Name != "" {
					if parsed, err := macaddr.Parse(d.Name); err != nil || parsed != m {
						return d.Name, d.NameSource, true
					}
				}
			}
		}
		if c, ok := fallbackCache[m]; ok {
			return c.name, c.source, c.ok
		}
		if fallbackQueries >= identify.MaxCandidates || lookupCtx.Err() != nil {
			return "", "", false
		}
		fallbackQueries++
		name, source, ok := identify.LoadStoredName(lookupCtx, s.db.DB, m)
		if lookupCtx.Err() == nil {
			fallbackCache[m] = cachedName{name: name, source: source, ok: ok}
		}
		return name, source, ok
	}

	return snap
}

func (s *server) lookupFirstSeenMs(ctx context.Context, mac macaddr.MAC) int64 {
	var firstSeen int64
	err := s.db.QueryRowContext(ctx,
		`SELECT first_seen FROM device_seen WHERE mac = ?`, mac,
	).Scan(&firstSeen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0
	}
	return firstSeen
}

// identifyWindow devuelve la ventana efectiva de historial para /identify:
// OverlapWindow (14 días) acotada por la retención configurada si es menor.
func (s *server) identifyWindow() time.Duration {
	window := identify.OverlapWindow
	if HistoryLimitEnabled(s.db.DB) {
		if days := s.presenceRetentionDays(); days > 0 {
			if ret := time.Duration(days) * 24 * time.Hour; ret < window {
				window = ret
			}
		}
	}
	return window
}

// singleUnlinkedEarlier devuelve la única candidata no enlazada cuando
// earlier tiene estado ok; si no hay o hay más de una, devuelve el valor cero.
func singleUnlinkedEarlier(e identify.Earlier) macaddr.MAC {
	if e.Status != identify.StatusOK {
		return macaddr.MAC{}
	}
	var found macaddr.MAC
	for _, c := range e.Candidates {
		if c.Linked {
			continue
		}
		if found.IsValid() {
			return macaddr.MAC{}
		}
		found = c.MAC
	}
	return found
}

func isWirelessBand(band string) bool {
	return band != "" && !strings.EqualFold(band, "cable") && band != "—"
}

func clipIntervalsSince(ivs []deviceevents.Interval, sinceMs int64) []deviceevents.Interval {
	out := make([]deviceevents.Interval, 0, len(ivs))
	for _, iv := range ivs {
		if iv.EndMs != nil && *iv.EndMs <= sinceMs {
			continue
		}
		if iv.StartMs < sinceMs {
			iv.StartMs = sinceMs
		}
		out = append(out, iv)
	}
	return out
}

// demoIdentify devuelve una muestra sintética determinista para el modo demo
// con todas las secciones en status "ok".
func demoIdentify(mac macaddr.MAC, now time.Time) identifyResponse {
	h := 0
	for _, c := range mac.String() {
		h = (h*31 + int(c)) % 200
	}
	octet := 1 + h
	earlierMAC := macaddr.From6([6]byte{0x06, 0, 0, 0, 0, byte(octet)})
	if earlierMAC == mac {
		earlierMAC = macaddr.From6([6]byte{0x06, 0, 0, 0, 0, byte((octet % 200) + 1)})
	}

	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	twoDaysAgo := dayStart.Add(-48 * time.Hour)
	yesterday := dayStart.Add(-24 * time.Hour)
	handoff := yesterday.Add(20 * time.Hour).UnixMilli()

	at := func(d time.Time, hr, min int) int64 {
		return d.Add(time.Duration(hr)*time.Hour + time.Duration(min)*time.Minute).UnixMilli()
	}
	ptr := func(v int64) *int64 { return &v }

	away1Start, away1End := at(twoDaysAgo, 8, 45), at(twoDaysAgo, 16, 20)
	away2Start, away2End := at(yesterday, 9, 10), at(yesterday, 17, 5)

	intervals := []deviceevents.Interval{
		{RouterID: "ap-1", StartMs: at(twoDaysAgo, 0, 0), EndMs: ptr(away1Start)},
		{RouterID: "ap-2", StartMs: away1End, EndMs: ptr(away2Start)},
		{RouterID: "ap-1", StartMs: away2End, EndMs: ptr(handoff)},
		{RouterID: "ap-1", StartMs: handoff, EndMs: nil},
	}

	return identifyResponse{
		MAC: mac,
		EarlierMAC: identify.Earlier{
			Status: identify.StatusOK,
			Candidates: []identify.EarlierCandidate{
				{
					MAC:         earlierMAC,
					FirstSeenMs: dayStart.Add(-14 * 24 * time.Hour).UnixMilli(),
					LastSeenMs:  handoff + 2,
					RouterID:    "ap-1",
					Linked:      false,
					Name:        "Tablet",
					NameSource:  "known_mac",
				},
			},
		},
		Presence: identify.Presence{
			Status:    identify.StatusOK,
			Intervals: intervals,
			Away: []identify.Stretch{
				{StartMs: away1Start, EndMs: ptr(away1End)},
				{StartMs: away2Start, EndMs: ptr(away2End)},
			},
			Mobility:       identify.MobilityPortable,
			APs:            2,
			LeavesPremises: true,
		},
		Overlap: identify.Overlap{
			Status:  identify.StatusOK,
			Counted: 2,
			Dropped: 0,
			Matches: []identify.OverlapMatch{
				{
					MAC:        macaddr.MustParse("02:00:00:00:00:A1"),
					Name:       "Phone",
					NameSource: "known_mac",
					Matched:    2,
					Counted:    2,
				},
				{
					MAC:        macaddr.MustParse("02:00:00:00:00:A2"),
					Name:       "Laptop",
					NameSource: "dhcp",
					Matched:    2,
					Counted:    2,
				},
			},
		},
	}
}
