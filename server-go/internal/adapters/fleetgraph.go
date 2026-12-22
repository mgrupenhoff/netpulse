// fleetgraph.go — árbol dirigido de la flota para atribuir los clientes
// cableados por FDB.
//
// Problema: cada unidad aprende en su FDB a todos los equipos que hay al otro
// lado de cualquiera de sus bocas, también por su uplink. Sin saber hacia
// dónde lleva cada boca, un cliente tras un switch no gestionado entre dos
// unidades se atribuía a la que lo veía en tránsito, o caía al gateway.
//
// Solución: una vez por tick se fusionan los uplinks de override, LLDP y FDB
// (mergeUplinks, sin ciclos) en un árbol con raíz en el gateway, y cada boca
// de cada unidad se clasifica en raíz (subida), interior de bajada (lleva a
// una unidad descendiente), enlace (lleva a otra unidad, sin saber hacia dónde)
// u hoja. Un sitio remoto no comparte L2 con el gateway: su árbol nace en la
// unidad que enruta su LAN (remoteSiteRoots). La clasificación se recuerda entre ticks
// (portRoleMemo) porque las entradas FDB de las propias unidades caducan. Con
// ella, resolveWiredFdb prefiere la boca hoja a la interior y la unidad más
// profunda, e inferTopologyWithGraph no infiere switches en un uplink.
package adapters

import (
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gnacho/netpulse/agent/macaddr"
)

// fleetGraph: árbol dirigido de la flota y clasificación de puertos (raíz de
// subida, interior de bajada, hoja) de un tick de sondeo. Los llamadores
// siempre pasan un grafo no nil. Un &fleetGraph{} vacío no clasifica ningún
// puerto, así que toda consulta de puerto sobre él devuelve false.
type fleetGraph struct {
	gatewayID      string
	ownerOf        map[macaddr.MAC]string        // MAC -> routerID de toda MAC de identidad de la flota
	registeredMACs []macaddr.MAC                 // MACs de routers.mac en BD
	fdbEv          map[string]topoParent         // childID -> enlace al padre según FDB (nombres del bridge)
	parent         map[string]topoParent         // childID -> uplink elegido (override > lldp > fdb)
	parentSrc      map[string]uplinkSource       // childID -> fuente ganadora de parent[childID]
	depth          map[string]int                // routerID -> saltos desde el gateway (gateway = 0)
	roles          portRoles                     // routerID -> puerto -> rol (raíz / interior de bajada)
	wired          map[macaddr.MAC]fdbAttachment // MAC de cliente -> anclaje cableado ganador del tick (resolveWiredFdb)
}

// portRole: hacia dónde lleva un puerto del router dentro de la flota. Los
// valores van de menor a mayor precedencia cuando la evidencia discrepa.
type portRole uint8

const (
	roleLeaf portRole = iota // dispositivos finales, quizá tras un switch (valor cero)
	roleLink                 // lleva a otra unidad, pero sin camino al gateway no se sabe si sube o baja
	roleDown                 // interior de bajada: lleva a una unidad descendiente
	roleRoot                 // subida: lleva hacia el gateway
)

// portRoles: routerID -> puerto -> rol. Cada puerto tiene un solo rol, así que
// no puede ser de subida y de bajada a la vez. Los puertos ausentes son hojas.
type portRoles map[string]map[string]portRole

func (pr portRoles) role(routerID, port string) portRole {
	return pr[routerID][port]
}

// hasRoot indica si se conoce el puerto de uplink de routerID.
func (pr portRoles) hasRoot(routerID string) bool {
	for _, r := range pr[routerID] {
		if r == roleRoot {
			return true
		}
	}
	return false
}

