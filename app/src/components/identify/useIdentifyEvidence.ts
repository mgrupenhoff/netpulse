import { useEffect, useMemo, useState } from 'react'
import { fetchJson } from '@/lib/utils'
import { demoEvidence } from './demoEvidence'

export type IdentifyStatus =
  | 'ok'
  | 'none'
  | 'ambiguous'
  | 'not_applicable'
  | 'insufficient'
  | 'crowded'
  | 'skipped'
  | 'wired'

export interface EarlierCandidate {
  mac: string
  firstSeenMs: number
  lastSeenMs: number
  routerId: string
  linked: boolean
  name?: string
  nameSource?: string
  nameGenerated?: boolean
}

export interface EarlierMac {
  status: IdentifyStatus
  candidates: EarlierCandidate[]
  ambiguousCount?: number
}

export interface PresenceInterval {
  routerId: string
  startMs: number
  endMs: number | null
}

export interface AwayStretch {
  startMs: number
  endMs: number | null
}

export type Mobility = 'portable' | 'stationary' | ''

export interface Presence {
  status: IdentifyStatus
  intervals: PresenceInterval[]
  away: AwayStretch[]
  mobility: Mobility
  aps: number
  leavesPremises: boolean
}

export interface OverlapMatch {
  mac: string
  name: string
  nameSource: string
  matched: number
  counted: number
}

export interface Overlap {
  status: IdentifyStatus
  matches: OverlapMatch[]
  counted: number
  crowdDropped: number
}

export interface IdentifyEvidence {
  mac: string
  earlierMac: EarlierMac
  presence: Presence
  overlap: Overlap
}

export interface IdentifyEvidenceState {
  data: IdentifyEvidence | null
  loading: boolean
  error: boolean
}

interface SettledEvidence {
  mac: string | null
  data: IdentifyEvidence | null
  error: boolean
}

// Carga bajo demanda la evidencia de GET /api/devices/{mac}/identify. En demo
// local (sin backend) devuelve la muestra sintética sin lanzar peticiones.
// sections 'presence' (detalle del dispositivo) pide solo lo necesario para la
// presencia: el servidor no calcula los solapes.
export function useIdentifyEvidence(
  mac: string | null,
  isDemo: boolean,
  sections?: 'presence',
): IdentifyEvidenceState {
  const demoData = useMemo(() => (mac && isDemo ? demoEvidence(mac) : null), [mac, isDemo])
  const [settled, setSettled] = useState<SettledEvidence>({ mac: null, data: null, error: false })

  useEffect(() => {
    if (!mac || isDemo) {
      setSettled({ mac: null, data: null, error: false })
      return
    }
    let cancelled = false
    setSettled((prev) => (prev.mac === null ? prev : { mac: null, data: null, error: false }))
    const query = sections ? `?sections=${sections}` : ''
    fetchJson<IdentifyEvidence>(`/api/devices/${encodeURIComponent(mac)}/identify${query}`)
      .then((res) => {
        if (cancelled) return
        if (res.ok) {
          setSettled({ mac, data: res.data, error: false })
        } else if (res.kind === 'no-api') {
          // Demo estática servida sin backend API: usar muestra local.
          setSettled({ mac, data: demoEvidence(mac), error: false })
        } else {
          setSettled({ mac, data: null, error: true })
        }
      })
      .catch(() => {
        if (!cancelled) setSettled({ mac, data: null, error: true })
      })
    return () => {
      cancelled = true
    }
  }, [mac, isDemo, sections])

  if (!mac) return { data: null, loading: false, error: false }
  if (isDemo) return { data: demoData, loading: false, error: false }
  if (settled.mac !== mac) return { data: null, loading: true, error: false }
  return { data: settled.data, loading: false, error: settled.error }
}
