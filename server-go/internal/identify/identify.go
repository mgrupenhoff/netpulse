// Package identify reúne las reglas de evidencia para identificar clientes
// Wi-Fi desconocidos: MAC privada anterior, resumen de presencia y ausencias,
// y coincidencia de ausencias con dispositivos ya nombrados.
//
// Las reglas de emparejamiento son funciones puras sobre datos planos; los
// cargadores SQL son capas delgadas que aceptan context.Context.
package identify

import "time"

// Umbrales y límites de las reglas de identificación.
const (
	// HandoffBefore: cuánto antes del primer avistamiento de la nueva MAC pudo
	// verse por última vez la anterior.
	HandoffBefore = 2 * time.Minute
	// HandoffAfter: cuánto después del primer avistamiento de la nueva MAC puede
	// seguir apareciendo la anterior en la tabla del AP.
	HandoffAfter = 5 * time.Minute
	// EarlierProbeLimit: máximo de filas de la ventana de last_seen examinadas.
	EarlierProbeLimit = 50
	// EarlierAmbiguousAt: número de candidatas no enlazadas que vuelve ambiguo
	// el emparejamiento.
	EarlierAmbiguousAt = 3
	// MinAwayGap: hueco mínimo entre offline y online para contar como ausencia.
	MinAwayGap = 20 * time.Minute
	// MatchTolerance: margen entre salidas (o vueltas) para considerar que dos
	// dispositivos coincidieron.
	MatchTolerance = 5 * time.Minute
	// OverlapWindow: historial consultado para comparar ausencias.
	OverlapWindow = 14 * 24 * time.Hour
	// MaxStretches: máximo de ausencias cerradas recientes examinadas.
	MaxStretches = 30
	// CrowdFloor: suelo del umbral de multitud (dispositivos en una ventana).
	CrowdFloor = 10
	// CrowdMultiple: múltiplo de la media habitual para el umbral de multitud.
	CrowdMultiple = 3
	// MaxCandidates: máximo de candidatas conservadas tras el conteo bruto.
	MaxCandidates = 50
	// TopMatches: máximo de coincidencias devueltas.
	TopMatches = 3
	// MinMatchDays: días locales distintos en los que debe coincidir una candidata.
	MinMatchDays = 2
	// OverlapBudget: presupuesto de tiempo de la sección de coincidencias.
	OverlapBudget = 500 * time.Millisecond
	// StationaryAfter: historial mínimo antes de afirmar que un cliente es fijo.
	StationaryAfter = 24 * time.Hour
	// RotationWatch: tiempo tras el primer avistamiento durante el cual la alerta
	// sigue buscando la MAC anterior.
	RotationWatch = 10 * time.Minute
)

// Status indica el resultado de cada sección de evidencia.
type Status string

const (
	StatusOK            Status = "ok"
	StatusNone          Status = "none"
	StatusAmbiguous     Status = "ambiguous"
	StatusNotApplicable Status = "not_applicable"
	StatusInsufficient  Status = "insufficient"
	StatusCrowded       Status = "crowded"
	StatusSkipped       Status = "skipped"
	StatusWired         Status = "wired"
)
