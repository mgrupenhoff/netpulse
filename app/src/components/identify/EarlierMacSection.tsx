import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { EarlierCandidate, EarlierMac } from './useIdentifyEvidence'

export interface EarlierMacSectionProps {
  earlier: EarlierMac | null
}

// Sección «Posible MAC anterior»: muestra una candidata probable, dos posibles,
// enlace existente o ambigüedad. No pinta nada si es none o not_applicable.
export function EarlierMacSection({ earlier }: EarlierMacSectionProps) {
  const { t, i18n } = useTranslation()
  const lang = i18n.language || 'en'
  const dayFmt = useMemo(() => new Intl.DateTimeFormat(lang, { month: 'short', day: 'numeric' }), [lang])

  if (!earlier || earlier.status === 'none' || earlier.status === 'not_applicable') {
    return null
  }

  const fmtShortDate = (ms: number) => (ms && Number.isFinite(ms) ? dayFmt.format(ms) : '—')
  const formatLinked = (c: EarlierCandidate) =>
    t('devices.onboarding.evidence.earlierLinked', { mac: c.name ? `${c.name} (${c.mac})` : c.mac })

  const formatSingle = (c: EarlierCandidate) => {
    if (c.linked) return formatLinked(c)
    const date = fmtShortDate(c.firstSeenMs)
    if (c.name) {
      return t('devices.onboarding.evidence.earlierProbablyNamed', { name: c.name, mac: c.mac, date })
    }
    return t('devices.onboarding.evidence.earlierProbably', { mac: c.mac, date })
  }

  const single = earlier.status === 'ok' && earlier.candidates.length === 1 ? earlier.candidates[0] : undefined

  return (
    <section className="space-y-1.5 rounded-xl border border-border bg-elevated/40 p-3">
      <div className="text-label uppercase text-text-muted">{t('devices.onboarding.evidence.earlierTitle')}</div>

      {earlier.status === 'ambiguous' && (
        <p className="text-caption text-text-secondary">
          {t('devices.onboarding.evidence.earlierAmbiguous', { count: earlier.ambiguousCount ?? 3 })}
        </p>
      )}

      {single && <p className="text-caption text-text-primary">{formatSingle(single)}</p>}

      {earlier.status === 'ok' && earlier.candidates.length > 1 && (
        <div className="space-y-1 text-caption">
          <p className="text-text-secondary">{t('devices.onboarding.evidence.earlierPossibly')}</p>
          <ul className="space-y-1">
            {earlier.candidates.map((c) => (
              <li key={c.mac} className="flex flex-wrap items-baseline justify-between gap-2 text-text-primary">
                <span className="min-w-0 truncate">
                  {c.linked ? (
                    formatLinked(c)
                  ) : c.name ? (
                    <>
                      <span>{c.name}</span>{' '}
                      <span className="font-mono text-text-muted">({c.mac})</span>
                    </>
                  ) : (
                    <span className="font-mono">{c.mac}</span>
                  )}
                </span>
                {!c.linked && (
                  <span className="shrink-0 text-text-muted">
                    {t('devices.onboarding.evidence.earlierSeenSince', { date: fmtShortDate(c.firstSeenMs) })}
                  </span>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  )
}
