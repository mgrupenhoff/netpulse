import { useNetPulse } from '@/data/DataProvider'
import type { ClientDevice } from '@/pages/devices-data'
import { PresenceSection } from './identify/PresenceSection'
import { useIdentifyEvidence } from './identify/useIdentifyEvidence'

// Presencia de los últimos 7 días en el detalle de cualquier cliente: la misma
// sección que el diálogo «Identificar dispositivo», sin los solapes. Solo se
// monta con el detalle abierto, así que cada fila no lanza su petición.
export function DevicePresencePanel({ device }: { device: ClientDevice }) {
  const { isDemo } = useNetPulse()
  const { data, loading, error } = useIdentifyEvidence(device.mac, isDemo, 'presence')
  return (
    <div className="border-t border-border/60 px-4 py-4 md:px-5">
      <PresenceSection
        presence={data?.presence ?? null}
        loading={loading}
        error={error}
        firstSeenMs={device.firstSeenMs}
      />
    </div>
  )
}
