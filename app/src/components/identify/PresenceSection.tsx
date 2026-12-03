import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useNetPulse } from '@/data/DataProvider'
import { cn } from '@/lib/utils'
import type { AwayStretch, Presence } from './useIdentifyEvidence'

export interface PresenceSectionProps {
  presence: Presence | null
  loading: boolean
  error: boolean
  firstSeenMs?: number
}

const DAY_MS = 86_400_000
const STRIP_DAYS = 7
const INITIAL_AWAY = 4
const STATIONARY_MS = 24 * 3_600_000

// Paleta de tokens de diseño para distinguir APs en la tira de presencia.
const ROUTER_COLORS = ['bg-accent/80', 'bg-tunnel/80', 'bg-ok/80', 'bg-info/80', 'bg-warn/80']

function startOfDayMs(ms: number): number {
  const d = new Date(ms)
  d.setHours(0, 0, 0, 0)
  return d.getTime()
}

function sameLocalDay(a: number, b: number): boolean {
  const da = new Date(a)
  const db = new Date(b)
  return da.getFullYear() === db.getFullYear() && da.getMonth() === db.getMonth() && da.getDate() === db.getDate()
}

// Sección de presencia: veredicto de movilidad/salidas, tira de 7 días por AP
// y lista plegable de tramos de ausencia (incluido uno en curso).
export function PresenceSection({ presence, loading, error, firstSeenMs }: PresenceSectionProps) {
  const { t, i18n } = useTranslation()
  const { routers } = useNetPulse()
  const [expanded, setExpanded] = useState(false)

  const lang = i18n.language || 'en'
  const routerNames = useMemo(() => new Map(routers.map((r) => [r.id, r.name])), [routers])
  const routerList = useMemo(() => {
    const ids: string[] = []
    for (const iv of presence?.intervals ?? []) {
      if (iv.routerId && !ids.includes(iv.routerId)) ids.push(iv.routerId)
    }
    return ids
  }, [presence?.intervals])
  const colorOf = (id: string) => {
    const idx = routerList.indexOf(id)
    return ROUTER_COLORS[idx >= 0 ? idx % ROUTER_COLORS.length : 0]
  }

  const now = Date.now()
  const dayStarts = Array.from({ length: STRIP_DAYS }, (_, i) => startOfDayMs(now) - (STRIP_DAYS - 1 - i) * DAY_MS)
  const rangeStart = dayStarts[0] ?? startOfDayMs(now) - (STRIP_DAYS - 1) * DAY_MS

  const dayFmt = new Intl.DateTimeFormat(lang, { month: 'short', day: 'numeric' })
  const timeFmt = new Intl.DateTimeFormat(lang, { hour: '2-digit', minute: '2-digit', hour12: false })

  const formatStretch = (s: AwayStretch): string => {
    const startTime = timeFmt.format(s.startMs)
    if (s.endMs == null) {
      if (sameLocalDay(s.startMs, now)) {
        return t('devices.onboarding.evidence.awaySince', { time: startTime })
      }
      return t('devices.onboarding.evidence.awaySinceDate', { date: dayFmt.format(s.startMs), time: startTime })
    }
    const endTime = timeFmt.format(s.endMs)
    if (sameLocalDay(s.startMs, s.endMs)) {
      return `${dayFmt.format(s.startMs)} ${startTime}–${endTime}`
    }
    return `${dayFmt.format(s.startMs)} ${startTime} – ${dayFmt.format(s.endMs)} ${endTime}`
  }

  const summaryParts: string[] = []
  if (presence?.status === 'ok') {
    if (presence.mobility === 'portable') {
      summaryParts.push(t('devices.onboarding.evidence.portable', { count: presence.aps }))
    } else if (presence.mobility === 'stationary') {
      summaryParts.push(t('devices.onboarding.evidence.stationary'))
    }
    const earliest = presence.intervals[0]?.startMs
    const effectiveFirst =
      firstSeenMs && earliest ? Math.min(firstSeenMs, earliest) : (firstSeenMs || earliest || 0)
    const has24h = effectiveFirst > 0 && now - effectiveFirst >= STATIONARY_MS
    if (presence.leavesPremises) {
      summaryParts.push(t('devices.onboarding.evidence.leavesPremises'))
    } else if (has24h) {
      summaryParts.push(t('devices.onboarding.evidence.staysOnPremises'))
    }
  }

  // Mostramos las ausencias más recientes primero para destacar las últimas o la actual.
  const awayOrdered = presence ? [...presence.away].reverse() : []
  const visibleAway = expanded ? awayOrdered : awayOrdered.slice(0, INITIAL_AWAY)
  const hiddenCount = awayOrdered.length - visibleAway.length

  const spans = (presence?.intervals ?? [])
    .map((iv) => ({ routerId: iv.routerId, s: Math.max(iv.startMs, rangeStart), e: Math.min(iv.endMs ?? now, now) }))
    .filter((iv) => iv.e > iv.s)

  return (
    <section className="space-y-2.5 rounded-xl border border-border bg-elevated/40 p-3">
      <div className="text-label uppercase text-text-muted">{t('devices.onboarding.evidence.presenceTitle')}</div>

      {loading && <p className="text-caption text-text-muted">{t('common.loading')}</p>}

      {!loading && (error || !presence) && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.loadError')}</p>
      )}

      {!loading && presence?.status === 'wired' && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.presenceWired')}</p>
      )}

      {!loading && presence?.status === 'insufficient' && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.presenceInsufficient')}</p>
      )}

      {!loading && presence?.status === 'ok' && (
        <>
          {summaryParts.length > 0 && <p className="text-caption text-text-primary">{summaryParts.join(' · ')}</p>}

          {spans.length > 0 && (
            <div className="space-y-1">
              {dayStarts.map((dayStart) => {
                const dayEnd = dayStart + DAY_MS
                const daySpans = spans
                  .map((iv) => ({ ...iv, s: Math.max(iv.s, dayStart), e: Math.min(iv.e, dayEnd) }))
                  .filter((iv) => iv.e > iv.s)
                return (
                  <div key={dayStart} className="flex items-center gap-2">
                    <span className="w-12 shrink-0 text-caption tabular-nums text-text-muted">
                      {dayFmt.format(dayStart)}
                    </span>
                    <div className="relative h-2.5 flex-1 overflow-hidden rounded-full bg-surface">
                      {daySpans.map((iv, i) => (
                        <div
                          key={i}
                          className={cn('absolute top-0 h-full', colorOf(iv.routerId))}
                          style={{
                            left: `${((iv.s - dayStart) / DAY_MS) * 100}%`,
                            width: `${((iv.e - iv.s) / DAY_MS) * 100}%`,
                          }}
                          title={`${timeFmt.format(iv.s)}–${timeFmt.format(iv.e)}${iv.routerId ? ` · ${routerNames.get(iv.routerId) ?? iv.routerId}` : ''}`}
                        />
                      ))}
                    </div>
                  </div>
                )
              })}
              <div className="flex items-center justify-between pl-14 pt-0.5 text-[11px] tabular-nums text-text-muted">
                <span>00:00</span>
                <span>12:00</span>
                <span>24:00</span>
              </div>
              {routerList.length > 1 && (
                <div className="flex flex-wrap gap-x-3 gap-y-1 pt-1 text-caption text-text-muted">
                  {routerList.map((id) => (
                    <span key={id} className="inline-flex items-center gap-1.5">
                      <span className={cn('h-2 w-2 rounded-full', colorOf(id))} />
                      <span>{routerNames.get(id) ?? id}</span>
                    </span>
                  ))}
                </div>
              )}
            </div>
          )}

          {awayOrdered.length > 0 && (
            <div className="space-y-1 border-t border-border/60 pt-2">
              <div className="text-caption text-text-muted">{t('devices.onboarding.evidence.awayTitle')}</div>
              <ul className="space-y-0.5 font-mono text-caption text-text-secondary">
                {visibleAway.map((s) => (
                  <li key={s.startMs} className="truncate">
                    {formatStretch(s)}
                  </li>
                ))}
              </ul>
              {awayOrdered.length > INITIAL_AWAY && (
                <button
                  type="button"
                  onClick={() => setExpanded((v) => !v)}
                  className="text-caption font-medium text-accent hover:underline"
                >
                  {expanded
                    ? t('devices.onboarding.evidence.awayShowLess')
                    : t('devices.onboarding.evidence.awayShowMore', { count: hiddenCount })}
                </button>
              )}
            </div>
          )}
        </>
      )}
    </section>
  )
}
