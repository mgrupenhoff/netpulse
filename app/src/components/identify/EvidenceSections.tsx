import { useEffect } from 'react'
import type { ClientDevice } from '@/pages/devices-data'
import { EarlierMacSection } from './EarlierMacSection'
import { IdentityCard } from './IdentityCard'
import { OverlapSection } from './OverlapSection'
import { PresenceSection } from './PresenceSection'
import { useIdentifyEvidence } from './useIdentifyEvidence'

export interface EvidenceSectionsProps {
  open: boolean
  device: ClientDevice
  icon: string
  isDemo: boolean
  onSuggestName: (name: string) => void
}

// Reúne las secciones de evidencia del diálogo «Identificar dispositivo» en
// orden fijo: tarjeta de identidad, posible MAC anterior, presencia y
// dispositivos ausentes a las mismas horas.
export function EvidenceSections({ open, device, icon, isDemo, onSuggestName }: EvidenceSectionsProps) {
  const { data, loading, error } = useIdentifyEvidence(open ? device.mac : null, isDemo)

  useEffect(() => {
    const earlier = data?.earlierMac
    if (earlier?.status !== 'ok') return
    // Solo pre-rellenamos con una única candidata no enlazada cuyo nombre sea real.
    const unlinked = earlier.candidates.filter((c) => !c.linked)
    if (unlinked.length !== 1) return
    const [only] = unlinked
    if (only?.name && !only.nameGenerated) onSuggestName(only.name)
  }, [data, onSuggestName])

  return (
    <>
      <IdentityCard device={device} icon={icon} />
      <EarlierMacSection earlier={data?.earlierMac ?? null} />
      <PresenceSection presence={data?.presence ?? null} loading={loading} error={error} firstSeenMs={device.firstSeenMs} />
      <OverlapSection overlap={data?.overlap ?? null} loading={loading} error={error} />
    </>
  )
}
