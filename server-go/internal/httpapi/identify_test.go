package httpapi_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/adapters"
	"github.com/gnacho/netpulse/server-go/internal/auth"
	"github.com/gnacho/netpulse/server-go/internal/config"
	"github.com/gnacho/netpulse/server-go/internal/db"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
	"github.com/gnacho/netpulse/server-go/internal/httpapi"
	"github.com/gnacho/netpulse/server-go/internal/identify"
	"github.com/gnacho/netpulse/server-go/internal/sse"
)

type identifyTestServer struct {
	*httptest.Server
	db     *db.DB
	cookie string
}

type identifyBody struct {
	MAC        macaddr.MAC       `json:"mac"`
	EarlierMAC identify.Earlier  `json:"earlierMac"`
	Presence   identify.Presence `json:"presence"`
	Overlap    identify.Overlap  `json:"overlap"`
}

func makeIdentifyTestServer(t *testing.T, demoMode bool, lastOv func() *adapters.Overview) *identifyTestServer {
	t.Helper()
	dataDir := t.TempDir()
	demo := "0"
	if demoMode {
		demo = "1"
	}
	cfg, err := config.Load(map[string]string{
		"AUTH_USER": "admin", "AUTH_PASS": "test123456",
		"DEMO_MODE": demo, "DATA_DIR": dataDir, "NODE_ENV": "test",
	}, dataDir)
	if err != nil {
		t.Fatalf("cargar config: %v", err)
	}
	d, err := db.Open(dataDir)
	if err != nil {
		t.Fatalf("abrir DB: %v", err)
	}
	secret, err := auth.EnsureSessionSecret(d, cfg)
	if err != nil {
		t.Fatalf("session secret: %v", err)
	}
	if err := auth.EnsureUsers(d, cfg); err != nil {
		t.Fatalf("usuarios: %v", err)
	}
	hub := sse.NewHub(d, cfg.MaxSSEClients, func() any { return nil })
	handler := httpapi.NewHandler(httpapi.Deps{
		Config:       cfg,
		DB:           d,
		Adapter:      adapters.NewDemo(),
		Hub:          hub,
		Secret:       secret,
		Agents:       adapters.NewAgentRegistry(0),
		LastOverview: lastOv,
		Started:      time.Now(),
	})
	srv := httptest.NewServer(handler)
	status, cookie, _ := loginCookie(t, srv.URL, "admin", "test123456")
	if status != http.StatusNoContent {
		t.Fatalf("login devolvió %d, esperaba 204", status)
	}
	t.Cleanup(func() {
		srv.Close()
		d.Close()
	})
	return &identifyTestServer{Server: srv, db: d, cookie: cookie}
}

func TestHandleIdentifyInvalidMAC(t *testing.T) {
	ts := makeIdentifyTestServer(t, false, nil)
	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/no-es-mac/identify", ts.cookie, "")
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("MAC inválida devolvió %d, esperaba 400", resp.StatusCode)
	}
}

func TestHandleIdentifyDemo(t *testing.T) {
	ts := makeIdentifyTestServer(t, true, nil)
	mac := macaddr.MustParse("02:00:00:00:00:01")
	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+mac.String()+"/identify", ts.cookie, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("demo devolvió %d, esperaba 200", resp.StatusCode)
	}
	var body identifyBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decodificar respuesta demo: %v", err)
	}
	if body.MAC != mac {
		t.Errorf("mac = %q, esperaba %q", body.MAC, mac)
	}
	if body.EarlierMAC.Status != identify.StatusOK || len(body.EarlierMAC.Candidates) != 1 {
		t.Errorf("earlierMac inesperado en demo: %+v", body.EarlierMAC)
	}
	if body.EarlierMAC.Candidates[0].Name == "" || body.EarlierMAC.Candidates[0].NameSource == "" {
		t.Errorf("demo debería incluir nombre y fuente en la candidata anterior: %+v", body.EarlierMAC.Candidates[0])
	}
	if body.Presence.Status != identify.StatusOK || len(body.Presence.Away) != 2 {
		t.Errorf("presence inesperado en demo: %+v", body.Presence)
	}
	if body.Overlap.Status != identify.StatusOK || len(body.Overlap.Matches) != 2 {
		t.Errorf("overlap inesperado en demo: %+v", body.Overlap)
	}
}

