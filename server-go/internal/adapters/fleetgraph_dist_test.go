package adapters

import (
	"fmt"
	"testing"

	"github.com/gnacho/netpulse/agent/macaddr"
)

// Fixture de una red tipo: gw (gateway, única boca LAN eth1) cableado directo
// a base (br0 y eth0 propia en selfMacs), base/lan3 hacia un switch no
// gestionado (2 clientes + office), office/lan1 con 2 clientes y base/ath2
// hacia garage (backhaul wifi). Ninguna MAC de eth1 forma un switch propio de
// gw: no debe inferirse dist-gw-eth1.
var (
	snapMacGw       = macaddr.MustParse("02:00:00:00:00:01")
	snapMacBase     = macaddr.MustParse("02:00:00:00:00:10")
	snapMacBaseEth0 = macaddr.MustParse("02:00:00:00:00:11")
	snapMacOffice   = macaddr.MustParse("02:00:00:00:00:20")
	snapMacGarage   = macaddr.MustParse("02:00:00:00:00:30")
	snapMacAlias    = macaddr.MustParse("02:00:00:00:01:99")
	snapMacWatch    = macaddr.MustParse("02:00:00:00:01:98")

	snapBaseLan3Clients   = snapClientMACs(0x10, 2)
	snapOfficeLan1Clients = snapClientMACs(0x20, 2)
	snapBaseWifiClients   = snapClientMACs(0x30, 2)
	snapOfficeWifiClients = snapClientMACs(0x40, 2)
	snapGarageWifiClients = snapClientMACs(0x50, 2)
)

func snapClientMACs(group byte, n int) []macaddr.MAC {
	out := make([]macaddr.MAC, n)
	for i := range n {
		out[i] = macaddr.MustParse(fmt.Sprintf("02:00:00:00:%02X:%02X", group, i+1))
	}
	return out
}

func gwSnapshotPolled(aliasOnOfficeWifi bool) map[string]*routerPolled {
	gwFdb := map[macaddr.MAC]string{
		snapMacBase:     "eth1",
		snapMacBaseEth0: "eth1",
		snapMacOffice:   "eth1",
		snapMacGarage:   "eth1",
		snapMacAlias:    "eth1",
		snapMacWatch:    "eth1",
	}
	baseFdb := map[macaddr.MAC]string{
		snapMacOffice: "lan3",
		snapMacGarage: "ath2",
	}
	officeFdb := map[macaddr.MAC]string{}
	baseWifi := map[macaddr.MAC]WirelessClient{}
	officeWifi := map[macaddr.MAC]WirelessClient{}
	garageWifi := map[macaddr.MAC]WirelessClient{}

	for _, mac := range snapBaseLan3Clients {
		gwFdb[mac] = "eth1"
		baseFdb[mac] = "lan3"
	}
	for _, mac := range snapOfficeLan1Clients {
		gwFdb[mac] = "eth1"
		officeFdb[mac] = "lan1"
	}
	for _, mac := range snapBaseWifiClients {
		gwFdb[mac] = "eth1"
		baseWifi[mac] = WirelessClient{Band: "5 GHz", SignalDbm: -55}
	}
	for _, mac := range snapOfficeWifiClients {
		gwFdb[mac] = "eth1"
		officeWifi[mac] = WirelessClient{Band: "2.4 GHz", SignalDbm: -60}
	}
	for _, mac := range snapGarageWifiClients {
		gwFdb[mac] = "eth1"
		garageWifi[mac] = WirelessClient{Band: "5 GHz", SignalDbm: -62}
	}
	if aliasOnOfficeWifi {
		officeWifi[snapMacAlias] = WirelessClient{Band: "5 GHz", SignalDbm: -43}
	}

	return map[string]*routerPolled{
		"gw": {
			cfg:    RouterConfig{ID: "gw", Name: "gw", Type: "openwrt", IsGateway: true},
			brMac:  snapMacGw,
			fdb:    gwFdb,
			arp:    map[macaddr.MAC]string{snapMacAlias: "192.168.0.119"},
			leases: []DhcpLease{{MAC: snapMacAlias, IP: "192.168.0.119"}},
		},
		"base": {
			cfg:       RouterConfig{ID: "base", Name: "base", Type: "external", AgentOnly: true},
			agentKind: "external",
			brMac:     snapMacBase,
			selfMacs:  []macaddr.MAC{snapMacBase, snapMacBaseEth0},
			fdb:       baseFdb,
			wireless:  baseWifi,
		},
		"office": {
			cfg:       RouterConfig{ID: "office", Name: "office", Type: "external", AgentOnly: true},
			agentKind: "external",
			brMac:     snapMacOffice,
			selfMacs:  []macaddr.MAC{snapMacOffice},
			fdb:       officeFdb,
			wireless:  officeWifi,
		},
		"garage": {
			cfg:       RouterConfig{ID: "garage", Name: "garage", Type: "external", AgentOnly: true},
			agentKind: "external",
			brMac:     snapMacGarage,
			selfMacs:  []macaddr.MAC{snapMacGarage},
			fdb:       map[macaddr.MAC]string{},
			wireless:  garageWifi,
		},
	}
}

