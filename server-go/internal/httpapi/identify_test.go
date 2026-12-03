package httpapi_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
	MAC        string            `json:"mac"`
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
	mac := "02:00:00:00:00:01"
	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+mac+"/identify", ts.cookie, "")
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
	if body.Presence.Status != identify.StatusOK || len(body.Presence.Away) != 2 {
		t.Errorf("presence inesperado en demo: %+v", body.Presence)
	}
	if body.Overlap.Status != identify.StatusOK || len(body.Overlap.Matches) != 2 {
		t.Errorf("overlap inesperado en demo: %+v", body.Overlap)
	}
}

func TestHandleIdentifyLive(t *testing.T) {
	const (
		oldMAC = "02:00:00:00:00:10"
		newMAC = "02:00:00:00:00:11"
	)
	ov := &adapters.Overview{
		Devices: []adapters.Device{
			{MAC: newMAC, RouterID: "ap-1", Band: "5 GHz", Online: true},
			{MAC: "00:11:22:33:44:55", Name: "Tablet", NameSource: "known_mac", RouterID: "ap-2", Band: "5 GHz", Online: true},
		},
	}
	ts := makeIdentifyTestServer(t, false, func() *adapters.Overview { return ov })

	now := time.Now().UnixMilli()
	hr := time.Hour.Milliseconds()
	oldFirst := now - 48*hr
	handoff := now - 2*hr
	oldLast := handoff + 2 // 2 ms después del relevo

	if _, err := ts.db.Exec(
		`INSERT INTO device_seen (mac, first_seen, last_seen) VALUES (?, ?, ?), (?, ?, ?)`,
		oldMAC, oldFirst, oldLast,
		newMAC, handoff, now,
	); err != nil {
		t.Fatalf("insertar device_seen: %v", err)
	}
	events := []deviceevents.Event{
		{TsMs: oldFirst, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
		{TsMs: oldFirst + 10*hr, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOffline},
		{TsMs: oldFirst + 18*hr, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
		{TsMs: oldLast, MAC: oldMAC, RouterID: "ap-1", State: deviceevents.StateOffline},
		{TsMs: handoff, MAC: newMAC, RouterID: "ap-1", State: deviceevents.StateOnline},
	}
	for _, ev := range events {
		if err := deviceevents.Insert(ts.db.DB, ev); err != nil {
			t.Fatalf("insertar evento: %v", err)
		}
	}

	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+newMAC+"/identify", ts.cookie, "")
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
}

func TestHandleIdentifyWired(t *testing.T) {
	const wiredMAC = "00:11:22:33:44:66"
	ov := &adapters.Overview{
		Devices: []adapters.Device{
			{MAC: wiredMAC, RouterID: "ap-1", Band: "cable", Online: true},
		},
	}
	ts := makeIdentifyTestServer(t, false, func() *adapters.Overview { return ov })

	resp := deviceReq(t, "GET", ts.Server.URL, "/api/devices/"+wiredMAC+"/identify", ts.cookie, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wired devolvió %d, esperaba 200", resp.StatusCode)
	}
	var body identifyBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decodificar respuesta wired: %v", err)
	}
	if body.Presence.Status != identify.StatusWired {
		t.Fatalf("presence.status = %q, esperaba %q", body.Presence.Status, identify.StatusWired)
	}
	if body.Overlap.Status != identify.StatusInsufficient {
		t.Fatalf("overlap.status = %q, esperaba %q", body.Overlap.Status, identify.StatusInsufficient)
	}
}
