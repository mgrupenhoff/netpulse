// alerts_live_test.go — taxonomía SPEC-ALERTAS §1 en la demo y en los
// eventos live nuevos (router recuperado, WAN caído, desconocido se conecta)
// y migración de los 4 sitios históricos al motor.
package adapters

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/alerts"
	"github.com/gnacho/netpulse/server-go/internal/db"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

// Las 5 alertas canon pasan por el motor con config default y sobreviven
// (SPEC-ALERTAS §5), con Category/Urgent/Ts correctos.
func TestDemoCanonAlertsThroughEngine(t *testing.T) {
	d := NewDemo()
	list := d.GetAlerts(t.Context())
	if len(list) != 5 {
		t.Fatalf("canon: %d alertas, esperaba 5", len(list))
	}
	want := map[string]struct {
		cat    string
		urgent bool
		sev    string
		read   bool
	}{
		"alert-temp-patio":       {alerts.CatRouter, true, "warn", false},
		"alert-firmware-estudio": {alerts.CatSystem, false, "warn", false},
		"alert-nuevo-tab":        {alerts.CatClients, false, "info", true},
		"alert-handshake-wg":     {alerts.CatVPN, false, "info", true},
		"alert-backup-adguard":   {alerts.CatSystem, false, "ok", true},
	}
	for _, a := range list {
		w, ok := want[a.ID]
		if !ok {
			t.Fatalf("alerta inesperada: %s", a.ID)
		}
		if a.Category != w.cat || a.Urgent != w.urgent || a.Severity != w.sev {
			t.Fatalf("%s taxonomía: (%s,%v,%s), esperaba (%s,%v,%s)",
				a.ID, a.Category, a.Urgent, a.Severity, w.cat, w.urgent, w.sev)
		}
		if a.Read != w.read {
			t.Fatalf("%s read: %v, esperaba %v", a.ID, a.Read, w.read)
		}
		if a.Ts <= 0 {
			t.Fatalf("%s sin Ts", a.ID)
		}
		if a.Time == "" {
			t.Fatalf("%s sin Time legado", a.ID)
		}
	}
	// El orden canónico se conserva (seed en inverso + prepend).
	order := []string{"alert-temp-patio", "alert-firmware-estudio", "alert-nuevo-tab", "alert-handshake-wg", "alert-backup-adguard"}
	for i, id := range order {
		if list[i].ID != id {
			t.Fatalf("orden canon: posición %d = %s, esperaba %s", i, list[i].ID, id)
		}
	}
	// UnreadAlerts del overview = no leídas del motor (2 en el canon).
	ov, err := d.GetOverview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if ov.UnreadAlerts != 2 {
		t.Fatalf("unreadAlerts: %d, esperaba 2", ov.UnreadAlerts)
	}
}

// liveTestLive: Live mínimo con motor en memoria para probar las emisiones.
func liveTestLive() *Live {
	return &Live{
		engine:          alerts.New(nil, nil),
		lastStatus:      map[string]string{},
		wanDown:         map[string]int{},
		wanDownSince:    map[string]time.Time{},
		onlineMacs:      map[macaddr.MAC]bool{},
		unknownGrace:    map[macaddr.MAC]int{},
		unknownAlerted:  map[macaddr.MAC]bool{},
		unknownGraceNum: 3,
	}
}

func TestLiveRouterRecoveredTaxonomy(t *testing.T) {
	l := liveTestLive()
	// Semántica #1413: la config ya no filtra la ingesta, así que con el
	// default router:urgent el evento (urgent=false) SE GUARDA igual.
	l.mu.Lock()
	l.emitRouterRecovered("patio", "Patio")
	l.mu.Unlock()
	list := l.engine.List()
	if len(list) != 1 {
		t.Fatalf("alertas: %d, esperaba 1 (la ingesta ya no se filtra)", len(list))
	}
	if a := list[0]; a.Category != alerts.CatRouter || a.Urgent || a.Severity != "ok" {
		t.Fatalf("recuperado: (%s,%v,%s), esperaba (router,false,ok)", a.Category, a.Urgent, a.Severity)
	}
	// Con router:all la taxonomía es la misma (no cambia la ingesta, solo la
	// notificación; el SPEC §1 se cumple en ambos niveles).
	if err := l.engine.SetConfig(map[string]string{"router": "all"}); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.emitRouterRecovered("patio", "Patio")
	l.mu.Unlock()
	list = l.engine.List()
	if len(list) != 1 {
		t.Fatalf("alertas tras re-emitir: %d, esperaba 1 (mismo ID, update)", len(list))
	}
	a := list[0]
	if a.Category != alerts.CatRouter || a.Urgent || a.Severity != "ok" {
		t.Fatalf("recuperado: (%s,%v,%s), esperaba (router,false,ok)", a.Category, a.Urgent, a.Severity)
	}
	if a.RouterID != "patio" || a.Ts == 0 {
		t.Fatalf("recuperado: %+v", a)
	}
}

// Issue #846: la alerta crítica de offline de un router se ELIMINA cuando el
// router vuelve a responder de forma estable; con APs que flapean no quedan
// caídas fantasma en el feed (antes, #256, solo se marcaba leída).
func TestLiveRouterOfflineAlertResolvedOnRecovery(t *testing.T) {
	l := liveTestLive()
	offlineID := "alert-offline-patio-1"
	l.engine.Emit(AlertEvent{
		ID: offlineID, Category: alerts.CatRouter, Urgent: true,
		Severity: "critical", Title: "Patio offline", RouterID: "patio", Time: "ahora mismo",
	})
	if len(l.engine.List()) != 1 {
		t.Fatalf("alerta de caída: %d", len(l.engine.List()))
	}
	// El router vuelve online → las caídas pendientes se eliminan del feed.
	l.mu.Lock()
	l.resolveOfflineAlerts("patio")
	l.mu.Unlock()
	if list := l.engine.List(); len(list) != 0 {
		t.Fatalf("la caída debería eliminarse tras la recuperación: %+v", list)
	}
	// Las caídas de OTROS routers no se tocan.
	l.engine.Emit(AlertEvent{
		ID: "alert-offline-living-1", Category: alerts.CatRouter, Urgent: true,
		Severity: "critical", Title: "Living offline", RouterID: "living", Time: "ahora mismo",
	})
	l.mu.Lock()
	l.resolveOfflineAlerts("patio")
	l.mu.Unlock()
	if list := l.engine.List(); len(list) != 1 || list[0].ID != "alert-offline-living-1" {
		t.Fatalf("la caída de living no debía tocarse: %+v", list)
	}
}