func TestHandleIdentifyLive(t *testing.T) {
	var (
		oldMAC       = macaddr.MustParse("02:00:00:00:00:10")
		newMAC       = macaddr.MustParse("02:00:00:00:00:11")
		companionMAC = macaddr.MustParse("00:11:22:33:44:55")
		ghostMAC     = macaddr.MustParse("00:11:22:33:44:56")
	)
	ov := &adapters.Overview{
		Devices: []adapters.Device{
			{MAC: newMAC.String(), RouterID: "ap-1", Band: "5 GHz", Online: true},
			{MAC: companionMAC.String(), Name: "Tablet", NameSource: "known_mac", RouterID: "ap-2", Band: "5 GHz", Online: true},
			// Fila fantasma offline sin nombre en snapshot: debe respaldarse en known_macs.
			{MAC: ghostMAC.String(), Name: ghostMAC.String(), RouterID: "ap-2", Band: "5 GHz", Online: false},
		},
	}
	ts := makeIdentifyTestServer(t, false, func() *adapters.Overview { return ov })

	now := time.Now().UnixMilli()
	hr := time.Hour.Milliseconds()
	oldFirst := now - 72*hr
	away1Start, away1End := now-56*hr, now-50*hr
	away2Start, away2End := now-26*hr, now-20*hr
	handoff := now - 2*hr
	oldLast := handoff + 2 // 2 ms después del relevo

	if _, err := ts.db.Exec(
		`INSERT INTO device_seen (mac, first_seen, last_seen) VALUES (?, ?, ?), (?, ?, ?)`,
		oldMAC, oldFirst, oldLast,
		newMAC, handoff, now,
	); err != nil {
		t.Fatalf("insertar device_seen: %v", err)
	}
	if _, err := ts.db.Exec(
		`INSERT INTO known_macs (mac, name, created_at) VALUES (?, 'Phone', 0), (?, 'Speaker', 0)`,
		oldMAC, ghostMAC,
	); err != nil {
		t.Fatalf("insertar known_macs: %v", err)
	}
	events := []deviceevents.Event{
		{TsMs: oldFirst, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
		{TsMs: away1Start, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOffline},
		{TsMs: away1End, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
		{TsMs: away2Start, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOffline},
		{TsMs: away2End, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
		{TsMs: oldLast, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOffline},
		{TsMs: handoff, MAC: newMAC, RouterID: "ap-1", State: deviceevents.StateOnline},

		// Compañero en snapshot y compañero fantasma con nombre en known_macs.
		{TsMs: away1Start + 60_000, MAC: companionMAC, RouterID: "ap-2", State: deviceevents.StateOffline},
		{TsMs: away1End - 60_000, MAC: companionMAC, RouterID: "ap-2", State: deviceevents.StateOnline},
		{TsMs: away2Start + 60_000, MAC: companionMAC, RouterID: "ap-2", State: deviceevents.StateOffline},
		{TsMs: away2End - 60_000, MAC: companionMAC, RouterID: "ap-2", State: deviceevents.StateOnline},

		{TsMs: away1Start + 90_000, MAC: ghostMAC, RouterID: "ap-2", State: deviceevents.StateOffline},
		{TsMs: away1End - 90_000, MAC: ghostMAC, RouterID: "ap-2", State: deviceevents.StateOnline},
		{TsMs: away2Start + 90_000, MAC: ghostMAC, RouterID: "ap-2", State: deviceevents.StateOffline},
		{TsMs: away2End - 90_000, MAC: ghostMAC, RouterID: "ap-2", State: deviceevents.StateOnline},
	}
	for _, ev := range events {
		if err := deviceevents.Insert(ts.db.DB, ev); err != nil {
			t.Fatalf("insertar evento: %v", err)
		}
	}

	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+newMAC.String()+"/identify", ts.cookie, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("live devolvió %d, esperaba 200", resp.StatusCode)
	}
	var body identifyBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decodificar respuesta live: %v", err)
	}
	if body.EarlierMAC.Status != identify.StatusOK {
		t.Fatalf("earlierMac.status = %q, esperaba %q", body.EarlierMAC.Status, identify.StatusOK)
	}
	if len(body.EarlierMAC.Candidates) != 1 || body.EarlierMAC.Candidates[0].MAC != oldMAC {
		t.Fatalf("candidatas inesperadas: %+v", body.EarlierMAC.Candidates)
	}
	cand := body.EarlierMAC.Candidates[0]
	if cand.Name != "Phone" || cand.NameSource != "known_mac" || cand.NameGenerated {
		t.Fatalf("nombre de la candidata anterior inesperado: %+v", cand)
	}
	if body.Presence.Status != identify.StatusOK {
		t.Fatalf("presence.status = %q, esperaba %q", body.Presence.Status, identify.StatusOK)
	}
	hasEarlierHistory := false
	for _, iv := range body.Presence.Intervals {
		if iv.StartMs < handoff {
			hasEarlierHistory = true
			break
		}
	}
	if !hasEarlierHistory {
		t.Fatalf("los intervalos de presencia deberían incluir el historial previo al relevo: %+v", body.Presence.Intervals)
	}
	if body.Overlap.Status != identify.StatusOK {
		t.Fatalf("overlap.status = %q, esperaba %q (%+v)", body.Overlap.Status, identify.StatusOK, body.Overlap)
	}
	if body.Overlap.Counted != 2 || len(body.Overlap.Matches) != 2 {
		t.Fatalf("overlap inesperado: %+v", body.Overlap)
	}
	gotByMAC := map[macaddr.MAC]identify.OverlapMatch{}
	for _, m := range body.Overlap.Matches {
		gotByMAC[m.MAC] = m
	}
	if m, ok := gotByMAC[companionMAC]; !ok || m.Name != "Tablet" || m.NameSource != "known_mac" || m.Matched != 2 {
		t.Fatalf("faltó el compañero del snapshot en overlap: %+v", body.Overlap.Matches)
	}
	if m, ok := gotByMAC[ghostMAC]; !ok || m.Name != "Speaker" || m.NameSource != "known_mac" || m.Matched != 2 {
		t.Fatalf("faltó el respaldo en known_macs para el compañero fantasma: %+v", body.Overlap.Matches)
	}

	// ?sections=presence (detalle del dispositivo): la misma presencia, con el
	// historial de la MAC anterior, y sin calcular solapes.
	resp = deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+newMAC.String()+"/identify?sections=presence", ts.cookie, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sections=presence devolvió %d, esperaba 200", resp.StatusCode)
	}
	var presenceOnly identifyBody
	if err := json.NewDecoder(resp.Body).Decode(&presenceOnly); err != nil {
		t.Fatalf("decodificar respuesta sections=presence: %v", err)
	}
	if !reflect.DeepEqual(presenceOnly.Presence, body.Presence) {
		t.Fatalf("sections=presence cambió la presencia:\n%+v\nesperaba\n%+v", presenceOnly.Presence, body.Presence)
	}
	if presenceOnly.Overlap.Status != identify.StatusSkipped || len(presenceOnly.Overlap.Matches) != 0 {
		t.Fatalf("sections=presence no debería calcular solapes: %+v", presenceOnly.Overlap)
	}
}

