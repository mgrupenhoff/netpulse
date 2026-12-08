package db

import "testing"

func TestOpenCreatesIdentifyIndexes(t *testing.T) {
	d, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("abrir DB: %v", err)
	}
	defer d.Close()

	want := []string{
		"idx_device_seen_last_seen",
		"idx_roam_events_mac_ts",
		"idx_device_events_state_ts_mac",
	}
	for _, name := range want {
		var one int
		err := d.QueryRow(
			"SELECT 1 FROM sqlite_master WHERE type='index' AND name=?",
			name,
		).Scan(&one)
		if err != nil {
			t.Errorf("índice %s no encontrado en sqlite_master: %v", name, err)
		}
	}
}
