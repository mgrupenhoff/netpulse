package adapters

import (
	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/server-go/internal/deviceevents"
)

const (
	defaultPresenceOfflineAfter = 3    // ticks seguidos sin verse antes de declarar offline
	defaultPresencePruneAfter   = 2000 // ticks sin verse que eliminan la MAC (~2 h a 5 s/tick, #206)
)

// presenceState guarda el estado de presencia WiFi de una MAC entre ticks
// (issue #184). Agrupa online, AP del tramo abierto y ausencias en una sola
// entrada para no sincronizar tres mapas paralelos.
type presenceState struct {
	online bool
	ap     string // AP bajo el que se abrió el tramo ("" si !online)
	misses int    // ticks seguidos sin verse (umbral offline y luego poda)
}

// presenceTracker decide las transiciones online/offline de clientes con
// asociación WiFi a partir de ciclos sucesivos del poller (issue #184).
// No toma locks ni toca la base de datos: el llamador serializa las llamadas
// a observe y persiste los eventos devueltos.
type presenceTracker struct {
	seeded       bool // false hasta completar el primer ciclo (anti-arranque)
	clients      map[macaddr.MAC]presenceState
	offlineAfter int // ticks sin verse antes de declarar offline
	pruneAfter   int // ticks sin verse tras los que se borra la MAC (0 = desactivada)
}

// newPresenceTracker crea un tracker con los umbrales por defecto.
func newPresenceTracker() *presenceTracker {
	return &presenceTracker{
		clients:      map[macaddr.MAC]presenceState{},
		offlineAfter: defaultPresenceOfflineAfter,
		pruneAfter:   defaultPresencePruneAfter,
	}
}

// observe procesa la foto de dispositivos de un ciclo y devuelve las
// transiciones online/offline que correspondan (issue #184), primero las de
// dispositivos vistos (en orden de entrada) y después los offline.
//
//   - Filtro: solo clientes con hasWifiAssociation. El FDB de cableados es
//     volátil (falsos offline), y un cliente visto solo por DHCP/ARP (banda
//     "—") lleva el gateway como router: se espera a que su AP lo informe.
//   - Cambio de AP: un cliente online visto bajo otro AP emite un nuevo online
//     bajo ese AP (los APs sin feed de roaming no dan otra señal del cambio).
//   - Offline: hace falta `offlineAfter` ticks seguidos sin verse; el evento
//     se registra bajo el AP del tramo abierto y sin señal (SignalDbm nil).
//   - Anti-arranque: el primer ciclo solo puebla el estado (no emite online).
//   - Poda (#206): tras `pruneAfter` ticks sin verse (0 = desactivada) la MAC
//     se elimina del mapa para acotar la memoria.
func (t *presenceTracker) observe(devices []Device, nowMs int64) []deviceevents.Event {
	var events []deviceevents.Event
	seen := make(map[macaddr.MAC]bool, len(devices))
	for _, d := range devices {
		if !d.Online || !hasWifiAssociation(d) {
			continue
		}
		seen[d.MAC] = true
		st := t.clients[d.MAC]
		movedAP := st.online && st.ap != d.RouterID
		if t.seeded && (!st.online || movedAP) {
			events = append(events, deviceevents.Event{
				TsMs:      nowMs,
				MAC:       d.MAC,
				RouterID:  d.RouterID,
				State:     deviceevents.StateOnline,
				SignalDbm: d.SignalDbm,
			})
		}
		t.clients[d.MAC] = presenceState{online: true, ap: d.RouterID}
	}
	for mac, st := range t.clients {
		if seen[mac] {
			continue
		}
		st.misses++
		if st.online && st.misses >= t.offlineAfter {
			events = append(events, deviceevents.Event{
				TsMs:     nowMs,
				MAC:      mac,
				RouterID: st.ap,
				State:    deviceevents.StateOffline,
			})
			st.online = false
			st.ap = ""
		}
		if t.pruneAfter > 0 && st.misses >= t.pruneAfter {
			delete(t.clients, mac)
			continue
		}
		t.clients[mac] = st
	}
	t.seeded = true
	return events
}
