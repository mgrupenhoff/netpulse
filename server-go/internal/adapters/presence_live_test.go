package adapters

import (
	"reflect"
	"testing"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/db"
)

// testLivePresence: Live con DB real y tracker de presencia inicializado.
func testLivePresence(t *testing.T) *Live {
	t.Helper()
	d := openLiveTestDB(t)
	return &Live{
		db:       d,
		presence: newPresenceTracker(),
	}
}

// TestMaintenancePurgaDeviceAttrib: la pasada de mantenimiento borra los
// atributos de dispositivos sin verse desde hace > AttribRetentionMS.
func TestMaintenancePurgaDeviceAttrib(t *testing.T) {
	d := openLiveTestDB(t)
	_, _ = d.Exec("INSERT INTO device_attrib (mac, router_id, band, signal_dbm, last_seen) VALUES (?, ?, ?, ?, ?)",
		"AA:BB:CC:DD:EE:04", "rt1", "5 GHz", -40, db.NowMS()-db.AttribRetentionMS-1000)
	_, _ = d.Exec("INSERT INTO device_attrib (mac, router_id, band, signal_dbm, last_seen) VALUES (?, ?, ?, ?, ?)",
		"AA:BB:CC:DD:EE:05", "rt1", "5 GHz", -40, db.NowMS()-1000)

	d.Maintenance()

	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM device_attrib").Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("device_attrib tras maintenance: %d filas, esperaba 1 (solo la reciente)", n)
	}
}

// seededLivePresence crea un Live con el ciclo inicial de arranque ya pasado
// (siembra vacía) para que los siguientes ticks puedan registrar eventos.
func seededLivePresence(t *testing.T) *Live {
	t.Helper()
	l := testLivePresence(t)
	l.trackDevicePresence(nil, 1000)
	return l
}

// eventRouters devuelve "estado@router" de cada device_event en orden.
func eventRouters(t *testing.T, l *Live) []string {
	t.Helper()
	rows, err := l.db.Query("SELECT state, COALESCE(router_id,'') FROM device_events ORDER BY ts_ms, id")
	if err != nil {
		t.Fatalf("leer device_events: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var state, router string
		if err := rows.Scan(&state, &router); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, state+"@"+router)
	}
	return out
}

// TestTrackDevicePresencePersistsEvents verifica que Live.trackDevicePresence
// escribe en device_events las transiciones que devuelve presenceTracker
// (router y estado). Las reglas de decisión se cubren en presence_tracker_test.go.
func TestTrackDevicePresencePersistsEvents(t *testing.T) {
	l := seededLivePresence(t)

	mac := macaddr.MustParse("AA:BB:CC:DD:EE:05")
	sig := -48
	onAP1 := Device{MAC: mac, RouterID: "ap1", Online: true, Band: "5 GHz", SignalDbm: &sig}
	onAP2 := Device{MAC: mac, RouterID: "ap2", Online: true, Band: "5 GHz", SignalDbm: &sig}

	l.trackDevicePresence([]Device{onAP1}, 5000)
	l.trackDevicePresence([]Device{onAP2}, 9000)
	for ts := int64(13000); ts <= 21000; ts += 4000 {
		l.trackDevicePresence(nil, ts)
	}

	want := []string{"online@ap1", "online@ap2", "offline@ap2"}
	if got := eventRouters(t, l); !reflect.DeepEqual(got, want) {
		t.Fatalf("eventos = %v, esperaba %v", got, want)
	}
}

// routerOf devuelve el RouterID del dispositivo mac en devices ("" si no está).
func routerOf(devices []Device, mac macaddr.MAC) string {
	for _, d := range devices {
		if d.MAC == mac {
			return d.RouterID
		}
	}
	return ""
}

// twoAPPolled simula dos APs informando de la misma MAC en un ciclo
// (ap1 con señal más débil, ap2 con señal más fuerte).
func twoAPPolled(mac macaddr.MAC) map[string]*routerPolled {
	return map[string]*routerPolled{
		"ap1": {cfg: RouterConfig{ID: "ap1", Name: "ap1", Host: "192.168.1.2"},
			wireless: map[macaddr.MAC]WirelessClient{mac: {SignalDbm: -70, Band: "5 GHz"}}},
		"ap2": {cfg: RouterConfig{ID: "ap2", Name: "ap2", Host: "192.168.1.3"},
			wireless: map[macaddr.MAC]WirelessClient{mac: {SignalDbm: -50, Band: "5 GHz"}}},
	}
}

