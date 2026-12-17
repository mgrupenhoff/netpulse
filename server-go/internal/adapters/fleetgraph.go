// fleetgraph.go — árbol dirigido de la flota.
//
// Los uplinks de override, LLDP y FDB se fusionan una sola vez por tick
// (mergeUplinks, sin ciclos) en un árbol con raíz en el gateway, del que
// salen las profundidades de cada unidad (uplinkDepths).
package adapters

import (
	"iter"
	"maps"
	"slices"
)

// uplinkSource identifica qué capa de evidencia ganó el uplink en mergeUplinks,
// ordenada de menor a mayor precedencia.
type uplinkSource int

const (
	uplinkSrcFdb uplinkSource = iota
	uplinkSrcLldp
	uplinkSrcOverride
)

// mergeUplinks elige el uplink de cada unidad por precedencia: override >
// lldp > fdb (la misma de BuildTopoSemantics) y devuelve también la fuente
// ganadora de cada unidad. Descarta el gateway, los padres vacíos y los
// autoenlaces. Un override sin puerto hereda port y childPort de la evidencia
// que pisa solo si apunta al mismo padre: con otro padre ese puerto es de otra
// unidad.
//
// Cada fuente por separado no tiene ciclos, pero la mezcla sí puede tenerlos
// (p. ej. un override viejo tras recablear contradice al LLDP y a la FDB). En
// cada ciclo, las unidades cuyo uplink viene de la fuente más fuerte del
// ciclo bajan a su siguiente fuente; sin más fuentes se quedan sin uplink.
func mergeUplinks(gwID string, fdbEv, lldpEv, overrideEv map[string]topoParent) (map[string]topoParent, map[string]uplinkSource) {
	sources := []map[string]topoParent{fdbEv, lldpEv, overrideEv} // de menor a mayor precedencia
	valid := func(rid string, ev topoParent) bool {
		return rid != gwID && ev.parent != "" && ev.parent != rid
	}
	// pick: el uplink de rid desde la fuente lvl o, si no lo tiene, desde la
	// más fuerte por debajo. Devuelve también el nivel elegido.
	var pick func(rid string, lvl uplinkSource) (topoParent, uplinkSource, bool)
	pick = func(rid string, lvl uplinkSource) (topoParent, uplinkSource, bool) {
		for ; lvl >= uplinkSrcFdb; lvl-- {
			ev, ok := sources[lvl][rid]
			if !ok || !valid(rid, ev) {
				continue
			}
			if lvl != uplinkSrcOverride {
				return ev, lvl, true // LLDP pisa la FDB entera (#1279)
			}
			if old, _, ok := pick(rid, lvl-1); ok {
				ev = ev.inheritPorts(old)
			}
			return ev, lvl, true
		}
		return topoParent{}, -1, false
	}

	ids := map[string]bool{}
	for _, src := range sources {
		for rid := range src {
			ids[rid] = true
		}
	}
	sorted := slices.Sorted(maps.Keys(ids))
	parent := map[string]topoParent{}
	level := map[string]uplinkSource{}
	for _, rid := range sorted {
		if ev, lvl, ok := pick(rid, uplinkSrcOverride); ok {
			parent[rid] = ev
			level[rid] = lvl
		}
	}

	// Cada pasada con degradaciones baja de nivel o quita al menos un uplink,
	// así que el bucle termina cuando no queda ningún ciclo.
	for {
		var demote []string
		for _, rid := range sorted {
			cyc := uplinkCycle(parent, rid)
			if cyc == nil {
				continue
			}
			top := uplinkSource(-1)
			for _, m := range cyc {
				top = max(top, level[m])
			}
			if level[rid] == top {
				demote = append(demote, rid)
			}
		}
		if len(demote) == 0 {
			break
		}
		for _, rid := range demote {
			if ev, lvl, ok := pick(rid, level[rid]-1); ok {
				parent[rid] = ev
				level[rid] = lvl
			} else {
				delete(parent, rid)
				delete(level, rid)
			}
		}
	}
	return parent, level
}

// uplinkChain recorre la cadena de uplinks desde rid hacia el gateway y da
// cada salto como (hijo, enlace a su padre). Para cuando una unidad no tiene
// padre; el tope de len(parent)+1 saltos corta un ciclo.
func uplinkChain(parent map[string]topoParent, rid string) iter.Seq2[string, topoParent] {
	return func(yield func(string, topoParent) bool) {
		cur := rid
		for step := 0; step <= len(parent); step++ {
			p, ok := parent[cur]
			if !ok || p.parent == "" || !yield(cur, p) {
				return
			}
			cur = p.parent
		}
	}
}

// uplinkCycle devuelve las unidades del ciclo de uplinks por el que pasa rid,
// o nil si subiendo desde rid no se vuelve a rid.
func uplinkCycle(parent map[string]topoParent, rid string) []string {
	cyc := []string{rid}
	for _, p := range uplinkChain(parent, rid) {
		if p.parent == rid {
			return cyc
		}
		cyc = append(cyc, p.parent)
	}
	return nil
}

// uplinkHops cuenta los saltos de u hasta el gateway subiendo por parent.
// anchored dice si la cadena llega al gateway. Si se corta antes, la unidad
// de arriba cuenta un salto más, como si colgara del gateway. El tope de
// pasos corta un ciclo.
func uplinkHops(gwID, u string, parent map[string]topoParent) (hops int, anchored bool) {
	top := u
	for _, p := range uplinkChain(parent, u) {
		hops++
		if p.parent == gwID {
			return hops, true
		}
		top = p.parent
	}
	// Cadena cortada (no un ciclo): la unidad de arriba cuelga del gateway.
	if up := parent[top]; up.parent == "" && top != gwID {
		hops++
	}
	return hops, false
}

// uplinkDepths: saltos hasta el gateway (gateway = 0) de las unidades de ids
// cuya cadena de uplinks llega a él. Las que no llegan quedan fuera del mapa.
func uplinkDepths(gwID string, ids []string, parent map[string]topoParent) map[string]int {
	depth := map[string]int{}
	if gwID != "" {
		depth[gwID] = 0
	}
	for _, u := range ids {
		if u == gwID {
			continue
		}
		if hops, anchored := uplinkHops(gwID, u, parent); anchored {
			depth[u] = hops
		}
	}
	return depth
}