// Issue #846: mientras el incidente de offline está abierto no se re-emite
// la alerta aunque el estado flapee (offline → online → offline), y la
// recuperación hay que estabilizarla (offlineRecoverTicks éxitos seguidos)
// antes de cerrar el incidente (borrar la caída + emitir "recuperado").
func TestLiveRouterOfflineFlappingDoesNotRearm(t *testing.T) {
	l := liveTestLive()
	if err := l.engine.SetConfig(map[string]string{"router": "all"}); err != nil {
		t.Fatal(err)
	}
	cfg := &RouterConfig{ID: "patio", Name: "Patio", Host: "10.0.0.1"}
	errDown := fmt.Errorf("timeout")

	l.mu.Lock()
	l.trackRouterOffline(cfg, errDown, 2) // caída: primera alerta
	l.trackRouterOffline(cfg, errDown, 3) // sigue caído: NO re-emite
	l.mu.Unlock()
	if list := l.engine.List(); len(list) != 1 || !strings.HasPrefix(list[0].ID, "alert-offline-patio-") {
		t.Fatalf("un incidente = una alerta: %+v", list)
	}

	// Flap: éxitos aislados no cierran el incidente ni rearman.
	l.mu.Lock()
	l.trackRouterRecovered(cfg)           // streak 1
	l.trackRouterRecovered(cfg)           // streak 2
	l.trackRouterOffline(cfg, errDown, 2) // vuelve a caer: sin alerta nueva
	l.mu.Unlock()
	if list := l.engine.List(); len(list) != 1 || !strings.HasPrefix(list[0].ID, "alert-offline-patio-") {
		t.Fatalf("el flap no debía rearmar ni cerrar: %+v", list)
	}

	// Recuperación estable: offlineRecoverTicks éxitos seguidos cierran el
	// incidente: la caída se elimina y el "recuperado" queda como relevo.
	l.mu.Lock()
	l.trackRouterRecovered(cfg) // streak 3 → cierra
	l.mu.Unlock()
	list := l.engine.List()
	if len(list) != 1 || list[0].Type != alerts.TypeRouterRecovered {
		t.Fatalf("tras recuperación estable: %+v", list)
	}
	for _, ev := range list {
		if strings.HasPrefix(ev.ID, "alert-offline-") {
			t.Fatalf("la caída debía eliminarse: %+v", ev)
		}
	}
}

// Issue #846: cerrar un incidente y reabrirlo DENTRO de la ventana de dedup
// (5 min, misma key cat|título|routerId) debe emitir la alerta nueva igual
// (EmitNoDedup): al cerrar, la alerta anterior se retiró del feed y el dedup
// dejaría el incidente nuevo invisible.
func TestLiveRouterOfflineReopenWithinDedupWindow(t *testing.T) {
	l := liveTestLive()
	if err := l.engine.SetConfig(map[string]string{"router": "all"}); err != nil {
		t.Fatal(err)
	}
	cfg := &RouterConfig{ID: "patio", Name: "Patio", Host: "10.0.0.1"}
	errDown := fmt.Errorf("timeout")

	l.mu.Lock()
	l.trackRouterOffline(cfg, errDown, 2) // incidente A
	l.trackRouterRecovered(cfg)           // streak 1
	l.trackRouterRecovered(cfg)           // streak 2
	l.trackRouterRecovered(cfg)           // streak 3 → cierra A
	l.mu.Unlock()
	if list := l.engine.List(); len(list) != 1 || list[0].Type != alerts.TypeRouterRecovered {
		t.Fatalf("tras el cierre solo queda el recuperado: %+v", list)
	}

	l.mu.Lock()
	l.trackRouterOffline(cfg, errDown, 2) // incidente B, misma dedup-key <5 min
	l.mu.Unlock()
	list := l.engine.List()
	offline := 0
	for _, ev := range list {
		if strings.HasPrefix(ev.ID, "alert-offline-") {
			offline++
		}
	}
	if offline != 1 {
		t.Fatalf("el incidente B debe tener exactamente 1 alerta offline, hay %d: %+v", offline, list)
	}
}

// Issue #846: tras un reinicio del servidor las alertas de offline de un
// proceso anterior quedan huérfanas (el incidente vivía en memoria). Los
// routers que responden SIN incidente abierto se reconcilian cada ciclo: la
// huérfana se retira SIN evento "recuperado" (no se observó recuperación:
// el servidor estaba caído, no el router). Los routers caídos conservan la
// suya; los de incidente abierto también.
func TestLiveRouterReconcileRemovesOrphan(t *testing.T) {
	l := liveTestLive()
	if err := l.engine.SetConfig(map[string]string{"router": "all"}); err != nil {
		t.Fatal(err)
	}
	// Huérfana "del proceso anterior" (misma shape que emite trackRouterOffline)
	// y una de OTRO router que no responde en este ciclo.
	l.engine.Emit(alerts.AlertEvent{
		ID: "alert-offline-patio-111", Category: alerts.CatRouter, Urgent: true,
		Severity: "critical", Title: "Patio offline", Type: alerts.TypeRouterOffline,
		RouterID: "patio",
	})
	l.engine.Emit(alerts.AlertEvent{
		ID: "alert-offline-living-222", Category: alerts.CatRouter, Urgent: true,
		Severity: "critical", Title: "Living offline", Type: alerts.TypeRouterOffline,
		RouterID: "living",
	})
	if n := len(l.engine.List()); n != 2 {
		t.Fatalf("previo: %d alertas", n)
	}
	l.mu.Lock()
	// Patio responde y SIN incidente abierto → su huérfana se retira.
	l.reconcileOfflineOrphans(map[string]*routerPolled{"patio": {}})
	l.mu.Unlock()
	list := l.engine.List()
	if len(list) != 1 || list[0].RouterID != "living" {
		t.Fatalf("solo la huérfana de living debe sobrevivir: %+v", list)
	}
	// Con incidente abierto NO se toca aunque responda: la alerta es la del
	// incidente vivo, no una huérfana.
	l.mu.Lock()
	if l.offlineOpen == nil {
		l.offlineOpen = map[string]bool{}
	}
	l.offlineOpen["living"] = true
	l.reconcileOfflineOrphans(map[string]*routerPolled{"living": {}})
	l.mu.Unlock()
	if list := l.engine.List(); len(list) != 1 || list[0].RouterID != "living" {
		t.Fatalf("con incidente abierto no se debe tocar: %+v", list)
	}
}

