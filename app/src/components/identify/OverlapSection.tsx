import { useTranslation } from 'react-i18next'
import type { Overlap } from './useIdentifyEvidence'

export interface OverlapSectionProps {
  overlap: Overlap | null
  loading: boolean
  error: boolean
}

// Sección «Ausente a las mismas horas que»: top 3 dispositivos con nombre cuyas
// ausencias coinciden, etiquetados con la fuente del nombre cuando existe.
export function OverlapSection({ overlap, loading, error }: OverlapSectionProps) {
  const { t } = useTranslation()

  return (
    <section className="space-y-1.5 rounded-xl border border-border bg-elevated/40 p-3">
      <div className="text-label uppercase text-text-muted">{t('devices.onboarding.evidence.overlapTitle')}</div>

      {loading && <p className="text-caption text-text-muted">{t('common.loading')}</p>}

      {!loading && (error || !overlap) && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.loadError')}</p>
      )}

      {!loading && overlap?.status === 'crowded' && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.overlapCrowded')}</p>
      )}

      {!loading && overlap?.status === 'insufficient' && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.overlapInsufficient')}</p>
      )}

      {!loading && overlap?.status === 'skipped' && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.overlapSkipped')}</p>
      )}

      {!loading && overlap?.status === 'ok' && overlap.matches.length === 0 && (
        <p className="text-caption text-text-muted">{t('devices.onboarding.evidence.overlapNone')}</p>
      )}

      {!loading && overlap?.status === 'ok' && overlap.matches.length > 0 && (
        <ul className="space-y-1 text-caption">
          {overlap.matches.map((m) => {
            const sourceLabel = m.nameSource
              ? t(`devices.detail.source.${m.nameSource}`, { defaultValue: m.nameSource })
              : ''
            return (
              <li key={m.mac} className="flex items-baseline justify-between gap-2">
                <span className="min-w-0 truncate text-text-primary">
                  {m.name}
                  {sourceLabel && <span className="ml-1 text-text-muted">({sourceLabel})</span>}
                </span>
                <span className="shrink-0 tabular-nums text-text-secondary">
                  {t('devices.onboarding.evidence.overlapCount', { matched: m.matched, counted: m.counted })}
                </span>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}
