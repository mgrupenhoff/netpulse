package adapters

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/gnacho/netpulse/agent/macaddr"
)

var (
	siteMacRoot = macaddr.MustParse("AA:BB:CC:00:01:01")
	siteMacAP   = macaddr.MustParse("AA:BB:CC:00:01:02")
	siteMacFar  = macaddr.MustParse("AA:BB:CC:00:01:03")

	siteRootCli1 = macaddr.MustParse("10:00:00:00:01:01")
	siteRootCli2 = macaddr.MustParse("20:00:00:00:01:02")
	siteAPCli1   = macaddr.MustParse("10:00:00:00:02:01")
	siteAPCli2   = macaddr.MustParse("20:00:00:00:02:02")
	siteFarCli   = macaddr.MustParse("10:00:00:00:03:01")
	siteMidCli1  = macaddr.MustParse("10:00:00:00:04:01")
	siteMidCli2  = macaddr.MustParse("20:00:00:00:04:02")
)

// remoteSitePolled: un gateway y, tras un túnel que no comparte L2 con él, la
// cadena router (root) -lan2- AP (ap) -lan3- AP (far). Los siteMidCli cuelgan de
// un switch no gestionado entre el router y el primer AP. Las unidades no llevan
// sitio ni el router declara su salida: eso lo añade labelRemoteSite.
func remoteSitePolled(ids remoteSiteIDs) map[string]*routerPolled {
	return map[string]*routerPolled{
		"gateway": {
			cfg: RouterConfig{ID: "gateway", IsGateway: true}, brMac: fgMacGW,
			fdb: map[macaddr.MAC]string{fgMacGwCli: "lan1"},
		},
		ids.root: {
			cfg: RouterConfig{ID: ids.root}, brMac: siteMacRoot,
			fdb: map[macaddr.MAC]string{
				siteRootCli1: "lan3", siteRootCli2: "lan3",
				siteMacAP: "lan2", siteAPCli1: "lan2", siteAPCli2: "lan2",
				siteMacFar: "lan2", siteFarCli: "lan2", siteMidCli1: "lan2", siteMidCli2: "lan2",
			},
			arp: map[macaddr.MAC]string{
				siteRootCli1: "192.0.2.11", siteRootCli2: "192.0.2.12",
				siteAPCli1: "192.0.2.21", siteAPCli2: "192.0.2.22", siteFarCli: "192.0.2.31",
				siteMidCli1: "192.0.2.41", siteMidCli2: "192.0.2.42",
			},
		},
		ids.ap: {
			cfg: RouterConfig{ID: ids.ap}, brMac: siteMacAP,
			fdb: map[macaddr.MAC]string{
				siteMacRoot: "lan1", siteRootCli1: "lan1", siteRootCli2: "lan1", siteMidCli1: "lan1", siteMidCli2: "lan1",
				siteAPCli1: "lan2", siteAPCli2: "lan2",
				siteMacFar: "lan3", siteFarCli: "lan3",
			},
		},
		ids.far: {
			cfg: RouterConfig{ID: ids.far}, brMac: siteMacFar,
			fdb: map[macaddr.MAC]string{
				siteMacRoot: "lan1", siteMacAP: "lan1", siteRootCli1: "lan1", siteRootCli2: "lan1",
				siteAPCli1: "lan1", siteAPCli2: "lan1", siteMidCli1: "lan1", siteMidCli2: "lan1",
				siteFarCli: "lan2",
			},
		},
	}
}

// labelRemoteSite etiqueta los sitios y da al router remoto una salida propia
// (la WAN), que es lo que lo identifica como raíz.
func labelRemoteSite(polled map[string]*routerPolled, rootID string) map[string]*routerPolled {
	for id, p := range polled {
		p.cfg.Site = "Away"
		if id == "gateway" {
			p.cfg.Site = "Home"
		}
	}
	polled[rootID].uplinkDevs = []string{"eth1"}
	return polled
}

func labeledSitePolled(ids remoteSiteIDs) map[string]*routerPolled {
	return labelRemoteSite(remoteSitePolled(ids), ids.root)
}