// Issue #846: al abrir un incidente con huérfanas previas (reinicio durante
// la caída), la alerta nueva las sustituye: nunca dos alertas offline del
// mismo router.
func TestLiveRouterOfflineOpenReplacesOrphans(t *testing.T) {
	l := liveTestLive()
	if err := l.engine.SetConfig(map[string]string{"router": "all"}); err != nil {
		t.Fatal(err)
	}
	l.engine.Emit(alerts.AlertEvent{
		ID: "alert-offline-patio-111", Category: alerts.CatRouter, Urgent: true,
		Severity: "critical", Title: "Patio offline", Type: alerts.TypeRouterOffline,
		RouterID: "patio",
	})
	// Segunda huérfana con la misma key de dedup: solo entra sin dedup (es el
	// shape real tras reinicios seguidos durante una caída larga).
	l.engine.EmitNoDedup(alerts.AlertEvent{
		ID: "alert-offline-patio-222", Category: alerts.CatRouter, Urgent: true,
		Severity: "critical", Title: "Patio offline", Type: alerts.TypeRouterOffline,
		RouterID: "patio",
	})
	cfg := &RouterConfig{ID: "patio", Name: "Patio", Host: "10.0.0.1"}
	l.mu.Lock()
	l.trackRouterOffline(cfg, fmt.Errorf("timeout"), 2)
	l.mu.Unlock()
	list := l.engine.List()
	if len(list) != 1 {
		t.Fatalf("una sola alerta tras abrir el incidente: %+v", list)
	}
	if list[0].ID == "alert-offline-patio-111" || list[0].ID == "alert-offline-patio-222" {
		t.Fatalf("la alerta debe ser la del incidente nuevo, no una huérfana: %+v", list[0])
	}
}

func TestLiveWanDownTaxonomyAndDebounce(t *testing.T) {
	l := liveTestLive()
	cfg := &RouterConfig{ID: "flint2", Name: "Flint 2", Host: "192.168.8.1"}
	loss0, loss100 := 0.0, 100.0
	// 1er sondeo con 100 % pérdida: aún no alerta (debounce 2 como offline)
	l.mu.Lock()
	l.trackWanDown(cfg, &routerPolled{lossPct: &loss100}, time.Now())
	l.mu.Unlock()
	if len(l.engine.List()) != 0 {
		t.Fatal("WAN down no debía alertar al primer sondeo")
	}
	// 2º seguido: alerta internet/urgent/critical
	l.mu.Lock()
	l.trackWanDown(cfg, &routerPolled{lossPct: &loss100}, time.Now())
	l.mu.Unlock()
	list := l.engine.List()
	if len(list) != 1 {
		t.Fatalf("WAN down: %d alertas", len(list))
	}
	a := list[0]
	if a.Category != alerts.CatInternet || !a.Urgent || a.Severity != "critical" {
		t.Fatalf("WAN down: (%s,%v,%s), esperaba (internet,true,critical)", a.Category, a.Urgent, a.Severity)
	}
	// 3er sondeo: no re-alerta (estado ya "down"); el dedup también lo evita
	l.mu.Lock()
	l.trackWanDown(cfg, &routerPolled{lossPct: &loss100}, time.Now())
	l.mu.Unlock()
	if len(l.engine.List()) != 1 {
		t.Fatal("WAN down re-alertó sin recuperación")
	}
	// Recuperación: pérdida < 100 resetea (próxima caída vuelve a alertar)
	l.mu.Lock()
	l.trackWanDown(cfg, &routerPolled{lossPct: &loss0}, time.Now())
	l.mu.Unlock()
	if l.lastStatus["flint2:wan"] != "up" || l.wanDown["flint2"] != 0 {
		t.Fatalf("reset WAN: %v", l.lastStatus)
	}
}

func TestLiveUnknownDeviceTaxonomy(t *testing.T) {
	l := liveTestLive()
	l.mu.Lock()
	l.emitUnknownDevice(Device{MAC: macaddr.MustParse("AA:BB:CC:DD:EE:FF"), Name: "AA:BB:CC:DD:EE:FF", RouterID: "living", Online: true}, nil, nil)
	l.mu.Unlock()
	list := l.engine.List()
	if len(list) != 1 {
		t.Fatalf("desconocido: %d alertas", len(list))
	}
	a := list[0]
	// #772: la alerta de desconocido ES urgente para cruzar al Notifier
	// (push/ntfy/telegram); el nivel por categoría en Ajustes sigue
	// pudiendo silenciarla (clients=none). Antes de #772 era warn no urgente.
	if a.Category != alerts.CatClients || !a.Urgent || a.Severity != "warn" {
		t.Fatalf("desconocido: (%s,%v,%s), esperaba (clients,true,warn)", a.Category, a.Urgent, a.Severity)
	}
	if a.Vars["mac"] != "AA:BB:CC:DD:EE:FF" || a.Vars["router"] != "living" {
		t.Fatalf("vars incompletas: %+v", a.Vars)
	}
}

