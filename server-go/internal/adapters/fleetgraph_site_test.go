package adapters

import (
	"reflect"
	"testing"

	"github.com/gnacho/netpulse/agent/macaddr"
	"github.com/gnacho/netpulse/agent/probe"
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
	siteMidCli   = macaddr.MustParse("10:00:00:00:04:01")
)

const siteTestNow = int64(1_700_000_000_000)

// remoteSitePolled: un gateway y, tras un túnel que no comparte L2 con él, la
// cadena router (rootID) -lan2- AP (apID) -lan3- AP (farID). siteMidCli cuelga
// de un switch no gestionado entre el router y el primer AP. Con labeled, las
// unidades llevan sitio y el router remoto declara su LAN.
func remoteSitePolled(rootID, apID, farID string, labeled bool) map[string]*routerPolled {
	polled := map[string]*routerPolled{
		"gateway": {
			cfg: RouterConfig{ID: "gateway", IsGateway: true}, brMac: fgMacGW,
			fdb: map[macaddr.MAC]string{fgMacGwCli: "lan1"},
		},
		rootID: {
			cfg: RouterConfig{ID: rootID}, brMac: siteMacRoot,
			fdb: map[macaddr.MAC]string{
				siteRootCli1: "lan3", siteRootCli2: "lan3",
				siteMacAP: "lan2", siteAPCli1: "lan2", siteAPCli2: "lan2",
				siteMacFar: "lan2", siteFarCli: "lan2", siteMidCli: "lan2",
			},
			arp: map[macaddr.MAC]string{siteMidCli: "192.168.20.40"},
		},
		apID: {
			cfg: RouterConfig{ID: apID}, brMac: siteMacAP,
			fdb: map[macaddr.MAC]string{
				siteMacRoot: "lan1", siteRootCli1: "lan1", siteRootCli2: "lan1", siteMidCli: "lan1",
				siteAPCli1: "lan2", siteAPCli2: "lan2",
				siteMacFar: "lan3", siteFarCli: "lan3",
			},
		},
		farID: {
			cfg: RouterConfig{ID: farID}, brMac: siteMacFar,
			fdb: map[macaddr.MAC]string{
				siteMacRoot: "lan1", siteMacAP: "lan1", siteRootCli1: "lan1", siteRootCli2: "lan1",
				siteAPCli1: "lan1", siteAPCli2: "lan1", siteMidCli: "lan1",
				siteFarCli: "lan2",
			},
		},
	}
	if labeled {
		for id, p := range polled {
			p.cfg.Site = "Away"
			if id == "gateway" {
				p.cfg.Site = "Home"
			}
		}
		polled[rootID].networks = lanNetworks("192.168.20.1/24")
	}
	return polled
}

func lanNetworks(subnet string) []probe.UciNetwork {
	return []probe.UciNetwork{{Name: "lan", Subnet: subnet}}
}

// Los desempates por id no deben decidir: cada escenario corre con el router
// remoto primero y último en orden alfabético.
var remoteSiteIDs = []struct{ name, root, ap, far string }{
	{"root sorts first", "a-root", "b-ap", "c-far"},
	{"root sorts last", "z-root", "b-ap", "a-far"},
}

func assertDeviceRouters(t *testing.T, devs []Device, want map[macaddr.MAC]string) {
	t.Helper()
	for mac, routerID := range want {
		if d := mustDevice(t, devs, mac.String()); d.RouterID != routerID {
			t.Errorf("%s: RouterID=%q, esperaba %q", mac, d.RouterID, routerID)
		}
	}
}

// Sin raíz conocida no hay árbol en el sitio remoto, pero una boca que aprende
// a otra unidad sigue siendo un enlace: ni ancla clientes ni infiere switches.
func TestFleetGraphUnanchoredUnitsKeepOwnClients(t *testing.T) {
	for _, ids := range remoteSiteIDs {
		for _, agentOnly := range []bool{false, true} {
			name := ids.name
			if agentOnly {
				name += ", agent-only APs"
			}
			t.Run(name, func(t *testing.T) {
				polled := remoteSitePolled(ids.root, ids.ap, ids.far, false)
				polled[ids.ap].cfg.AgentOnly = agentOnly
				polled[ids.far].cfg.AgentOnly = agentOnly
				l := NewLive(nil, nil, routersFromPolled(polled), nil)
				devs, dists := runFleetGraphTick(l, polled, siteTestNow)
				assertDeviceRouters(t, devs, map[macaddr.MAC]string{
					siteRootCli1: ids.root, siteRootCli2: ids.root,
					siteMidCli: ids.root, // solo por ARP: sus bocas son enlaces
					siteAPCli1: ids.ap, siteAPCli2: ids.ap,
					siteFarCli: ids.far,
				})
				for _, dn := range dists {
					if dn.RouterID != ids.ap || dn.Port != "lan2" {
						t.Errorf("switch inferido inesperado: %+v", dn)
					}
				}
			})
		}
	}
}