// portRoleTTL acota cuánto sobrevive un rol recordado a su última evidencia
// fresca. El propio tráfico de una unidad cableada lo renueva en casi cada
// sondeo, así que diez minutos cubren muchos sondeos perdidos y el doble del
// tiempo de caducidad del FDB. Caduca cuando la unidad desaparece o se
// recablea: el puerto de bajada obsoleto deja entonces de tratar a un cliente
// enchufado en él como tránsito de uplink. Es más corto que fdbStickyTTL
// porque, hasta que caduca, el paso 5 de buildDevicesWithGraph mantiene a ese
// cliente en la unidad que colgaba de ese puerto.
const portRoleTTL = 10 * time.Minute

type rememberedRole struct {
	role   portRole
	seenMs int64 // último tick con evidencia fresca de este rol (epoch ms)
}

// portRoleMemo (#694) conserva los roles de puerto entre ticks (routerID ->
// puerto -> rol recordado), mientras las entradas FDB de las propias unidades
// caducan entre uno y otro.
type portRoleMemo map[string]map[string]rememberedRole

// update aplica los roles frescos de un router. Un puerto raíz fresco
// sustituye a los recordados, así un uplink recableado se mueve. Fuera de eso,
// la evidencia fresca nunca degrada un rol recordado de mayor precedencia.
func (m portRoleMemo) update(routerID string, fresh map[string]portRole, nowMs int64) {
	if len(fresh) == 0 {
		return
	}
	ports := m[routerID]
	if ports == nil {
		ports = map[string]rememberedRole{}
		m[routerID] = ports
	}
	if slices.Contains(slices.Collect(maps.Values(fresh)), roleRoot) {
		for port, r := range ports {
			if r.role == roleRoot && fresh[port] != roleRoot {
				delete(ports, port)
			}
		}
	}
	for port, role := range fresh {
		if role >= ports[port].role {
			ports[port] = rememberedRole{role, nowMs}
		}
	}
}

// expire olvida los roles sin evidencia fresca durante portRoleTTL, incluidos
// los de routers que ya no están en la flota.
func (m portRoleMemo) expire(nowMs int64) {
	ttlMs := portRoleTTL.Milliseconds()
	for routerID, ports := range m {
		for port, r := range ports {
			if nowMs-r.seenMs > ttlMs {
				delete(ports, port)
			}
		}
		if len(ports) == 0 {
			delete(m, routerID)
		}
	}
}

// roles devuelve una copia de los roles recordados para el grafo de un tick.
func (m portRoleMemo) roles() portRoles {
	out := make(portRoles, len(m))
	for routerID, ports := range m {
		if len(ports) == 0 {
			continue
		}
		cp := make(map[string]portRole, len(ports))
		for port, r := range ports {
			cp[port] = r.role
		}
		out[routerID] = cp
	}
	return out
}

// isTransitPort indica si lo que se aprende en el puerto está de paso y no dice
// de qué unidad cuelga: un puerto raíz o un enlace de dirección desconocida.
func (fg *fleetGraph) isTransitPort(routerID, port string) bool {
	role := fg.roles.role(routerID, port)
	return role == roleRoot || role == roleLink
}

func (fg *fleetGraph) isDownPort(routerID, port string) bool {
	return fg.roles.role(routerID, port) == roleDown
}

// canMoveDown indica si el paso 5 de buildDevicesWithGraph puede bajar un
// cliente cableado atribuido a from hasta to, la unidad donde la memo lo vio
// por última vez: to cuelga de from y from (sondeado en fromPolled) no lo ve
// este tick en ninguna boca que no baje hacia la rama de to. La boca de la
// rama se toma de la evidencia FDB del hijo directo de from, que usa los
// nombres del bridge de from; la del uplink fusionado puede venir del PortDesc
// del LLDP, con otros nombres (#1380). Sin esa evidencia (rama desconocida)
// basta con que la boca sea de bajada.
func (fg *fleetGraph) canMoveDown(from, to string, fromPolled *routerPolled, mac macaddr.MAC) bool {
	child, below := ancestorHop(fg.parent, fg.gatewayID, from, to)
	if !below {
		return false
	}
	if fromPolled == nil {
		return true
	}
	port, inFdb := fromPolled.fdb[mac]
	if !inFdb {
		return true
	}
	if !fg.isDownPort(from, port) {
		return false
	}
	if ev, ok := fg.fdbEv[child]; ok && ev.parent == from && ev.port != "" {
		return ev.port == port
	}
	return true
}