// TestBuildDevicesMultiAPKeepsPreviousAP: si dos APs informan del mismo
// cliente en un ciclo (entrada rancia tras un roam), la atribución no depende
// del orden del mapa: se queda en el AP anterior mientras siga informando.
// Si no, el tracker de presencia registraría un online en cada cambio.
func TestBuildDevicesMultiAPKeepsPreviousAP(t *testing.T) {
	l := NewLive(nil, openLiveTestDB(t), nil, nil)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:21")
	l.buildDevices(polledWithWireless("ap1", mac.String(), "5 GHz"), "")

	both := twoAPPolled(mac)
	// Varias pasadas para que el orden aleatorio del mapa pruebe ambos APs primero.
	for i := 0; i < 20; i++ {
		if got := routerOf(l.buildDevices(both, ""), mac); got != "ap1" {
			t.Fatalf("ciclo %d: router = %q, esperaba ap1 (el AP anterior)", i, got)
		}
	}
}

// TestBuildDevicesMultiAPStrongestSignal: sin AP anterior entre los que
// informan, gana la señal más fuerte, siempre la misma.
func TestBuildDevicesMultiAPStrongestSignal(t *testing.T) {
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:22")
	both := twoAPPolled(mac)
	// Varias pasadas por el orden aleatorio del mapa; Live nuevo en cada una
	// para no persistir ap2 en device_attrib como AP anterior.
	for i := 0; i < 20; i++ {
		l := NewLive(nil, openLiveTestDB(t), nil, nil)
		if got := routerOf(l.buildDevices(both, ""), mac); got != "ap2" {
			t.Fatalf("ciclo %d: router = %q, esperaba ap2 (señal más fuerte)", i, got)
		}
	}
}

// Dos equipos pueden informar de un cliente bajo el mismo router (#2570): el AP
// anterior manda sobre la señal, y sin él el resultado no depende del orden.
func TestPickAssociationKeepsPreviousAPOfOneRouter(t *testing.T) {
	weak, strong := -70, -50
	ap1 := seenInfo{routerID: "unifi", apBssid: "74:AC:B9:00:00:01", signal: &weak}
	ap2 := seenInfo{routerID: "unifi", apBssid: "74:AC:B9:00:00:02", signal: &strong}
	tie := seenInfo{routerID: "unifi", apBssid: "74:AC:B9:00:00:03", signal: &strong}
	for _, c := range []struct {
		name    string
		reports []seenInfo
		prevAp  string
		want    string
	}{
		{"el AP anterior se queda aunque tenga peor señal", []seenInfo{ap2, ap1}, ap1.apBssid, ap1.apBssid},
		{"sin AP anterior gana la señal más fuerte", []seenInfo{ap1, ap2}, "", ap2.apBssid},
		{"a igualdad de señal gana el BSSID menor", []seenInfo{tie, ap2}, "", ap2.apBssid},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := pickAssociation(c.reports, "unifi", c.prevAp).apBssid; got != c.want {
				t.Fatalf("elegido %q, esperaba %q", got, c.want)
			}
		})
	}
}

// TestPickAssociationSignalOrder verifica la prioridad de pickAssociation: el
// AP anterior se queda aunque otro tenga mejor señal; sin él gana la señal real
// más fuerte (nil y 0 significan sin lectura), y a igualdad decide el ID menor.
func TestPickAssociationSignalOrder(t *testing.T) {
	sig := func(v int) *int { return &v }
	cases := []struct {
		name         string
		reports      []seenInfo
		prevRouterID string
		want         string
	}{
		{
			name:         "AP anterior gana a señal más fuerte",
			reports:      []seenInfo{{routerID: "ap1", signal: sig(-70)}, {routerID: "ap2", signal: sig(-50)}},
			prevRouterID: "ap1",
			want:         "ap1",
		},
		{
			name:    "señal más fuerte",
			reports: []seenInfo{{routerID: "ap1", signal: sig(-70)}, {routerID: "ap2", signal: sig(-50)}},
			want:    "ap2",
		},
		{
			name:    "sin señal (0) pierde",
			reports: []seenInfo{{routerID: "ap1", signal: sig(0)}, {routerID: "ap2", signal: sig(-50)}},
			want:    "ap2",
		},
		{
			name:    "sin señal (nil) pierde",
			reports: []seenInfo{{routerID: "ap1", signal: nil}, {routerID: "ap2", signal: sig(-80)}},
			want:    "ap2",
		},
		{
			name:    "empate por ID",
			reports: []seenInfo{{routerID: "ap2", signal: sig(-60)}, {routerID: "ap1", signal: sig(-60)}},
			want:    "ap1",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := pickAssociation(c.reports, c.prevRouterID, "").routerID; got != c.want {
				t.Fatalf("elegido %q, esperaba %q", got, c.want)
			}
		})
	}
}