// Con la raíz del sitio conocida, el sitio remoto tiene su propio árbol.
func TestFleetGraphRemoteSiteTree(t *testing.T) {
	for _, ids := range remoteSiteIDs {
		t.Run(ids.name, func(t *testing.T) {
			polled := remoteSitePolled(ids.root, ids.ap, ids.far, true)
			l := NewLive(nil, nil, routersFromPolled(polled), nil)
			fg, built, _ := l.attributeDeviceSet(polled, nil, nil, siteTestNow)

			wantParents := map[string]topoParent{
				ids.ap:  {parent: ids.root, port: "lan2", childPort: "lan1"},
				ids.far: {parent: ids.ap, port: "lan3", childPort: "lan1"},
			}
			if !reflect.DeepEqual(fg.parent, wantParents) {
				t.Errorf("parent = %+v, esperaba %+v", fg.parent, wantParents)
			}
			assertDeviceRouters(t, built.devices, map[macaddr.MAC]string{
				siteRootCli1: ids.root, siteRootCli2: ids.root, siteMidCli: ids.root,
				siteAPCli1: ids.ap, siteAPCli2: ids.ap,
				siteFarCli: ids.far,
			})
			if got := fg.wired[siteMidCli]; got.routerID != ids.root || got.port != "lan2" {
				t.Errorf("cliente entre router y AP anclado en %+v, esperaba %s/lan2", got, ids.root)
			}
		})
	}
}

func TestRemoteSiteRoots(t *testing.T) {
	unit := func(site, subnet string) *routerPolled {
		p := &routerPolled{cfg: RouterConfig{Site: site}}
		if subnet != "" {
			p.networks = lanNetworks(subnet)
		}
		return p
	}
	tests := []struct {
		name   string
		polled map[string]*routerPolled
		want   []string
	}{
		{"one routing unit per site", map[string]*routerPolled{
			"gw": unit("Home", "192.168.1.1/24"), "ap": unit("Away", ""), "r1": unit(" Away ", "192.168.2.1/24"),
			"r2": unit("Cabin", "192.168.3.1/24"),
		}, []string{"r1", "r2"}},
		{"home units are never roots", map[string]*routerPolled{
			"gw": unit("Home", ""), "ap": unit("Home", "192.168.1.2/24"),
		}, nil},
		{"two units with a LAN are ambiguous", map[string]*routerPolled{
			"gw": unit("Home", ""), "r1": unit("Away", "192.168.2.1/24"), "r2": unit("Away", "192.168.2.2/24"),
		}, nil},
		{"unlabeled gateway has no remote sites", map[string]*routerPolled{
			"gw": unit("", ""), "r1": unit("Away", "192.168.2.1/24"),
		}, nil},
		{"unlabeled unit is not remote", map[string]*routerPolled{
			"gw": unit("Home", ""), "r1": unit("", "192.168.2.1/24"),
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := remoteSiteRoots(tt.polled, "gw"); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("remoteSiteRoots() = %v, esperaba %v", got, tt.want)
			}
		})
	}
}

// Un enlace de dirección desconocida es la evidencia más débil: no degrada un
// rol recordado, y cede en cuanto se conoce la dirección.
func TestPortRoleMemoLinkIsWeakest(t *testing.T) {
	m := portRoleMemo{}
	m.update("ap", map[string]portRole{"lan1": roleRoot, "lan2": roleDown, "lan3": roleLink}, siteTestNow)
	m.update("ap", map[string]portRole{"lan1": roleLink, "lan2": roleLink, "lan3": roleDown}, siteTestNow+1)
	want := map[string]portRole{"lan1": roleRoot, "lan2": roleDown, "lan3": roleDown}
	if got := m.roles()["ap"]; !reflect.DeepEqual(got, want) {
		t.Errorf("roles = %v, esperaba %v", got, want)
	}
}