// canInferSwitch indica si se sabe que el puerto de una unidad no gateway no
// es su uplink (o está clasificado como de bajada, o se conoce el puerto raíz
// de la unidad y ya se ha saltado).
func (fg *fleetGraph) canInferSwitch(routerID, port string) bool {
	return fg.roles.role(routerID, port) == roleDown || fg.roles.hasRoot(routerID)
}

// blindBranchPorts: bocas de las unidades por encima de cada unidad sin FDB
// este tick. Esa unidad no puede descontar sus propios clientes hoja, así que
// lo que se aprende en esas bocas no se ancla como residuo interior.
func (fg *fleetGraph) blindBranchPorts(polled map[string]*routerPolled) map[routerPort]bool {
	blocked := map[routerPort]bool{}
	for v := range fg.parent {
		if p := polled[v]; p != nil && p.fdb != nil {
			continue
		}
		for _, ev := range uplinkChain(fg.parent, v) {
			if ev.port != "" {
				blocked[routerPort{ev.parent, ev.port}] = true
			}
		}
	}
	return blocked
}

// attachmentAt: el anclaje que ofrece la boca port de routerID a un cliente
// cableado, o false si esa boca no ancla clientes: una de tránsito, la wan, un
// backhaul bat* (#2154: las MACs que aprende vienen de nodos remotos de la
// malla BATMAN) o una boca interior bloqueada (blindBranchPorts).
func (fg *fleetGraph) attachmentAt(routerID, port string, blocked map[routerPort]bool) (fdbAttachment, bool) {
	if port == "" || port == "wan" || fg.isTransitPort(routerID, port) || isBatadvBackhaulPort(port) {
		return fdbAttachment{}, false
	}
	leaf := !fg.isDownPort(routerID, port)
	if !leaf && blocked[routerPort{routerID, port}] {
		return fdbAttachment{}, false
	}
	return fdbAttachment{routerID: routerID, port: port, leaf: leaf, depth: fg.depth[routerID]}, true
}

func isAncestor(parent map[string]topoParent, gatewayID, cand, rid string) bool {
	_, ok := ancestorHop(parent, gatewayID, cand, rid)
	return ok
}

// ancestorHop indica si cand es ancestro de rid y devuelve el hijo directo de
// cand en la rama que baja hacia rid. El gateway cuenta como ancestro de toda
// unidad aunque la cadena de padres no llegue a él (con hijo vacío): así
// aprender la MAC del gateway marca puerto raíz en cualquier unidad, y
// aprender cualquier MAC de la flota marca puerto de bajada en el gateway.
func ancestorHop(parent map[string]topoParent, gatewayID, cand, rid string) (child string, ok bool) {
	if cand == "" || rid == "" || cand == rid {
		return "", false
	}
	for child, p := range uplinkChain(parent, rid) {
		if p.parent == cand {
			return child, true
		}
	}
	return "", cand == gatewayID
}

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

