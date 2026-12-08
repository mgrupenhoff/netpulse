import type { IdentifyEvidence } from './useIdentifyEvidence'

const DAY_MS = 86_400_000
const HOUR_MS = 3_600_000
const MIN_MS = 60_000

// Muestra sintética determinista para el modo demo local (sin backend).
// Incluye 5 ausencias para que el botón de expandir la lista se pueda probar.
export function demoEvidence(mac: string, nowMs = Date.now()): IdentifyEvidence {
  let h = 0
  for (let i = 0; i < mac.length; i++) {
    h = (h * 31 + mac.charCodeAt(i)) % 200
  }
  const octet = 1 + h
  const hex = (n: number) => n.toString(16).toUpperCase().padStart(2, '0')
  let earlierMac = `06:00:00:00:00:${hex(octet)}`
  if (earlierMac === mac.toUpperCase()) {
    earlierMac = `06:00:00:00:00:${hex((octet % 200) + 1)}`
  }

  const today = new Date(nowMs)
  today.setHours(0, 0, 0, 0)
  const day0 = today.getTime()
  const at = (daysAgo: number, hr: number, min: number) => day0 - daysAgo * DAY_MS + hr * HOUR_MS + min * MIN_MS

  const a0 = { startMs: at(5, 8, 50), endMs: at(5, 16, 15) }
  const a1 = { startMs: at(4, 9, 5), endMs: at(4, 17, 10) }
  const a2 = { startMs: at(3, 8, 40), endMs: at(3, 15, 55) }
  const a3 = { startMs: at(2, 8, 45), endMs: at(2, 16, 20) }
  const a4 = { startMs: at(1, 9, 10), endMs: at(1, 17, 5) }
  const aways = [a0, a1, a2, a3, a4]
  const handoff = at(1, 20, 0)

  const intervals = [
    { routerId: 'ap-1', startMs: at(5, 0, 0), endMs: a0.startMs },
    { routerId: 'ap-2', startMs: a0.endMs, endMs: a1.startMs },
    { routerId: 'ap-1', startMs: a1.endMs, endMs: a2.startMs },
    { routerId: 'ap-2', startMs: a2.endMs, endMs: a3.startMs },
    { routerId: 'ap-1', startMs: a3.endMs, endMs: a4.startMs },
    { routerId: 'ap-1', startMs: a4.endMs, endMs: handoff },
    { routerId: 'ap-1', startMs: handoff, endMs: null },
  ]

  return {
    mac,
    earlierMac: {
      status: 'ok',
      candidates: [
        {
          mac: earlierMac,
          firstSeenMs: day0 - 14 * DAY_MS,
          lastSeenMs: handoff + 2,
          routerId: 'ap-1',
          linked: false,
          name: 'Tablet',
          nameSource: 'known_mac',
        },
      ],
    },
    presence: {
      status: 'ok',
      intervals,
      away: aways,
      mobility: 'portable',
      aps: 2,
      leavesPremises: true,
    },
    overlap: {
      status: 'ok',
      counted: 5,
      crowdDropped: 0,
      matches: [
        {
          mac: '02:00:00:00:00:A1',
          name: 'Phone',
          nameSource: 'known_mac',
          matched: 4,
          counted: 5,
        },
        {
          mac: '02:00:00:00:00:A2',
          name: 'Laptop',
          nameSource: 'dhcp',
          matched: 3,
          counted: 5,
        },
      ],
    },
  }
}