type remoteSiteIDs struct{ root, ap, far string }

// newPolledLive crea un Live que acaba de sondear a polled (recordPoll).
func newPolledLive(polled map[string]*routerPolled) *Live {
	l := NewLive(nil, nil, routersFromPolled(polled), nil)
	recordPoll(l, polled)
	return l
}

// recordPoll guarda en l un sondeo de la flota como hace pollAll: lastPolled solo
// conserva las unidades que respondieron.
func recordPoll(l *Live, polled map[string]*routerPolled) {
	l.lastPolled = polled
	maps.Copy(l.lastGoodPoll, polled)
	for id, p := range polled {
		l.routerMacs[id] = p.brMac
	}
}

// Los desempates por id no deben decidir: cada escenario corre con el router
// remoto primero y último en orden alfabético.
func forRemoteSiteIDs(t *testing.T, run func(t *testing.T, ids remoteSiteIDs)) {
	t.Helper()
	t.Run("root sorts first", func(t *testing.T) { run(t, remoteSiteIDs{"a-root", "b-ap", "c-far"}) })
	t.Run("root sorts last", func(t *testing.T) { run(t, remoteSiteIDs{"z-root", "b-ap", "a-far"}) })
}

// assertSiteClients comprueba que cada cliente del sitio remoto cuelga de la
// unidad donde está enchufado.
func assertSiteClients(t *testing.T, devs []Device, ids remoteSiteIDs) {
	t.Helper()
	assertDeviceRouters(t, devs, map[macaddr.MAC]string{
		siteRootCli1: ids.root, siteRootCli2: ids.root, siteMidCli1: ids.root, siteMidCli2: ids.root,
		siteAPCli1: ids.ap, siteAPCli2: ids.ap,
		siteFarCli: ids.far,
	})
}

func assertDists(t *testing.T, dists []DistributionNode, want ...string) {
	t.Helper()
	var got []string
	for _, dn := range dists {
		got = append(got, dn.ID)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("switches inferidos = %v, esperaba %v", got, want)
	}
}

func assertSiteTree(t *testing.T, fg *fleetGraph, ids remoteSiteIDs) {
	t.Helper()
	want := map[string]string{ids.ap: ids.root, ids.far: ids.ap}
	got := map[string]string{}
	for id, p := range fg.parent {
		if id != ids.root {
			got[id] = p.parent
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("padres = %v, esperaba %v", got, want)
	}
}

// Sin raíz conocida no hay árbol en el sitio remoto, pero una boca que aprende
// a otra unidad sigue siendo un enlace: ni ancla clientes ni infiere switches.
func TestRemoteSiteWithoutRootKeepsOwnClients(t *testing.T) {
	for _, agentOnly := range []bool{false, true} {
		name := "ssh APs"
		if agentOnly {
			name = "agent-only APs"
		}
		t.Run(name, func(t *testing.T) {
			forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
				polled := remoteSitePolled(ids)
				polled[ids.ap].cfg.AgentOnly = agentOnly
				polled[ids.far].cfg.AgentOnly = agentOnly
				l := newPolledLive(polled)
				devs, dists := runFleetGraphTick(l, polled, fgTestNow)
				assertSiteClients(t, devs, ids)
				if agentOnly {
					assertDists(t, dists, "dist-"+ids.ap+"-lan2")
				} else {
					assertDists(t, dists)
				}
			})
		})
	}
}

// Una unidad que puede inferir switches ve en su uplink MACs que nadie más
// confirma como clientes (sin ARP): no debe pintarlas como un switch propio.
func TestRemoteSiteNoPhantomSwitchOnUplink(t *testing.T) {
	for _, tt := range []struct {
		name string
		cfg  RouterConfig
	}{
		{"agent-only AP", RouterConfig{AgentOnly: true}},
		{"managed switch", RouterConfig{Type: "managed-switch"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
				polled := remoteSitePolled(ids)
				polled[ids.root].arp = nil
				// Un cliente ya atribuido al router delataría la boca como enlace.
				delete(polled[ids.ap].fdb, siteRootCli1)
				delete(polled[ids.ap].fdb, siteRootCli2)
				polled[ids.ap].cfg.AgentOnly = tt.cfg.AgentOnly
				polled[ids.ap].cfg.Type = tt.cfg.Type
				l := newPolledLive(polled)
				_, dists := runFleetGraphTick(l, polled, fgTestNow)
				assertDists(t, dists, "dist-"+ids.ap+"-lan2")
			})
		})
	}
}

