package identify

import (
	"context"
	"testing"
)

func TestLoadStoredName(t *testing.T) {
	sqldb := openIdentifyDB(t)
	ctx := context.Background()
	const mac = "02:00:00:00:00:30"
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
}