// fleetOwners reúne el mapa MAC -> routerID de toda MAC de identidad de la
// flota y la lista de MACs de routers persistidas en la BD, que reutiliza
// buildDevicesWithGraph.
func (l *Live) fleetOwners(polled map[string]*routerPolled, ids []string, routerList []Router) (map[macaddr.MAC]string, []macaddr.MAC) {
	ownerOf := map[macaddr.MAC]string{}
	setOwner := func(mac macaddr.MAC, id string, overwrite bool) {
		if mac.IsValid() && (overwrite || ownerOf[mac] == "") {
			ownerOf[mac] = id
		}
	}
	for _, r := range routerList {
		setOwner(r.MAC, r.ID, true)
	}
	l.mu.Lock()
	for id, mac := range l.routerMacs {
		setOwner(mac, id, false)
	}
	l.mu.Unlock()
	var dbRouterMACs []macaddr.MAC
	if l.db != nil {
		if rows, err := l.db.Query("SELECT id, mac FROM routers WHERE mac IS NOT NULL AND mac != ''"); err == nil {
			for rows.Next() {
				var id string
				var mac macaddr.MAC
				if rows.Scan(&id, &mac) == nil {
					setOwner(mac, id, false)
					if mac.IsValid() {
						dbRouterMACs = append(dbRouterMACs, mac)
					}
				}
			}
			rows.Close()
		}
	}
	for _, id := range ids {
		p := polled[id]
		for _, mac := range p.selfMacs {
			setOwner(mac, id, true)
		}
		setOwner(p.brMac, id, true)
	}
	return ownerOf, dbRouterMACs
}

// classifyFreshPortRoles clasifica, a partir del FDB y del árbol de uplinks de
// un tick, los puertos raíz (subida), interiores de bajada y enlaces sin
// dirección de cada unidad. Si la evidencia de un puerto discrepa, gana el rol
// de mayor precedencia.
func classifyFreshPortRoles(polled map[string]*routerPolled, ids []string, gwID string, parent map[string]topoParent, ownerOf map[macaddr.MAC]string) portRoles {
	fresh := portRoles{}
	for _, u := range ids {
		p := polled[u]
		if p == nil || p.fdb == nil {
			continue
		}
		roles := map[string]portRole{}
		mark := func(port string, role portRole) {
			if port != "" && role > roles[port] {
				roles[port] = role
			}
		}
		if u != gwID {
			mark(parent[u].childPort, roleRoot)
		}
		for _, ev := range parent {
			if ev.parent == u {
				mark(ev.port, roleDown)
			}
		}
		_, anchored := uplinkHops(gwID, u, parent)
		for mac, port := range p.fdb {
			switch owner := ownerOf[mac]; {
			case owner == "" || owner == u:
			case u != gwID && isAncestor(parent, gwID, owner, u):
				mark(port, roleRoot)
			case isAncestor(parent, gwID, u, owner):
				// Solo la MAC de un descendiente hace que un puerto sea de
				// bajada; la de un hermano o primo es tránsito que llega por el
				// uplink de u.
				mark(port, roleDown)
			case !anchored:
				// Sin camino al gateway el árbol no dice quién está encima de
				// quién, pero la boca lleva a otra unidad: no es una hoja.
				mark(port, roleLink)
			}
		}
		fresh[u] = roles
	}
	return fresh
}

// remoteSiteRoots devuelve, ordenadas, las unidades por las que entra cada sitio
// remoto (#2269): la única del sitio que declara una LAN. Con varias no se elige
// ninguna, porque un AP también puede declarar la LAN a la que pertenece. Como
// en el mapa (#2438), sin sitio en el gateway no hay sitios remotos.
func remoteSiteRoots(polled map[string]*routerPolled, gwID string) []string {
	siteOf := func(id string) string {
		if p := polled[id]; p != nil {
			return strings.TrimSpace(p.cfg.Site)
		}
		return ""
	}
	home := siteOf(gwID)
	if home == "" {
		return nil
	}
	routing := map[string][]string{} // sitio -> unidades con LAN
	for _, id := range polledIDs(polled) {
		site := siteOf(id)
		if site != "" && site != home && lanSubnetOf(polled[id].networks) != "" {
			routing[site] = append(routing[site], id)
		}
	}
	var roots []string
	for _, ids := range routing {
		if len(ids) == 1 {
			roots = append(roots, ids[0])
		}
	}
	slices.Sort(roots)
	return roots
}

