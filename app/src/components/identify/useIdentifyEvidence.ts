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

// Carga bajo demanda la evidencia de GET /api/devices/{mac}/identify. En demo
// local (sin backend) devuelve la muestra sintética sin lanzar peticiones.
export function useIdentifyEvidence(mac: string | null, isDemo: boolean): IdentifyEvidenceState {
  const demoData = useMemo(() => (mac && isDemo ? demoEvidence(mac) : null), [mac, isDemo])
  const [state, setState] = useState<IdentifyEvidenceState>({ data: null, loading: false, error: false })

  useEffect(() => {
    if (!mac || isDemo) {
      setState({ data: null, loading: false, error: false })
      return
    }
    let cancelled = false
    setState({ data: null, loading: true, error: false })
    fetchJson<IdentifyEvidence>(`/api/devices/${encodeURIComponent(mac)}/identify`)
      .then((res) => {
        if (cancelled) return
        if (res.ok) {
          setState({ data: res.data, loading: false, error: false })
        } else if (res.kind === 'no-api') {
          // Demo estática servida sin backend API: usar muestra local.
          setState({ data: demoEvidence(mac), loading: false, error: false })
        } else {
          setState({ data: null, loading: false, error: true })
        }
      })
      .catch(() => {
        if (!cancelled) setState({ data: null, loading: false, error: true })
      })
    return () => {
      cancelled = true
    }
  }, [mac, isDemo])

  if (!mac) return { data: null, loading: false, error: false }
  if (isDemo) return { data: demoData, loading: false, error: false }
  return state
}
