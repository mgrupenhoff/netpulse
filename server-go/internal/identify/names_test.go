package identify

import (
	"context"
	"testing"

	"github.com/gnacho/netpulse/agent/macaddr"
)

func TestLoadStoredName(t *testing.T) {
	sqldb := openIdentifyDB(t)
	ctx := context.Background()
	mac := macaddr.MustParse("02:00:00:00:00:30")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sqldb.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	check := func(t *testing.T, wantName, wantSource string, wantOK bool) {
		t.Helper()
		name, source, ok := LoadStoredName(ctx, sqldb, mac)
		if name != wantName || source != wantSource || ok != wantOK {
			t.Fatalf("LoadStoredName = (%q, %q, %v), esperaba (%q, %q, %v)", name, source, ok, wantName, wantSource, wantOK)
		}
	}

	t.Run("sin nombre en ninguna tabla", func(t *testing.T) { check(t, "", "", false) })

	exec(`INSERT INTO device_seen (mac, first_seen, last_seen, name, name_source) VALUES (?, 0, 0, ?, 'dhcp')`, mac, mac)
	t.Run("el nombre que es la propia MAC no cuenta", func(t *testing.T) { check(t, "", "", false) })

	exec(`UPDATE device_seen SET name = 'iPhone' WHERE mac = ?`, mac)
	t.Run("device_seen con su fuente", func(t *testing.T) { check(t, "iPhone", "dhcp", true) })

	exec(`INSERT INTO known_macs (mac, name, created_at) VALUES (?, 'Tablet', 0)`, mac)
	t.Run("known_macs gana a device_seen", func(t *testing.T) { check(t, "Tablet", "known_mac", true) })

	exec(`INSERT INTO device_overrides (mac, name, created_at, updated_at) VALUES (?, 'Laptop', 0, 0)`, mac)
	t.Run("device_overrides gana a known_macs y device_seen", func(t *testing.T) { check(t, "Laptop", "manual", true) })
}

func TestIsGeneratedName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{name: "sufijo aleatorio android", in: "android-7F3A9C2D", want: true},
		{name: "sufijo técnico shelly", in: "shelly1-8CAAB50000A2", want: true},
		{name: "sufijo técnico esphome", in: "esphome-abcdef12", want: true},
		{name: "nombre elegido por el usuario", in: "Phone-de-Ana", want: false},
		{name: "versión de android no es aleatorio", in: "android-13", want: false},
		{name: "ubicación en shelly no es sufijo técnico", in: "shelly1-kitchen", want: false},
		{name: "vacío", in: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsGeneratedName(tc.in); got != tc.want {
				t.Errorf("IsGeneratedName(%q) = %v, esperaba %v", tc.in, got, tc.want)
			}
		})
	}
}