// Con la raíz del sitio conocida, el sitio remoto tiene su propio árbol y el
// router remoto infiere switches en sus bocas igual que el gateway.
func TestRemoteSiteTree(t *testing.T) {
	forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
		polled := labeledSitePolled(ids)
		l := newPolledLive(polled)
		fg, built, dists := l.attributeDeviceSet(polled, testGatewayID(l, polled), nil, nil, fgTestNow)
		assertSiteTree(t, fg, ids)
		assertSiteClients(t, built.devices, ids)
		assertDists(t, dists, "dist-"+ids.root+"-lan2", "dist-"+ids.root+"-lan3", "dist-"+ids.ap+"-lan2")

		// En el mapa, nada del sitio remoto cuelga del gateway de casa.
		routers := []Router{{ID: "gateway", RoleBadge: "Principal"}, {ID: ids.root}, {ID: ids.ap}, {ID: ids.far}}
		topo := buildTopoSemantics(routers, built.devices, WireGuardStats{}, dists, "", fg.uplinks, fg.uplinkSrc)
		for _, link := range topo.Links {
			if link.Kind == "wired" && link.From == "gateway" && link.To != fgMacGwCli.DeviceID() {
				t.Errorf("cliente remoto colgado del gateway de casa: %+v", link)
			}
		}
	})
}

// Un attach manual del router remoto al gateway dice por dónde entra el sitio,
// aunque no haya etiquetas.
func TestRemoteSiteRootPinnedToGateway(t *testing.T) {
	forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
		polled := remoteSitePolled(ids)
		l := newPolledLive(polled)
		pin := []TopologyOverride{{Kind: "attach", MAC: siteMacRoot.String(), Parent: "gateway", Enabled: true}}
		fg, built, _ := l.attributeDeviceSet(polled, testGatewayID(l, polled), nil, pin, fgTestNow)
		assertSiteTree(t, fg, ids)
		assertSiteClients(t, built.devices, ids)
	})
}

// Dos vecinos LLDP no dicen cuál está encima: sin raíz conocida, el LLDP no
// orienta las bocas; con ella, la raíz nunca cuelga de sus propios APs.
func TestRemoteSiteLldpDoesNotInvertTree(t *testing.T) {
	addLldp := func(polled map[string]*routerPolled, ids remoteSiteIDs) {
		neighbor := func(port, id string, mac macaddr.MAC, portDesc string) LldpNeighbor {
			return LldpNeighbor{Port: port, Chassis: id, ChassisMac: mac, PortDesc: portDesc}
		}
		polled[ids.root].lldp = []LldpNeighbor{neighbor("lan2", ids.ap, siteMacAP, "lan1")}
		polled[ids.ap].lldp = []LldpNeighbor{
			neighbor("lan1", ids.root, siteMacRoot, "lan2"), neighbor("lan3", ids.far, siteMacFar, "lan1"),
		}
		polled[ids.far].lldp = []LldpNeighbor{neighbor("lan1", ids.ap, siteMacAP, "lan3")}
	}
	t.Run("unknown root", func(t *testing.T) {
		forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
			polled := remoteSitePolled(ids)
			addLldp(polled, ids)
			l := newPolledLive(polled)
			devs, _ := runFleetGraphTick(l, polled, fgTestNow)
			assertSiteClients(t, devs, ids)
		})
	})
	t.Run("known root whose AP aged out of its FDB", func(t *testing.T) {
		forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
			polled := labeledSitePolled(ids)
			addLldp(polled, ids)
			delete(polled[ids.root].fdb, siteMacAP)
			l := newPolledLive(polled)
			fg, built, _ := l.attributeDeviceSet(polled, testGatewayID(l, polled), nil, nil, fgTestNow)
			if p, ok := fg.parent[ids.root]; ok {
				t.Errorf("la raíz del sitio cuelga de %+v", p)
			}
			assertSiteClients(t, built.devices, ids)
		})
	})
}