// buildFleetGraph construye el árbol dirigido de la flota y clasifica los
// puertos del bridge de cada unidad en raíz (subida) e interiores de bajada,
// combinando las observaciones frescas con la memo persistente de roles. nowMs
// fecha la evidencia fresca y caduca los roles obsoletos.
func (l *Live) buildFleetGraph(polled map[string]*routerPolled, routerList []Router, overrides []TopologyOverride, nowMs int64) *fleetGraph {
	ids := polledIDs(polled)

	gwID := ""
	l.mu.Lock()
	if l.gatewayCfg != nil {
		gwID = l.gatewayCfg.ID
	}
	l.mu.Unlock()
	if gwID == "" {
		if gw := pickGatewayCfg(polled); gw != nil {
			gwID = gw.ID
		}
	}

	if len(routerList) == 0 {
		routerList = make([]Router, 0, len(ids))
		for _, id := range ids {
			routerList = append(routerList, Router{ID: id, MAC: polled[id].brMac})
		}
	}
	if overrides == nil && l.db != nil {
		overrides = loadTopologyOverrides(l.db)
	}

	// #1279: uplinks resueltos por LLDP (regla de puerto raíz). Se calcula ANTES
	// que la FDB para sembrar profundidades: un switch core cuya MAC de chasis
	// nadie aprende no tiene candidato padre por FDB y, sin semilla, su
	// profundidad queda desconocida y las unidades cableadas en él caen al gateway.
	lldpEv := fleetLldpEvidence(polled, gwID)
	seedDepth := uplinkDepths(gwID, ids, lldpEv)
	// La raíz de un sitio remoto tampoco tiene padre por FDB: nadie del L2 del
	// gateway la aprende. Con su profundidad sembrada, el resto del sitio cuelga
	// de ella.
	for _, id := range remoteSiteRoots(polled, gwID) {
		if _, known := seedDepth[id]; !known {
			seedDepth[id] = 1
		}
	}
	// MACs registradas (routers.mac): permiten a fleetFdbEvidence anclar
	// unidades sin bridge MAC utilizable (DSM: docker0 en bridgeDetect, sin
	// lldpd) desde el FDB del switch que aprende su NIC (p. ej. NAS en xg4).
	registeredMacs := make(map[string]macaddr.MAC, len(routerList))
	for _, r := range routerList {
		if r.MAC.IsValid() {
			registeredMacs[r.ID] = r.MAC
		}
	}
	fdbEv := fleetFdbEvidence(polled, gwID, registeredMacs, seedDepth)
	// #1321: los attaches manuales (#142) cuya MAC es la bridge de una unidad
	// de flota fijan su uplink por encima de toda inferencia.
	overrideEv := fleetOverrideEvidence(overrides, routerList)

	ownerOf, dbRouterMACs := l.fleetOwners(polled, ids, routerList)
	parent, parentSrc := mergeUplinks(gwID, fdbEv, lldpEv, overrideEv)

	depth := make(map[string]int, len(ids))
	if gwID != "" {
		depth[gwID] = 0
	}
	for _, u := range ids {
		if u == gwID {
			continue
		}
		// Sin camino al gateway, uplinkHops cuenta un salto extra como si colgara de él.
		depth[u], _ = uplinkHops(gwID, u, parent)
	}

	fresh := classifyFreshPortRoles(polled, ids, gwID, parent, ownerOf)

	l.mu.Lock()
	if l.portRoleMemo == nil {
		l.portRoleMemo = portRoleMemo{}
	}
	for u, roles := range fresh {
		l.portRoleMemo.update(u, roles, nowMs)
	}
	l.portRoleMemo.expire(nowMs)
	roles := l.portRoleMemo.roles()
	l.mu.Unlock()

	fg := &fleetGraph{
		gatewayID:      gwID,
		ownerOf:        ownerOf,
		registeredMACs: dbRouterMACs,
		fdbEv:          fdbEv,
		parent:         parent,
		parentSrc:      parentSrc,
		depth:          depth,
		roles:          roles,
	}
	fg.wired = resolveWiredFdb(polled, fg)
	return fg
}