func TestLiveTrackUnknownDevices(t *testing.T) {
	l := liveTestLive()
	unknown := Device{MAC: macaddr.MustParse("11:22:33:44:55:66"), Name: "11:22:33:44:55:66", RouterID: "living", Online: true, Band: "5 GHz"}
	named := Device{MAC: macaddr.MustParse("77:88:99:AA:BB:CC"), Name: "Galaxy Tab", RouterID: "living", Online: true}

	// Primer ciclo: siembra de base, NUNCA alerta (anti-avalancha de arranque)
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("primer ciclo no debía alertar")
	}
	// Sigue online: no re-alerta
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("reconexión sin caída no debía alertar")
	}
	// Se desconecta y vuelve: la gracia de N ticks (issue #234) evita alertar
	// mientras el lease aún no se resuelve tras reconectar.
	l.trackUnknownDevices([]Device{named}, nil)
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("1 tick nameless no debía alertar (gracia)")
	}
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("2 ticks nameless no debían alertar (gracia)")
	}
	// Al tercer tick consecutivo online+sin nombre, el desconocido real alerta
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	list := l.engine.List()
	if len(list) != 1 {
		t.Fatalf("desconocido tras gracia: %d alertas", len(list))
	}
	if list[0].Category != alerts.CatClients || !list[0].Urgent {
		t.Fatalf("taxonomía: %+v", list[0])
	}
	// Issue #248: la reconexión posterior de la MISMA MAC ya no alerta
	l.trackUnknownDevices([]Device{named}, nil)
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	if len(l.engine.List()) != 1 {
		t.Fatal("memoria per-MAC (#248): no debía re-alertar")
	}
	// El dispositivo CON nombre nunca alerta aunque se reconecte
	l.trackUnknownDevices([]Device{unknown}, nil)
	l.trackUnknownDevices([]Device{unknown, named}, nil)
	if len(l.engine.List()) != 1 {
		t.Fatal("dispositivo conocido no debía alertar")
	}
}

const unknownTestMAC = "11:22:33:44:55:66"

// testClient: cliente online en living; sin name queda sin nombre (Name == MAC).
func testClient(name, ip string) Device {
	if name == "" {
		name = unknownTestMAC
	}
	return Device{MAC: macaddr.MustParse(unknownTestMAC), Name: name, IP: ip, RouterID: "living", Online: true, Band: "5 GHz"}
}

// withSSID devuelve una copia de d en ese SSID y, si private, con MAC privada.
func withSSID(d Device, ssid string, private bool) Device {
	d.SSID, d.RandomMAC = ssid, private
	return d
}

// tickUnknownGrace recorre la secuencia que dispara la alerta: siembra, se
// desconecta y vuelve unknownGraceNum ticks sin nombre.
func tickUnknownGrace(l *Live, devices []Device) {
	l.trackUnknownDevices(devices, nil)
	l.trackUnknownDevices(nil, nil)
	for range l.unknownGraceNum {
		l.trackUnknownDevices(devices, nil)
	}
}

// fireUnknownAlert deja abierta la alerta de desconocido de d y la devuelve.
func fireUnknownAlert(t *testing.T, l *Live, d Device) AlertEvent {
	t.Helper()
	tickUnknownGrace(l, []Device{d})
	list := l.engine.List()
	if len(list) != 1 {
		t.Fatalf("alertas tras la gracia: %d, esperaba 1", len(list))
	}
	return list[0]
}

// La alerta salió cuando el cliente aún no tenía nombre; cuando aparece (o
// llegan datos que faltaban) se enmienda en sitio: mismo ID y ts, sin segunda
// alerta ni push, sin pisar lo que ya traía.
func TestLiveUnknownDeviceAmend(t *testing.T) {
	const ip = "192.0.2.10"
	// descripción esperada: nombre (MAC) · ip + dónde + banda.
	desc := func(name string) string {
		return name + " (" + unknownTestMAC + ") · " + ip + " connected to living · 5 GHz"
	}
	cases := []struct {
		name  string
		first Device
		later []Device
		want  map[string]string
		desc  string
	}{
		{
			name:  "con nombre",
			first: testClient("", ip),
			later: []Device{testClient("phone", ip)},
			want:  map[string]string{"name": "phone", "ip": ip},
			desc:  desc("phone"),
		},
		{
			name:  "rellena la IP",
			first: testClient("", ""),
			later: []Device{testClient("phone", ip)},
			want:  map[string]string{"name": "phone", "ip": ip},
			desc:  desc("phone"),
		},
		{
			name:  "IP tardía tras el nombre",
			first: testClient("", ""),
			later: []Device{testClient("phone", ""), testClient("phone", ip)},
			want:  map[string]string{"name": "phone", "ip": ip},
			desc:  desc("phone"),
		},
		{
			name:  "SSID y MAC privada tardíos tras nombre e IP",
			first: testClient("", ip),
			later: []Device{testClient("phone", ip), withSSID(testClient("phone", ip), "guest", true)},
			want:  map[string]string{"name": "phone", "ssid": "guest", "randomMac": "true"},
			desc:  desc("phone"),
		},
		{
			name:  "no pisa los datos que ya traía",
			first: withSSID(testClient("", ip), "guest", false),
			later: []Device{withSSID(testClient("phone", "192.0.2.99"), "other", false)},
			want:  map[string]string{"name": "phone", "ip": ip, "ssid": "guest"},
			desc:  desc("phone"),
		},
		{
			name:  "un nombre elegido no se sustituye por uno generado",
			first: testClient("", ip),
			later: []Device{testClient("Pixel", ip), testClient("android-1a2b3c4d", ip)},
			want:  map[string]string{"name": "Pixel"},
			desc:  desc("Pixel"),
		},
		{
			name:  "un nombre elegido conservado no impide rellenar el resto",
			first: testClient("", ""),
			later: []Device{testClient("Pixel", ""), withSSID(testClient("android-1a2b3c4d", ip), "guest", false)},
			want:  map[string]string{"name": "Pixel", "ip": ip, "ssid": "guest"},
			desc:  desc("Pixel"),
		},
		{
			name:  "un nombre generado se sustituye por uno elegido",
			first: testClient("", ip),
			later: []Device{testClient("android-1a2b3c4d", ip), testClient("Pixel", ip)},
			want:  map[string]string{"name": "Pixel"},
			desc:  desc("Pixel"),
		},
		{
			name:  "un nombre elegido se sustituye por otro (renombrado)",
			first: testClient("", ip),
			later: []Device{testClient("phone", ip), testClient("Pixel", ip)},
			want:  map[string]string{"name": "Pixel"},
			desc:  desc("Pixel"),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := liveTestLive()
			spy := &notifySpy{}
			l.engine.SetNotifier(spy)
			first := fireUnknownAlert(t, l, c.first)
			notified := len(spy.got)

			for _, d := range c.later {
				l.trackUnknownDevices([]Device{d}, nil)
			}

			list := l.engine.List()
			if len(list) != 1 {
				t.Fatalf("alertas tras enmendar: %d, esperaba 1", len(list))
			}
			got := list[0]
			if got.ID != first.ID || got.Ts != first.Ts {
				t.Fatalf("ID/ts: %s/%d, esperaba %s/%d", got.ID, got.Ts, first.ID, first.Ts)
			}
			if len(spy.got) != notified {
				t.Fatalf("avisos: %d, esperaba %d (la enmienda no avisa)", len(spy.got), notified)
			}
			for k, v := range c.want {
				if got.Vars[k] != v {
					t.Fatalf("var %q = %q, esperaba %q (vars: %+v)", k, got.Vars[k], v, got.Vars)
				}
			}
			if got.Description != c.desc {
				t.Fatalf("descripción: %q, esperaba %q", got.Description, c.desc)
			}
		})
	}
}