// Dos sitios remotos en el mismo L2 tienen cada uno su raíz: ninguna cuelga de
// la otra ni se queda con lo que ve por el enlace entre ambas.
func TestBridgedRemoteSitesKeepBothRoots(t *testing.T) {
	routing := func(id, site string, mac macaddr.MAC, fdb map[macaddr.MAC]string) *routerPolled {
		return &routerPolled{cfg: RouterConfig{ID: id, Site: site}, brMac: mac, uplinkDevs: []string{"eth1"}, fdb: fdb}
	}
	polled := map[string]*routerPolled{
		"gateway": {cfg: RouterConfig{ID: "gateway", IsGateway: true, Site: "Home"}, brMac: fgMacGW, fdb: map[macaddr.MAC]string{}},
		"west": routing("west", "West", siteMacRoot, map[macaddr.MAC]string{
			siteMacFar: "lan1", siteFarCli: "lan1", siteRootCli1: "lan2",
		}),
		"east": routing("east", "East", siteMacFar, map[macaddr.MAC]string{
			siteMacRoot: "lan1", siteRootCli1: "lan1", siteFarCli: "lan2",
		}),
	}
	l := newPolledLive(polled)
	fg, built, _ := l.attributeDeviceSet(polled, testGatewayID(l, polled), nil, nil, fgTestNow)
	if len(fg.parent) != 0 {
		t.Errorf("padres = %v, esperaba ninguno", fg.parent)
	}
	assertDeviceRouters(t, built.devices, map[macaddr.MAC]string{siteRootCli1: "west", siteFarCli: "east"})
}

// Un AP que falla un sondeo no cede sus clientes a la unidad de arriba.
func TestMissedPollKeepsClientsOnUnit(t *testing.T) {
	const next = fgTestNow + 10_000
	for name, build := range map[string]func(remoteSiteIDs) map[string]*routerPolled{
		"remote site with root": labeledSitePolled, "remote site without root": remoteSitePolled,
	} {
		t.Run(name, func(t *testing.T) {
			forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
				polled := build(ids)
				l := newPolledLive(polled)
				runFleetGraphTick(l, polled, fgTestNow)
				missed := build(ids)
				delete(missed, ids.ap)
				recordPoll(l, missed)
				devs, _ := runFleetGraphTick(l, missed, next)
				assertSiteClients(t, devs, ids)
			})
		})
	}
}

// Los clientes de una unidad que nunca se sondea (pausada) cuelgan de la unidad
// sondeada que los ve más cerca, no del gateway.
func TestNeverPolledUnitLeavesClientsToUnitAbove(t *testing.T) {
	polled := scenarioAPolled()
	l := newPolledLive(polled)
	delete(l.lastGoodPoll, "sat")
	delete(polled, "sat")
	devs, _ := runFleetGraphTick(l, polled, fgTestNow)
	assertDeviceRouters(t, devs, map[macaddr.MAC]string{fgMacSatCli: "base", fgMacPi: "base"})
}

// Con dos routers en el sitio la raíz es ambigua, y sigue siéndolo cuando uno
// falla un sondeo: el otro no debe pasar por único.
func TestRemoteSiteAmbiguousRootSurvivesMissedPoll(t *testing.T) {
	forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
		twoRouters := func() map[string]*routerPolled {
			polled := labeledSitePolled(ids)
			polled[ids.ap].uplinkDevs = []string{"wan"}
			return polled
		}
		all := twoRouters()
		l := newPolledLive(all)
		runFleetGraphTick(l, all, fgTestNow)
		missed := twoRouters()
		delete(missed, ids.root)
		recordPoll(l, missed)
		fg := l.buildFleetGraph(missed, testGatewayID(l, missed), nil, nil, fgTestNow+10_000)
		if len(fg.treeRoots) != 1 {
			t.Errorf("treeRoots = %v tras fallar un sondeo, esperaba solo el gateway", fg.treeRoots)
		}
		devs, _ := runFleetGraphTick(l, twoRouters(), fgTestNow+20_000)
		assertSiteClients(t, devs, ids)
	})
}

