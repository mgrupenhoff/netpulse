package identify

import (
	"context"
	"database/sql"
	"regexp"
	"strings"

	"github.com/gnacho/netpulse/agent/macaddr"
)

var (
	generatedPlatformNameRE  = regexp.MustCompile(`^(?:android|iphone|ipad|tablet|phone|device)[-_]([a-z0-9]{6,})$`)
	generatedTechnicalNameRE = regexp.MustCompile(`^(?:shelly|esphome|esp|tasmota|plug)[a-z0-9]*[-_][0-9a-f]{6,12}$`)
)

// IsGeneratedName indica si un nombre es un identificador generado
// automáticamente y no un nombre útil elegido por el propietario. Los patrones
// son estrechos a propósito para no rebajar modelos, versiones ni lugares.
func IsGeneratedName(value string) bool {
	name := strings.ToLower(strings.TrimSpace(value))
	if name == "" {
		return false
	}
	if generatedTechnicalNameRE.MatchString(name) {
		return true
	}
	match := generatedPlatformNameRE.FindStringSubmatch(name)
	return len(match) == 2 && strings.ContainsAny(match[1], "0123456789")
}

// LoadStoredName devuelve el nombre guardado de mac y su fuente, con la misma
// precedencia que la lista de dispositivos: device_overrides (manual) >
// known_macs (known_mac) > device_seen (su name_source). Sirve para MACs que
// no están en el snapshot en memoria, típicamente clientes ya desconectados.
// Una sola consulta por clave primaria; ok=false si no hay nombre o es la MAC.
func LoadStoredName(ctx context.Context, db *sql.DB, mac macaddr.MAC) (name, source string, ok bool) {
	if !mac.IsValid() {
		return "", "", false
	}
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
		if c.name == "" {
			continue
		}
		if parsed, err := macaddr.Parse(c.name); err == nil && parsed == mac {
			continue
		}
		return c.name, c.source, true
	}
	return "", "", false
}