// ssid y randomMac viajan en vars solo cuando se conocen: ausentes, no vacíos.
func TestLiveEmitUnknownDeviceSSIDAndRandomMAC(t *testing.T) {
	cases := []struct {
		name string
		d    Device
		want map[string]string // var → valor; "" = debe faltar
	}{
		{"con SSID y MAC privada", withSSID(testClient("", ""), "guest", true), map[string]string{"ssid": "guest", "randomMac": "true"}},
		{"sin ninguno", testClient("", ""), map[string]string{"ssid": "", "randomMac": ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := liveTestLive()
			l.mu.Lock()
			l.emitUnknownDevice(c.d, nil, nil)
			l.mu.Unlock()
			vars := l.engine.List()[0].Vars
			for k, want := range c.want {
				got, ok := vars[k]
				if got != want || (want == "" && ok) {
					t.Fatalf("var %q = %q (presente: %v), esperaba %q: %+v", k, got, ok, want, vars)
				}
			}
		})
	}
}

func TestUnknownDeviceDescription(t *testing.T) {
	const mac = unknownTestMAC
	cases := []struct {
		name string
		vars map[string]string
		want string
	}{
		{"sin ip", map[string]string{"mac": mac, "where": "living"}, mac + " connected to living"},
		{"con ip", map[string]string{"mac": mac, "where": "living", "ip": "192.0.2.10"}, mac + " · 192.0.2.10 connected to living"},
		{"con nombre", map[string]string{"mac": mac, "where": "living", "ip": "192.0.2.10", "name": "phone"}, "phone (" + mac + ") · 192.0.2.10 connected to living"},
		{"con nombre sin ip", map[string]string{"mac": mac, "where": "living", "name": "phone"}, "phone (" + mac + ") connected to living"},
		{"cable sin sufijo", map[string]string{"mac": mac, "where": "living", "band": "cable"}, mac + " connected to living"},
		{"banda y señal", map[string]string{"mac": mac, "where": "living", "band": "5 GHz", "signal": "-60"}, mac + " connected to living · 5 GHz · -60 dBm"},
		{"rotación con ip", map[string]string{"mac": mac, "where": "ap-1", "ip": "192.0.2.10", "previousName": "Tablet"}, "Probably Tablet with a new MAC: " + mac + " · 192.0.2.10 connected to ap-1"},
		{"rotación sin ip", map[string]string{"mac": mac, "where": "ap-1", "previousName": "Tablet"}, "Probably Tablet with a new MAC: " + mac + " connected to ap-1"},
		{"nombre real prevalece sobre rotación", map[string]string{"mac": mac, "where": "ap-1", "ip": "192.0.2.10", "name": "iPad", "previousName": "Tablet"}, "iPad (" + mac + ") · 192.0.2.10 connected to ap-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := unknownDeviceDescription(c.vars); got != c.want {
				t.Fatalf("descripción: %q, esperaba %q", got, c.want)
			}
		})
	}
}

// Issue #234: un dispositivo conocido cuyo lease DHCP tarda un par de ticks
// en resolverse tras reconectar NO dispara la alerta de desconocido.
func TestLiveTrackUnknownDevicesGraciaConocido(t *testing.T) {
	l := liveTestLive()
	d := Device{MAC: macaddr.MustParse("77:88:99:AA:BB:CC"), Name: "77:88:99:AA:BB:CC", RouterID: "living", Online: true, Band: "5 GHz"}
	// Siembra; desconexión; reconexión SIN lease resuelto durante 2 ticks…
	l.trackUnknownDevices([]Device{d}, nil)
	l.trackUnknownDevices([]Device{}, nil)
	l.trackUnknownDevices([]Device{d}, nil) // tick 1 sin nombre
	l.trackUnknownDevices([]Device{d}, nil) // tick 2 sin nombre
	if len(l.engine.List()) != 0 {
		t.Fatal("no debía alertar antes de resolver el lease")
	}
	// …y al tercer tick el lease ya está (Name != MAC) → nunca llega al umbral
	d.Name = "Galaxy Tab"
	l.trackUnknownDevices([]Device{d}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("con hostname resuelto no debía alertar")
	}
	// La gracia se reseteó al ver el nombre: una reconexión futura sin nombre
	// parte de cero y vuelve a necesitar los N ticks completos (no 1).
	l.trackUnknownDevices([]Device{}, nil)
	l.trackUnknownDevices([]Device{{Name: d.MAC.String(), MAC: d.MAC, RouterID: "living", Online: true, Band: "5 GHz"}}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("tras reset, tick 1 no debía alertar")
	}
	l.trackUnknownDevices([]Device{{Name: d.MAC.String(), MAC: d.MAC, RouterID: "living", Online: true, Band: "5 GHz"}}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatal("tras reset, tick 2 no debía alertar")
	}
	l.trackUnknownDevices([]Device{{Name: d.MAC.String(), MAC: d.MAC, RouterID: "living", Online: true, Band: "5 GHz"}}, nil)
	if len(l.engine.List()) != 1 {
		t.Fatalf("tras reset y gracia completa: %d alertas", len(l.engine.List()))
	}
}