func TestFleetGraphDownPortNoEmptySwitch(t *testing.T) {
	tests := []struct {
		name              string
		aliasOnOfficeWifi bool
		linkAliasTo       string
	}{
		{
			name:              "MAC enlazada como alias en device_links",
			aliasOnOfficeWifi: true,
			linkAliasTo:       snapOfficeLan1Clients[0].String(), // cliente cableado de office
		},
		{
			name:              "MAC sin enlazar como cliente cableado real junto a la selfMac de base",
			aliasOnOfficeWifi: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := openLiveTestDB(t)
			now := int64(1_700_000_000_000)

			polled := gwSnapshotPolled(tt.aliasOnOfficeWifi)
			l := NewLive(nil, d, routersFromPolled(polled), nil)

			// Watch offline atribuido previamente por wifi a base (sembrado tras
			// NewLive porque la migración attrib_v2 vacía device_attrib al abrir).
			if _, err := d.Exec(
				`INSERT INTO device_attrib (mac, router_id, band, signal_dbm, last_seen) VALUES (?, ?, ?, ?, ?)`,
				snapMacWatch.String(), "base", "2.4 GHz", -70, now,
			); err != nil {
				t.Fatalf("sembrar device_attrib: %v", err)
			}

			if tt.linkAliasTo != "" {
				if _, err := d.Exec(
					`INSERT INTO device_links (mac, canonical) VALUES (?, ?)`,
					snapMacAlias.String(), tt.linkAliasTo,
				); err != nil {
					t.Fatalf("sembrar device_links: %v", err)
				}
			}

			_, built, dists := l.attributeDeviceSet(polled, nil, nil, now)

			distByID := map[string]DistributionNode{}
			for _, dn := range dists {
				distByID[dn.ID] = dn
			}
			if dn, bad := distByID["dist-gw-eth1"]; bad {
				attached := []string{}
				for _, dev := range built.devices {
					if dev.AttachTo == dn.ID {
						attached = append(attached, dev.MAC.String())
					}
				}
				t.Errorf("no debía crearse dist-gw-eth1, obtuve %+v (adjuntos=%v)", dn, attached)
			}
			for id, wantCount := range map[string]int{
				"dist-base-lan3":   len(snapBaseLan3Clients),
				"dist-office-lan1": len(snapOfficeLan1Clients),
			} {
				dn, ok := distByID[id]
				if !ok {
					t.Errorf("faltaba el distnode esperado %s en %+v", id, dists)
					continue
				}
				if dn.Kind != "inferred" || dn.MacCount != wantCount {
					t.Errorf("distnode %s = %+v, esperaba Kind=inferred MacCount=%d", id, dn, wantCount)
				}
			}
		})
	}
}
