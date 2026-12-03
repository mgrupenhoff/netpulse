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
  knownNameOf?: (mac: string) => string | undefined
  onSuggestName: (name: string) => void
}

// Reúne las secciones de evidencia del diálogo «Identificar dispositivo» en
// orden fijo: tarjeta de identidad, posible MAC anterior, presencia y
// dispositivos ausentes a las mismas horas.
export function EvidenceSections({
  open,
  device,
  icon,
  isDemo,
  knownNameOf,
  onSuggestName,
}: EvidenceSectionsProps) {
  const { data, loading, error } = useIdentifyEvidence(open ? device.mac : null, isDemo)

  useEffect(() => {
    if (!knownNameOf) return
    const earlier = data?.earlierMac
    if (earlier?.status !== 'ok' || earlier.candidates.length !== 1) return
    const [only] = earlier.candidates
    if (!only) return
    const prevName = knownNameOf(only.mac)
    if (prevName) onSuggestName(prevName)
  }, [data, knownNameOf, onSuggestName])

  return (
    <>
      <IdentityCard device={device} icon={icon} />
      <EarlierMacSection earlier={data?.earlierMac ?? null} knownNameOf={knownNameOf} />
      <PresenceSection presence={data?.presence ?? null} loading={loading} error={error} firstSeenMs={device.firstSeenMs} />
      <OverlapSection overlap={data?.overlap ?? null} loading={loading} error={error} />
    </>
  )
}
