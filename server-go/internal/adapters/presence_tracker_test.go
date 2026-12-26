package adapters

import (
	"reflect"
	"slices"
	"testing"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

// presenceTick: los dispositivos de un ciclo del poller y los eventos que
// se esperan de él.
type presenceTick struct {
	devices []Device
	want    []string // eventos esperados en este tick como "estado@router"
}

// wifiDevice: un cliente online visto por un AP.
func wifiDevice(mac, routerID, band string, sig *int) Device {
	return Device{
		MAC:       macaddr.MustParse(mac),
		RouterID:  routerID,
		Online:    true,
		Band:      band,
		SignalDbm: sig,
	}
}

// formatPresenceEvents resume los eventos como "estado@router" en orden, para
// que cada escenario se lea como una línea de tiempo (ticks → eventos).
func formatPresenceEvents(events []deviceevents.Event) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.State+"@"+ev.RouterID)
	}
	return out
}

// TestPresenceTrackerTimelines recorre como líneas de tiempo (ticks → eventos)
// las reglas de transición de presenceTracker sin base de datos ni Live.
func TestPresenceTrackerTimelines(t *testing.T) {
	const (
		mac1 = "AA:BB:CC:DD:EE:01"
		mac2 = "AA:BB:CC:DD:EE:02"
	)
	wifiRT1 := wifiDevice(mac1, "rt1", "5 GHz", intPtr(-45))
	wifi24RT1 := wifiDevice(mac1, "rt1", "2.4 GHz", intPtr(-50))
	cableRT1 := Device{MAC: macaddr.MustParse(mac2), RouterID: "rt1", Online: true, Band: "cable"}
	arpGW := Device{MAC: macaddr.MustParse(mac1), RouterID: "gw", Online: true, Band: "—"}
	wifiAP1 := wifiDevice(mac1, "ap1", "5 GHz", intPtr(-48))
	wifiAP2 := wifiDevice(mac1, "ap2", "5 GHz", nil)
	noBandWithSig := wifiDevice(mac1, "ap1", "—", intPtr(-55))

	cases := []struct {
		name  string
		ticks []presenceTick
	}{
		{
			// El primer ciclo solo siembra el estado (evita la avalancha de arranque).
			name: "anti-arranque no emite en el primer ciclo",
			ticks: []presenceTick{
				{devices: []Device{wifiRT1}},
			},
		},
		{
			// Un tick perdido aislado (poller lento) se perdona; 3 seguidos emiten offline.
			name: "transición a offline tras 3 ticks sin verse",
			ticks: []presenceTick{
				{devices: []Device{wifiRT1}},    // siembra
				{devices: []Device{wifiRT1}},    // sigue online
				{},                              // 1 tick perdido: no dispara offline
				{devices: []Device{wifiRT1}},    // vuelve a verse: reinicia ausencias
				{},                              // ausencia 1
				{},                              // ausencia 2
				{want: []string{"offline@rt1"}}, // ausencia 3 → offline
			},
		},
		{
			// Tras quedar offline, reaparecer en un ciclo posterior emite online.
			name: "online al reaparecer tras offline",
			ticks: []presenceTick{
				{devices: []Device{wifi24RT1}}, // siembra
				{},
				{},
				{want: []string{"offline@rt1"}},
				{devices: []Device{wifi24RT1}, want: []string{"online@rt1"}},
			},
		},
		{
			// Una MAC ya declarada offline no re-emite offline mientras siga ausente.
			name: "no repite offline en ciclos posteriores",
			ticks: []presenceTick{
				{devices: []Device{wifiRT1}}, // siembra
				{},
				{},
				{want: []string{"offline@rt1"}},
				{},
				{},
			},
		},
		{
			// Los dispositivos cableados (FDB volátil) se ignoran siempre.
			name: "ignora dispositivos cableados",
			ticks: []presenceTick{
				{}, // siembra vacía para verificar que tampoco emite online
				{devices: []Device{cableRT1}},
				{},
				{},
				{},
			},
		},
		{
			// Un cliente visto solo por DHCP/ARP (banda "—" en gateway) espera a
			// que su AP informe la asociación WiFi.
			name: "espera a la asociación WiFi antes de registrar presencia",
			ticks: []presenceTick{
				{},
				{devices: []Device{arpGW}},
				{devices: []Device{wifiAP1}, want: []string{"online@ap1"}},
			},
		},
		{
			// Pasar a otro AP abre un tramo nuevo bajo ese AP; seguir en el mismo
			// no emite nada.
			name: "registra cambio de AP y silencia permanencia en el mismo",
			ticks: []presenceTick{
				{},
				{devices: []Device{wifiAP1}, want: []string{"online@ap1"}},
				{devices: []Device{wifiAP1}},
				{devices: []Device{wifiAP2}, want: []string{"online@ap2"}},
				{devices: []Device{wifiAP2}},
			},
		},
		{
			// Banda "—" (wl sin canal) con señal sigue probando asociación WiFi.
			name: "banda desconocida con señal cuenta como asociación WiFi",
			ticks: []presenceTick{
				{},
				{devices: []Device{noBandWithSig}, want: []string{"online@ap1"}},
			},
		},
		{
			// El offline se registra bajo el AP del tramo abierto.
			name: "offline se registra bajo el AP del tramo abierto",
			ticks: []presenceTick{
				{},
				{devices: []Device{wifiAP1}, want: []string{"online@ap1"}},
				{},
				{},
				{want: []string{"offline@ap1"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newPresenceTracker()
			for i, tick := range tc.ticks {
				nowMs := int64(i+1) * 4000
				got := formatPresenceEvents(tr.observe(tick.devices, nowMs))
				if !slices.Equal(got, tick.want) {
					t.Fatalf("tick %d: eventos = %v, esperaba %v", i+1, got, tick.want)
				}
			}
		})
	}
}

// TestPresenceTrackerPrune reproduce el bug #206: el mapa de presencia crecía
// sin límite con cada MAC wireless histórica. Tras pruneAfter ticks sin verse,
// la MAC debe eliminarse del mapa.
func TestPresenceTrackerPrune(t *testing.T) {
	tr := newPresenceTracker()
	tr.pruneAfter = 5 // bajar el umbral para el test
	d := wifiDevice("AA:BB:CC:DD:EE:03", "rt1", "5 GHz", nil)

	if evs := tr.observe([]Device{d}, 1000); len(evs) != 0 {
		t.Fatalf("siembra: eventos = %v, esperaba 0", formatPresenceEvents(evs))
	}
	if _, ok := tr.clients[d.MAC]; !ok {
		t.Fatal("la MAC debería estar en clients tras sembrar")
	}

	// 5 ticks vacíos: en el 3º pasa a offline y en el 5º se poda del mapa.
	for i := 1; i <= 5; i++ {
		evs := tr.observe(nil, int64(i)*1000+1000)
		var want []string
		if i == 3 {
			want = []string{"offline@rt1"}
		}
		if got := formatPresenceEvents(evs); !slices.Equal(got, want) {
			t.Fatalf("tick vacío %d: eventos = %v, esperaba %v", i, got, want)
		}
	}

	if _, ok := tr.clients[d.MAC]; ok {
		t.Fatal("tras la poda la MAC debería haber desaparecido del mapa de presencia")
	}
}

// TestPresenceTrackerEventFieldsAndOrder verifica que cada evento lleve sus
// campos completos (TsMs, MAC, RouterID, State y SignalDbm solo en online) y
// que salgan primero los dispositivos vistos en orden de entrada y luego los
// offline.
func TestPresenceTrackerEventFieldsAndOrder(t *testing.T) {
	tr := newPresenceTracker()
	leaving := wifiDevice("AA:BB:CC:DD:EE:01", "ap1", "5 GHz", intPtr(-45))
	first := wifiDevice("AA:BB:CC:DD:EE:02", "ap2", "5 GHz", intPtr(-60))
	second := wifiDevice("AA:BB:CC:DD:EE:03", "ap1", "2.4 GHz", intPtr(-52))

	tr.observe([]Device{leaving}, 1000) // siembra
	tr.observe(nil, 5000)               // ausencia 1
	tr.observe(nil, 9000)               // ausencia 2

	// En el tick 4 entran first y second mientras leaving cumple su 3ª ausencia.
	got := tr.observe([]Device{first, second}, 13000)
	want := []deviceevents.Event{
		{TsMs: 13000, MAC: first.MAC, RouterID: "ap2", State: deviceevents.StateOnline, SignalDbm: first.SignalDbm},
		{TsMs: 13000, MAC: second.MAC, RouterID: "ap1", State: deviceevents.StateOnline, SignalDbm: second.SignalDbm},
		{TsMs: 13000, MAC: leaving.MAC, RouterID: "ap1", State: deviceevents.StateOffline, SignalDbm: nil},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("eventos = %+v, esperaba %+v", got, want)
	}
}