// Issue #248: la memoria per-MAC es PERSISTENTE (kv) y sobrevive a un reinicio
// del servidor: una MAC que ya alertó no vuelve a alertar en un proceso nuevo.
func TestLiveUnknownDeviceMemoryPersisted(t *testing.T) {
	d := openLiveTestDB(t)
	l := NewLive(nil, d, nil, nil)
	mac := macaddr.MustParse("AA:BB:CC:DD:EE:0F")
	unknown := Device{MAC: mac, Name: mac.String(), RouterID: "living", Online: true, Band: "5 GHz"}
	// Reconexión simulada: siembra, caída, vuelve → tras la gracia alerta.
	l.trackUnknownDevices([]Device{unknown}, nil)
	l.trackUnknownDevices([]Device{}, nil)
	l.trackUnknownDevices([]Device{unknown}, nil)
	l.trackUnknownDevices([]Device{unknown}, nil)
	l.trackUnknownDevices([]Device{unknown}, nil)
	if len(l.engine.List()) != 1 {
		t.Fatalf("primera alerta: %d", len(l.engine.List()))
	}
	// "Reinicio": un Live nuevo sobre la MISMA BD carga la memoria persistida.
	l2 := NewLive(nil, d, nil, nil)
	if !l2.unknownAlerted[mac] {
		t.Fatal("la memoria per-MAC no se cargó desde kv")
	}
	l2.trackUnknownDevices([]Device{unknown}, nil)
	l2.trackUnknownDevices([]Device{}, nil)
	l2.trackUnknownDevices([]Device{unknown}, nil)
	l2.trackUnknownDevices([]Device{unknown}, nil)
	l2.trackUnknownDevices([]Device{unknown}, nil)
	// #798: el log de alertas sobrevive al reinicio, así que la alerta
	// histórica sigue visible; lo que no debe pasar es que se EMITA una nueva.
	if len(l2.engine.List()) != 1 {
		t.Fatalf("tras reinicio no debía re-alertar (memoria persistida); historial=%d", len(l2.engine.List()))
	}
}

func TestLiveTrackUnknownDevicesTrustedAllowlist(t *testing.T) {
	l := liveTestLive()
	l.db = openLiveTestDB(t) // allowlist en BD real
	trusted := Device{MAC: macaddr.MustParse("A4:7E:FA:65:0C:AA"), Name: "A4:7E:FA:65:0C:AA", RouterID: "living", Online: true}
	if err := l.db.UpsertKnownMac(db.KnownMac{MAC: macaddr.MustParse("A4:7E:FA:65:0C:AA"), Name: "Withings"}); err != nil {
		t.Fatal(err)
	}
	// Primer ciclo siembra; desconexión; reconexión: la MAC de la allowlist
	// NUNCA alerta, aunque siga sin nombre/lease (issue #196).
	l.trackUnknownDevices([]Device{trusted}, nil)
	l.trackUnknownDevices([]Device{}, nil)
	l.trackUnknownDevices([]Device{trusted}, nil)
	if len(l.engine.List()) != 0 {
		t.Fatalf("MAC confiable alertó: %d", len(l.engine.List()))
	}
}

// #772: dismiss ("dejar como anónimo") silencia la alerta de desconocido para
// la MAC: aunque complete la gracia de ticks, nunca alerta.
func TestLiveDismissUnknownDevice(t *testing.T) {
	l := liveTestLive()
	mac := macaddr.MustParse("11:22:33:44:55:66")
	unknown := Device{MAC: mac, Name: mac.String(), RouterID: "living", Online: true}
	l.DismissUnknownDevice(mac)
	for i := 0; i < 5; i++ {
		l.trackUnknownDevices([]Device{unknown}, nil)
	}
	if len(l.engine.List()) != 0 {
		t.Fatal("dismiss (#772): la MAC no debía alertar")
	}
	// MAC vacía/inválida: no-op sin pánico.
	l.DismissUnknownDevice(macaddr.MAC{})
}

// Nombrar desde la alerta ("Identificar dispositivo" escribe known_macs) a un
// cliente que ya se fue: trackUnknownDevices solo ve clientes online, así que
// la alerta abierta se enmienda directamente, sin esperar a que reconecte.
func TestLiveAmendUnknownDeviceNameWhileOffline(t *testing.T) {
	t.Run("cliente offline: la alerta recibe el nombre", func(t *testing.T) {
		l := liveTestLive()
		ev := fireUnknownAlert(t, l, testClient("", "192.0.2.10"))
		l.trackUnknownDevices(nil, nil) // el cliente se va

		l.AmendUnknownDeviceName(macaddr.MustParse(unknownTestMAC), "Tablet")

		list := l.engine.List()
		if len(list) != 1 {
			t.Fatalf("alertas: %d, esperaba 1", len(list))
		}
		got := list[0]
		if got.ID != ev.ID {
			t.Errorf("ID = %q, esperaba el mismo %q", got.ID, ev.ID)
		}
		if got.Vars["name"] != "Tablet" {
			t.Errorf("vars[name] = %q, esperaba Tablet", got.Vars["name"])
		}
		if want := "Tablet (" + unknownTestMAC + ")"; !strings.HasPrefix(got.Description, want) {
			t.Errorf("descripción = %q, esperaba que empezara por %q", got.Description, want)
		}
	})
	t.Run("MAC sin alerta: no hace nada", func(t *testing.T) {
		l := liveTestLive()
		fireUnknownAlert(t, l, testClient("", "192.0.2.10"))
		before := l.engine.List()

		l.AmendUnknownDeviceName(macaddr.MustParse("02:00:00:00:00:99"), "Tablet")
		l.AmendUnknownDeviceName(macaddr.MAC{}, "Tablet")

		if after := l.engine.List(); !reflect.DeepEqual(after, before) {
			t.Errorf("las alertas cambiaron:\nantes   %+v\ndespués %+v", before, after)
		}
	})
}

