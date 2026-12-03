import { useTranslation } from 'react-i18next'
import type { LucideIcon } from 'lucide-react'
import { ICON_OVERRIDES } from '@/components/DeviceRow'
import { useNetPulse } from '@/data/DataProvider'
import { fmtSeenAgo, manufacturerLabel } from '@/i18n'
import { cn } from '@/lib/utils'
import type { ClientDevice } from '@/pages/devices-data'

export interface IdentityCardProps {
  device: ClientDevice
  icon: string
}

// Tarjeta de identidad instantánea con los hechos que el cliente ya trae en
// memoria: nombre, MAC, MAC privada o fabricante, IP, SSID, AP/banda, señal,
// primer/último avistamiento y candidatos de nombre si hay más de uno.
export function IdentityCard({ device, icon }: IdentityCardProps) {
  const { t } = useTranslation()
  const { routers } = useNetPulse()

  const PreviewIcon = ((icon ? ICON_OVERRIDES[icon] : null) ?? ICON_OVERRIDES['help-circle']) as LucideIcon
  const nameless = device.name === device.mac
  const routerName = routers.find((r) => r.id === device.routerId)?.name ?? device.routerId
  const apAndBand = [routerName, device.band && device.band !== '—' ? device.band : null].filter(Boolean).join(' · ')
  const vendorOrPrivate = device.randomMac
    ? t('devices.onboarding.evidence.privateMac')
    : manufacturerLabel(device.manufacturer)

  const facts: { label: string; value: string; mono?: boolean }[] = []
  if (device.ip) facts.push({ label: 'IP', value: device.ip, mono: true })
  if (device.ssid) facts.push({ label: t('alerts.ssid'), value: device.ssid, mono: true })
  if (apAndBand) facts.push({ label: t('alerts.connectedTo'), value: apAndBand })
  if (device.signalDbm != null) facts.push({ label: t('devices.colSignal'), value: `${device.signalDbm} dBm`, mono: true })
  facts.push({ label: t('devices.detail.firstSeen'), value: fmtSeenAgo(device.firstSeenMs) })
  facts.push({ label: t('devices.detail.lastSeen'), value: fmtSeenAgo(device.lastSeenMs) })

  return (
    <div className="space-y-3 rounded-xl border border-border bg-elevated/50 p-3">
      <div className="flex items-center gap-3">
        <div className="flex h-11 w-11 shrink-0 items-center justify-center rounded-xl bg-elevated text-text-secondary">
          <PreviewIcon className="h-5 w-5" strokeWidth={1.75} />
        </div>
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-medium text-text-primary">
            {nameless ? t('devices.onboarding.unknownName') : device.name}
          </div>
          <div className="truncate font-mono text-caption text-text-muted">{device.mac}</div>
          <div className="truncate text-caption text-text-secondary">{vendorOrPrivate}</div>
        </div>
      </div>

      <dl className="grid grid-cols-2 gap-x-3 gap-y-2 border-t border-border/60 pt-2.5 text-caption">
        {facts.map((f) => (
          <div key={f.label} className="min-w-0">
            <dt className="text-text-muted">{f.label}</dt>
            <dd className={cn('truncate text-text-primary', f.mono && 'font-mono')}>{f.value}</dd>
          </div>
        ))}
      </dl>

      {device.nameCandidates && device.nameCandidates.length > 1 && (
        <div className="border-t border-border/60 pt-2.5">
          <div className="text-caption text-text-muted">{t('devices.detail.nameCandidates')}</div>
          <ul className="mt-1 space-y-0.5">
            {device.nameCandidates.map((c) => (
              <li
                key={c.source}
                className={cn(
                  'truncate font-mono text-caption',
                  c.source === device.nameSource ? 'text-text-primary' : 'text-text-muted',
                )}
              >
                {c.value}
                <span className="ml-1.5 font-sans">{t(`devices.detail.source.${c.source}`)}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  )
}