// Una pausa, una baja o un cambio de sitio valen en cuanto se guardan, aunque un
// sondeo en curso vuelva a escribir el último sondeo de la unidad.
func TestSiteRootsFollowConfig(t *testing.T) {
	ids := remoteSiteIDs{"r1", "r2", "far"}
	for name, change := range map[string]func([]RouterConfig) []RouterConfig{
		"pausada": func(cfgs []RouterConfig) []RouterConfig {
			cfgs[slices.IndexFunc(cfgs, isRouter("r2"))].Disabled = true
			return cfgs
		},
		"borrada": func(cfgs []RouterConfig) []RouterConfig { return slices.DeleteFunc(cfgs, isRouter("r2")) },
		"en otro sitio": func(cfgs []RouterConfig) []RouterConfig {
			cfgs[slices.IndexFunc(cfgs, isRouter("r2"))].Site = "Home"
			return cfgs
		},
	} {
		t.Run(name, func(t *testing.T) {
			polled := labeledSitePolled(ids)
			polled["r2"].uplinkDevs = []string{"wan"} // dos routers: raíz ambigua
			l := newPolledLive(polled)
			l.SetRouters(change(routersFromPolled(polled)))
			recordPoll(l, polled) // el sondeo en curso termina con la configuración antigua
			delete(polled, "r2")
			fg := l.buildFleetGraph(polled, testGatewayID(l, polled), nil, nil, fgTestNow)
			if !fg.treeRoots["r1"] {
				t.Errorf("treeRoots = %v, esperaba también r1", fg.treeRoots)
			}
		})
	}
}

func isRouter(id string) func(RouterConfig) bool {
	return func(cfg RouterConfig) bool { return cfg.ID == id }
}

// Un equipo que vuelve de un sitio remoto a casa no se queda en su unidad de allí:
// los dos sitios no comparten L2.
func TestClientMovedFromRemoteSiteToHome(t *testing.T) {
	forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
		build := func() map[string]*routerPolled {
			polled := labeledSitePolled(ids)
			polled["gateway"].fdb[fgMacBase] = "lan2"
			polled["home-ap"] = &routerPolled{
				cfg: RouterConfig{ID: "home-ap", Site: "Home"}, brMac: fgMacBase,
				fdb: map[macaddr.MAC]string{fgMacGW: "lan1"},
			}
			return polled
		}
		l := newPolledLive(build())
		runFleetGraphTick(l, build(), fgTestNow)
		moved := build() // entre el gateway y home-ap
		for _, id := range []string{ids.root, ids.ap, ids.far} {
			delete(moved[id].fdb, siteAPCli1)
			delete(moved[id].arp, siteAPCli1)
		}
		moved["gateway"].fdb[siteAPCli1] = "lan2"
		moved["home-ap"].fdb[siteAPCli1] = "lan1"
		devs, _ := runFleetGraphTick(l, moved, fgTestNow+60_000)
		assertDeviceAttrs(t, devs, map[macaddr.MAC]wantDevAttr{siteAPCli1: {routerID: "gateway", port: "lan2"}})
	})
}

// Un rol que caduca en un tick no debe tapar la evidencia fresca de ese tick.
func TestExpiredRoleYieldsToFreshEvidence(t *testing.T) {
	forRemoteSiteIDs(t, func(t *testing.T, ids remoteSiteIDs) {
		polled := labeledSitePolled(ids)
		l := newPolledLive(polled)
		runFleetGraphTick(l, polled, fgTestNow)
		unlabeled := remoteSitePolled(ids) // el sitio pierde su raíz
		devs, _ := runFleetGraphTick(l, unlabeled, fgTestNow+portRoleTTL.Milliseconds()+1_000)
		assertSiteClients(t, devs, ids)
	})
}

