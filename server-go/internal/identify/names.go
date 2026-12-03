package identify

import (
	"context"
	"database/sql"

	"github.com/gnacho/netpulse/agent/macaddr"
)

// LoadStoredName devuelve el nombre guardado de mac y su fuente, con la misma
// precedencia que la lista de dispositivos: device_overrides (manual) >
// known_macs (known_mac) > device_seen (su name_source). Sirve para MACs que
// no están en el snapshot en memoria, típicamente clientes ya desconectados.
// Una sola consulta por clave primaria; ok=false si no hay nombre o es la MAC.
func LoadStoredName(ctx context.Context, db *sql.DB, mac string) (name, source string, ok bool) {
	var overrideName, knownName, seenName, seenSource string
	err := db.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT name FROM device_overrides WHERE mac = ?), ''),
		COALESCE((SELECT name FROM known_macs WHERE mac = ?), ''),
		COALESCE((SELECT name FROM device_seen WHERE mac = ?), ''),
		COALESCE((SELECT name_source FROM device_seen WHERE mac = ?), '')`,
		mac, mac, mac, mac,
	).Scan(&overrideName, &knownName, &seenName, &seenSource)
	if err != nil {
		return "", "", false
	}
	for _, c := range []struct{ name, source string }{
		{overrideName, "manual"},
		{knownName, "known_mac"},
		{seenName, seenSource},
	} {
		if c.name != "" && macaddr.Normalize(c.name) != mac {
			return c.name, c.source, true
		}
	}
	return "", "", false
}