// Issue #1818: una MAC sin nombre que solo está en una FDB (bridge, AP o
// switch) no alerta. El NMRP de Netgear publica direcciones así mientras la
// unidad reinicia para flashear, y no hay ningún host detrás. En cuanto
// aparece una prueba real (IP resuelta, wireless o LLDP) sí alerta.
func TestLiveTrackUnknownDevicesIgnoresFdbOnlyMac(t *testing.T) {
	l := liveTestLive()
	fdbOnly := Device{MAC: macaddr.MustParse("D2:95:DE:65:C5:B0"), Name: "D2:95:DE:65:C5:B0", RouterID: "living", Online: true, Port: "lan3"}
	l.trackUnknownDevices([]Device{fdbOnly}, nil) // siembra
	l.trackUnknownDevices([]Device{}, nil)        // la MAC parpadea en la FDB
	for i := 0; i < 6; i++ {
		l.trackUnknownDevices([]Device{fdbOnly}, nil)
	}
	if got := len(l.engine.List()); got != 0 {
		t.Fatalf("MAC solo-FDB no debía alertar: %d alertas", got)
	}
	if _, ok := l.unknownGrace[fdbOnly.MAC]; ok {
		t.Fatal("la MAC solo-FDB no debía acumular gracia")
	}
	// La misma MAC con una prueba real (asociación wireless) sí alerta.
	withEvidence := fdbOnly
	withEvidence.Band = "5 GHz"
	l.trackUnknownDevices([]Device{}, nil)
	for i := 0; i < 3; i++ {
		l.trackUnknownDevices([]Device{withEvidence}, nil)
	}
	if got := len(l.engine.List()); got != 1 {
		t.Fatalf("con evidencia wireless debía alertar: %d alertas", got)
	}
}