func TestRemoteSiteRoots(t *testing.T) {
	const gw = "gw"
	bridged := func(site string) *routerPolled {
		// Un AP también declara la LAN y puede salir por DHCP sobre su bridge.
		return &routerPolled{cfg: RouterConfig{Site: site}, uplinkDevs: []string{"br-lan"}}
	}
	routing := func(site string) *routerPolled {
		return &routerPolled{cfg: RouterConfig{Site: site}, uplinkDevs: []string{"eth1"}}
	}
	onGatewayL2 := func(p *routerPolled) *routerPolled {
		p.fdb = map[macaddr.MAC]string{fgMacGW: "lan1"}
		return p
	}
	seenByGateway := routing("Annex")
	seenByGateway.brMac = fgMacSat
	gateway := func(site string) *routerPolled {
		p := routing(site)
		p.brMac = fgMacGW
		p.fdb = map[macaddr.MAC]string{fgMacSat: "lan2"}
		return p
	}
	pinToGateway := map[string]topoParent{"ap": {parent: gw}}
	tests := []struct {
		name  string
		units map[string]*routerPolled
		pins  map[string]topoParent
		want  []string
	}{
		{"unit with its own uplink", map[string]*routerPolled{
			gw: gateway("Home"), "ap": bridged("Away"), "r1": routing("Away"), "r2": routing("Cabin"),
		}, nil, []string{"r1", "r2"}},
		{"site names are trimmed", map[string]*routerPolled{
			gw: gateway("Home"), "r1": routing(" Home "), "r2": routing(" Away "),
		}, nil, []string{"r2"}},
		{"bridged AP alone is not a root", map[string]*routerPolled{
			gw: gateway("Home"), "ap": bridged("Away"),
		}, nil, nil},
		{"two routing units are ambiguous", map[string]*routerPolled{
			gw: gateway("Home"), "r1": routing("Away"), "r2": routing("Away"),
		}, nil, nil},
		{"unlabeled gateway has no remote sites", map[string]*routerPolled{
			gw: gateway(""), "r1": routing("Away"),
		}, nil, nil},
		{"unlabeled unit is not remote", map[string]*routerPolled{
			gw: gateway("Home"), "r1": routing(""),
		}, nil, nil},
		{"unit that learns the gateway shares its LAN", map[string]*routerPolled{
			gw: gateway("Home"), "r1": onGatewayL2(routing("Annex")),
		}, nil, nil},
		{"unit the gateway learns shares its LAN", map[string]*routerPolled{
			gw: gateway("Home"), "r1": seenByGateway,
		}, nil, nil},
		{"manual pin needs no labels", map[string]*routerPolled{
			gw: gateway(""), "ap": bridged(""),
		}, pinToGateway, []string{"ap"}},
		{"manual pin wins over its site's router", map[string]*routerPolled{
			gw: gateway("Home"), "ap": bridged("Away"), "r1": routing("Away"),
		}, pinToGateway, []string{"ap"}},
		{"manual pin on the home LAN is not a root", map[string]*routerPolled{
			gw: gateway("Home"), "ap": onGatewayL2(bridged("Home")),
		}, pinToGateway, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := slices.Sorted(maps.Keys(remoteSiteRoots(tt.units, gw, tt.pins)))
			if !slices.Equal(got, tt.want) {
				t.Errorf("remoteSiteRoots() = %v, esperaba %v", got, tt.want)
			}
		})
	}
}

// Un enlace sin dirección es la evidencia más débil: no degrada un rol
// recordado, y cede en cuanto se conoce la dirección.
func TestPortRoleMemoUndirectedIsWeakest(t *testing.T) {
	m := portRoleMemo{}
	m.update("ap", map[string]portRole{"lan1": roleRoot, "lan2": roleDown, "lan3": roleUndirected}, fgTestNow)
	m.update("ap", map[string]portRole{"lan1": roleUndirected, "lan2": roleUndirected, "lan3": roleDown}, fgTestNow+1)
	want := map[string]portRole{"lan1": roleRoot, "lan2": roleDown, "lan3": roleDown}
	if got := m.roles()["ap"]; !reflect.DeepEqual(got, want) {
		t.Errorf("roles = %v, esperaba %v", got, want)
	}
}
