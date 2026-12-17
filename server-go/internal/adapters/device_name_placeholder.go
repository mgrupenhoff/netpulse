package adapters

import "github.com/gnacho/netpulse/server-go/internal/identify"

// isGeneratedDeviceName delega en identify.IsGeneratedName para mantener una
// única regla entre alertas, nombres retenidos y el diálogo de identificación.
func isGeneratedDeviceName(value string) bool {
	return identify.IsGeneratedName(value)
}
