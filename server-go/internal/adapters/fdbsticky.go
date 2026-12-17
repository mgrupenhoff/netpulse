// fdbsticky.go — memoria pegajosa del puerto FDB (issue #656).
//
// Problema: las entradas del bridge FDB caducan (~5 min) y los dispositivos
// callados (AV: TV, receptor, shield…) pierden su evidencia de puerto entre
// ticks aunque sigan online (ARP). El mapa los re-anclaba al gateway y
// "saltaban" del switch inferido donde están cableados físicamente.
//
// Solución: recordar la última boca REAL donde se vio cada MAC (fdbMemo, con
// TTL). La memo se usa como OVERLAY de inferTopology, SOLO para MACs que el
// FDB actual ya no tiene, y en el paso 5 de buildDevicesWithGraph para corregir
// la atribución de los clientes cableados cuando una unidad ancestro solo los
// ve en tránsito o por ARP (#678). La memo nunca crea presencia: si el
// dispositivo no está online por sí mismo (wireless/FDB/ARP), no se dibuja. El
// FDB real siempre manda sobre el recuerdo.
package adapters

import (
	"maps"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
)

// fdbStickyTTL: frescura de la memo. Los dispositivos AV despiertan y hablan
// (refrescando la memo) mucho antes; 30 min es un margen holgado que además
// acota el efecto de un dispositivo cambiado de boca.
const fdbStickyTTL = 30 * time.Minute

// fdbPortMemo: última boca real donde el FDB vio una MAC.
type fdbPortMemo struct {
	routerID string
	port     string
	ts       int64 // epoch ms
	leaf     bool  // true si se aprendió en un puerto hoja y no en un enlace interior
}

// expired indica si la memo ya no vale a nowMs (pasó fdbStickyTTL).
func (m fdbPortMemo) expired(nowMs int64) bool {
	return nowMs-m.ts > fdbStickyTTL.Milliseconds()
}

// fdbAttachment: candidato a anclaje cableado de una MAC de cliente, la boca
// donde una unidad la aprendió este tick. leaf indica una boca hoja (no
// lleva a otra unidad de la flota); depth son los saltos de la unidad hasta el
// gateway (gateway = 0). beats elige entre candidatos.
type fdbAttachment struct {
	routerID string
	port     string
	leaf     bool
	depth    int
}

// beats indica si a es mejor anclaje que b para la misma MAC de cliente:
// boca hoja gana a interior; no-gateway gana a gateway; mayor profundidad
// gana a menor; empate por routerID.
func (a fdbAttachment) beats(b fdbAttachment, gatewayID string) bool {
	if a.leaf != b.leaf {
		return a.leaf
	}
	if (a.routerID == gatewayID) != (b.routerID == gatewayID) {
		return a.routerID != gatewayID
	}
	if a.depth != b.depth {
		return a.depth > b.depth
	}
	return a.routerID < b.routerID
}

// resolveWiredFdb resuelve cada MAC de cliente vista este tick en el FDB de
// alguna unidad a un único anclaje ganador (routerID, puerto) usando el árbol
// de conexiones de la flota.
func resolveWiredFdb(polled map[string]*routerPolled, fg *fleetGraph) map[macaddr.MAC]fdbAttachment {
	blocked := fg.blindBranchPorts(polled)
	out := map[macaddr.MAC]fdbAttachment{}
	for routerID, p := range polled {
		if p == nil {
			continue
		}
		for mac, port := range p.fdb {
			if fg.ownerOf[mac] != "" {
				continue
			}
			cand, ok := fg.attachmentAt(routerID, port, blocked)
			if !ok {
				continue
			}
			if cur, exists := out[mac]; !exists || cand.beats(cur, fg.gatewayID) {
				out[mac] = cand
			}
		}
	}
	return out
}

// updateFdbMemoWithGraph refresca la memo sticky del FDB con los anclajes
// resueltos en este tick y poda las entradas caducadas (#656, #678, #694).
func (l *Live) updateFdbMemoWithGraph(polled map[string]*routerPolled, fg *fleetGraph, nowMs int64) map[macaddr.MAC]fdbPortMemo {
	online := map[macaddr.MAC]bool{}
	for _, p := range polled {
		if p == nil {
			continue
		}
		for mac := range p.arp {
			online[mac] = true
		}
		for _, le := range p.leases {
			if le.MAC.IsValid() {
				online[le.MAC] = true
			}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fdbMemo == nil {
		l.fdbMemo = map[macaddr.MAC]fdbPortMemo{}
	}
	// Una memo hoja vigente no se pisa con un residuo interior cuando un cliente
	// callado caduca en su puerto hoja antes de que el switch de arriba lo olvide.
	for mac, att := range fg.wired {
		prev, exists := l.fdbMemo[mac]
		if !exists || prev.expired(nowMs) || att.leaf || !prev.leaf {
			l.fdbMemo[mac] = fdbPortMemo{
				routerID: att.routerID,
				port:     att.port,
				ts:       nowMs,
				leaf:     att.leaf,
			}
		}
	}
	for mac, m := range l.fdbMemo {
		if m.expired(nowMs) {
			if online[mac] {
				// #694: el device sigue online (ARP/lease) aunque no hable por
				// FDB: refresca la memo para que un cliente callado conserve su
				// boca en vez de caducar y caer al fallback del gateway.
				m.ts = nowMs
				l.fdbMemo[mac] = m
				continue
			}
			delete(l.fdbMemo, mac)
		}
	}
	// Una copia: los llamadores la leen tras soltar l.mu mientras otras
	// peticiones siguen actualizando la memo.
	return maps.Clone(l.fdbMemo)
}

// overlayStickyFdb devuelve una copia de `polled` donde cada router lleva, ADEMÁS
// de su FDB real, las MACs recordadas (memo fresca) que ya no estén presentes.
// Función pura: no toca polled ni memo. Solo la usa inferTopology.
func overlayStickyFdb(polled map[string]*routerPolled, memo map[macaddr.MAC]fdbPortMemo, nowMs int64) map[string]*routerPolled {
	out := make(map[string]*routerPolled, len(polled))
	for id, p := range polled {
		np := *p // shallow copy: solo se sustituye fdb (map propio)
		nf := make(map[macaddr.MAC]string, len(p.fdb)+4)
		for k, v := range p.fdb {
			nf[k] = v
		}
		np.fdb = nf
		out[id] = &np
	}
	ttlMs := fdbStickyTTL.Milliseconds()
	for mac, m := range memo {
		if nowMs-m.ts > ttlMs {
			continue
		}
		p, ok := out[m.routerID]
		if !ok {
			continue // el router ya no está en la flota
		}
		if _, exists := p.fdb[mac]; exists {
			continue // el FDB real manda
		}
		p.fdb[mac] = m.port
	}
	return out
}