func TestUnknownDeviceHasEvidence(t *testing.T) {
	cases := []struct {
		name string
		d    Device
		want bool
	}{
		{"ip", Device{IP: "192.168.1.50"}, true},
		{"wireless", Device{Band: "2.4 GHz"}, true},
		{"lldp", Device{Lldp: &LldpInfo{}}, true},
		{"fdb-only", Device{Port: "lan3", Band: "cable"}, false},
		{"dash-band", Device{Band: "—"}, false},
		{"empty", Device{}, false},
	}
	for _, c := range cases {
		if got := unknownDeviceHasEvidence(c.d); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Un cliente que ya tuvo nombre (device_seen) pero cuyo lease actual no trae
// hostname no es desconocido: trackUnknownDevices corre antes de restaurar
// los nombres retenidos y debe consultarlos él mismo.
func TestLiveTrackUnknownDevicesRetainedName(t *testing.T) {
	d := openLiveTestDB(t)
	// Solo un nombre retenido que sirve cuenta: una fila sin nombre o con una MAC
	// por nombre no hace conocido al cliente.
	retained := map[string]string{
		unknownTestMAC:      "phone",
		"AA:BB:CC:DD:EE:01": "",
		"AA:BB:CC:DD:EE:02": "AA:BB:CC:DD:EE:02",
	}
	for mac, name := range retained {
		if _, err := d.Exec(`INSERT INTO device_seen (mac, first_seen, last_seen, name) VALUES (?, 1, 1, ?)`, mac, name); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	const stranger = "AA:BB:CC:DD:EE:03" // sin fila en device_seen
	l := liveTestLive()
	l.db = d
	// Un router por cliente: el motor deduplica por categoría, título y router.
	var devices []Device
	for i, mac := range []string{unknownTestMAC, "AA:BB:CC:DD:EE:01", "AA:BB:CC:DD:EE:02", stranger} {
		devices = append(devices, Device{MAC: macaddr.MustParse(mac), Name: mac, RouterID: fmt.Sprintf("r%d", i), Online: true, Band: "5 GHz", IP: "192.0.2.10"})
	}
	tickUnknownGrace(l, devices)
	alerted := map[string]bool{}
	for _, ev := range l.engine.List() {
		alerted[ev.Vars["mac"]] = true
	}
	want := map[string]bool{"AA:BB:CC:DD:EE:01": true, "AA:BB:CC:DD:EE:02": true, stranger: true}
	if !maps.Equal(alerted, want) {
		t.Fatalf("alertaron %v, esperaba %v (todas salvo la de nombre retenido)", alerted, want)
	}
}

// Con la alerta abierta, el cliente vuelve SIN nombre vivo pero device_seen ya
// le guarda uno (p. ej. una alerta de antes de este cambio): la alerta lo recibe.
func TestLiveUnknownDeviceAmendFromRetainedName(t *testing.T) {
	d := openLiveTestDB(t)
	l := liveTestLive()
	l.db = d
	unknown := testClient("", "192.0.2.10")
	fireUnknownAlert(t, l, unknown)
	if _, err := d.Exec(`INSERT INTO device_seen (mac, first_seen, last_seen, name) VALUES (?, 1, 1, 'phone')`, unknownTestMAC); err != nil {
		t.Fatalf("seed: %v", err)
	}
	l.trackUnknownDevices([]Device{unknown}, nil)
	if got := l.engine.List()[0].Vars["name"]; got != "phone" {
		t.Fatalf("nombre: %q, esperaba %q", got, "phone")
	}
}

// Una alerta guardada antes de existir "where" (solo "router") recibe "where"
// al enmendarse, para que la app use la variante con nombre.
func TestLiveUnknownDeviceAmendLegacyWhere(t *testing.T) {
	l := liveTestLive()
	l.engine.Emit(AlertEvent{
		ID: "alert-unknown-legacy", Category: alerts.CatClients, Severity: "warn",
		Title: "Unknown device", Type: alerts.HintUnknownDevice,
		Description: unknownTestMAC + " connected to living",
		Vars:        map[string]string{"mac": unknownTestMAC, "router": "living"},
	})
	l.unknownAlerted[macaddr.MustParse(unknownTestMAC)] = true
	l.trackUnknownDevices([]Device{testClient("phone", "")}, nil)
	got := l.engine.List()[0]
	if got.Vars["where"] != "living" || got.Vars["name"] != "phone" {
		t.Fatalf("vars: %+v, esperaba where y name", got.Vars)
	}
	if want := "phone (" + unknownTestMAC + ") connected to living · 5 GHz"; got.Description != want {
		t.Fatalf("descripción %q, esperaba %q", got.Description, want)
	}
}

// Una alerta de dispositivo desconocido con MAC privada busca si coincide de
// forma inequívoca con una MAC privada anterior con nombre real y se enmienda
// en sitio sin emitir una segunda alerta.
func TestLiveUnknownDeviceRotation(t *testing.T) {
	var (
		newMAC  = macaddr.MustParse("02:00:00:00:00:21")
		oldMAC1 = macaddr.MustParse("02:00:00:00:00:10")
		oldMAC2 = macaddr.MustParse("02:00:00:00:00:12")
	)

	newDev := func(name string) Device {
		n := name
		if n == "" {
			n = newMAC.String()
		}
		return Device{
			MAC: newMAC, Name: n, RouterID: "ap-1", Online: true,
			Band: "5 GHz", IP: "192.0.2.21", RandomMAC: true,
		}
	}

	type oldSeed struct {
		mac       macaddr.MAC
		name      string
		lastDelta int64
	}
	setup := func(t *testing.T, olds []oldSeed) (*Live, Device) {
		t.Helper()
		d := openLiveTestDB(t)
		now := time.Now().UnixMilli()
		firstSeen := now - 5_000
		oldFirst := firstSeen - (24 * time.Hour).Milliseconds()

		if _, err := d.Exec(
			`INSERT INTO device_seen (mac, first_seen, last_seen, name) VALUES (?, ?, ?, '')`,
			newMAC, firstSeen, now,
		); err != nil {
			t.Fatalf("sembrar nueva MAC en device_seen: %v", err)
		}
		if err := deviceevents.Insert(d.DB, deviceevents.Event{
			TsMs: firstSeen, MAC: newMAC, RouterID: "ap-1", State: deviceevents.StateOnline,
		}); err != nil {
			t.Fatalf("sembrar evento online de nueva MAC: %v", err)
		}
		for _, o := range olds {
			last := firstSeen + o.lastDelta
			if _, err := d.Exec(
				`INSERT INTO device_seen (mac, first_seen, last_seen, name) VALUES (?, ?, ?, ?)`,
				o.mac, oldFirst, last, o.name,
			); err != nil {
				t.Fatalf("sembrar MAC anterior %s en device_seen: %v", o.mac, err)
			}
			if err := deviceevents.Insert(d.DB, deviceevents.Event{
				TsMs: last, MAC: o.mac, RouterID: "ap-1", State: deviceevents.StateOffline,
			}); err != nil {
				t.Fatalf("sembrar evento offline de MAC anterior %s: %v", o.mac, err)
			}
		}

		l := liveTestLive()
		l.db = d
		dev := newDev("")
		dev.FirstSeenMs = firstSeen
		return l, dev
	}

	t.Run("una candidata con nombre", func(t *testing.T) {
		l, dev := setup(t, []oldSeed{{mac: oldMAC1, name: "Tablet", lastDelta: 2}})
		// Mientras la MAC anterior sigue online en el AP, la alerta sale sin previousName.
		oldOnline := Device{MAC: oldMAC1, Name: "Tablet", RouterID: "ap-1", Online: true, Band: "5 GHz", RandomMAC: true}
		l.trackUnknownDevices([]Device{oldOnline}, nil) // siembra
		for range l.unknownGraceNum {
			l.trackUnknownDevices([]Device{oldOnline, dev}, nil)
		}
		list := l.engine.List()
		if len(list) != 1 {
			t.Fatalf("alertas tras gracia: %d, esperaba 1", len(list))
		}
		firstID := list[0].ID
		if list[0].Vars["previousName"] != "" {
			t.Fatalf("con la anterior aún online no debía asignar previousName: %+v", list[0].Vars)
		}

		// Al siguiente tick la anterior ya está offline: la alerta se enmienda en sitio.
		l.trackUnknownDevices([]Device{dev}, nil)
		list = l.engine.List()
		if len(list) != 1 {
			t.Fatalf("alertas tras rotación: %d, esperaba 1", len(list))
		}
		got := list[0]
		if got.ID != firstID {
			t.Fatalf("ID = %q, esperaba el mismo %q", got.ID, firstID)
		}
		if got.Vars["previousName"] != "Tablet" || got.Vars["previousMac"] != oldMAC1.String() {
			t.Fatalf("vars inesperadas: %+v", got.Vars)
		}
		if want := "Probably Tablet with a new MAC"; !strings.HasPrefix(got.Description, want) {
			t.Fatalf("descripción = %q, esperaba prefijo %q", got.Description, want)
		}
	})

	t.Run("dos candidatas", func(t *testing.T) {
		l, dev := setup(t, []oldSeed{
			{mac: oldMAC1, name: "Tablet", lastDelta: -10_000},
			{mac: oldMAC2, name: "Phone", lastDelta: 5_000},
		})
		fireUnknownAlert(t, l, dev)
		l.trackUnknownDevices([]Device{dev}, nil)
		if got := l.engine.List()[0].Vars["previousName"]; got != "" {
			t.Fatalf("con dos candidatas no debía asignar previousName, obtuve %q", got)
		}
	})

	t.Run("candidata sin nombre", func(t *testing.T) {
		l, dev := setup(t, []oldSeed{{mac: oldMAC1, name: "", lastDelta: 2}})
		fireUnknownAlert(t, l, dev)
		l.trackUnknownDevices([]Device{dev}, nil)
		if got := l.engine.List()[0].Vars["previousName"]; got != "" {
			t.Fatalf("candidata sin nombre no debía asignar previousName, obtuve %q", got)
		}
	})

	t.Run("nombre generado", func(t *testing.T) {
		l, dev := setup(t, []oldSeed{{mac: oldMAC1, name: "android-1a2b3c", lastDelta: 2}})
		fireUnknownAlert(t, l, dev)
		l.trackUnknownDevices([]Device{dev}, nil)
		if got := l.engine.List()[0].Vars["previousName"]; got != "" {
			t.Fatalf("nombre generado no debía asignar previousName, obtuve %q", got)
		}
	})

	t.Run("nombre real gana", func(t *testing.T) {
		l, dev := setup(t, []oldSeed{{mac: oldMAC1, name: "Tablet", lastDelta: 2}})
		fireUnknownAlert(t, l, dev)
		l.trackUnknownDevices([]Device{dev}, nil)
		if got := l.engine.List()[0].Vars["previousName"]; got != "Tablet" {
			t.Fatalf("esperaba previousName=Tablet antes del nombre real, obtuve %q", got)
		}

		// Llega un nombre DHCP real: encabeza la descripción en lugar de «Probably …».
		l.trackUnknownDevices([]Device{newDev("iPad")}, nil)
		got := l.engine.List()[0]
		if got.Vars["name"] != "iPad" {
			t.Fatalf("name = %q, esperaba iPad", got.Vars["name"])
		}
		if want := "iPad (" + newMAC.String() + ")"; !strings.HasPrefix(got.Description, want) {
			t.Fatalf("descripción = %q, esperaba que empezara por %q", got.Description, want)
		}
	})
}