func TestHandleIdentifyWired(t *testing.T) {
	// Incluso con MAC localmente administrada (p. ej. VM cableada), earlierMac es not_applicable.
	wiredMAC := macaddr.MustParse("02:00:00:00:00:66")
	ov := &adapters.Overview{
		Devices: []adapters.Device{
			{MAC: wiredMAC.String(), RouterID: "ap-1", Band: "cable", Online: true},
		},
	}
	ts := makeIdentifyTestServer(t, false, func() *adapters.Overview { return ov })

	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+wiredMAC.String()+"/identify", ts.cookie, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wired devolvió %d, esperaba 200", resp.StatusCode)
	}
	var body identifyBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decodificar respuesta wired: %v", err)
	}
	if body.EarlierMAC.Status != identify.StatusNotApplicable {
		t.Fatalf("earlierMac.status = %q, esperaba %q", body.EarlierMAC.Status, identify.StatusNotApplicable)
	}
	if body.Presence.Status != identify.StatusWired {
		t.Fatalf("presence.status = %q, esperaba %q", body.Presence.Status, identify.StatusWired)
	}
	if body.Overlap.Status != identify.StatusInsufficient {
		t.Fatalf("overlap.status = %q, esperaba %q", body.Overlap.Status, identify.StatusInsufficient)
	}
}
