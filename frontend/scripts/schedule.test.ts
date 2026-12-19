import assert from 'node:assert/strict'
import {
  accountScheduleClosed,
  parseHHMMMinutes,
  scheduleAvailableAt,
  scheduleNextOpen,
  type AvailabilitySchedule,
} from '../src/lib/schedule.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

function atLocal(year: number, month: number, day: number, hour: number, minute: number) {
  return new Date(year, month - 1, day, hour, minute, 0, 0)
}

run('parseHHMMMinutes accepts padded HH:mm', () => {
  assert.equal(parseHHMMMinutes('09:00'), 9 * 60)
  assert.equal(parseHHMMMinutes('18:30'), 18 * 60 + 30)
  assert.equal(parseHHMMMinutes('9:00'), null)
  assert.equal(parseHHMMMinutes('24:00'), null)
})

run('empty window is always on', () => {
  assert.equal(scheduleAvailableAt({}, atLocal(2026, 3, 15, 12, 0)), true)
})

run('day window start inclusive end exclusive', () => {
  const window: AvailabilitySchedule = { start: '09:00', end: '18:00' }
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 9, 0)), true)
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 18, 0)), false)
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 8, 59)), false)
})

run('overnight window', () => {
  const window: AvailabilitySchedule = { start: '22:00', end: '06:00' }
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 23, 0)), true)
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 3, 0)), true)
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 12, 0)), false)
})

run('equal start and end means full day', () => {
  const window: AvailabilitySchedule = { start: '12:00', end: '12:00' }
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 0, 0)), true)
  assert.equal(scheduleAvailableAt(window, atLocal(2026, 3, 15, 23, 59)), true)
})

run('weekday filter closes Sunday for Mon–Fri schedule', () => {
  // 2026-03-15 is Sunday
  const weekdays: AvailabilitySchedule = {
    start: '09:00',
    end: '18:00',
    days: '1,2,3,4,5',
  }
  assert.equal(scheduleAvailableAt(weekdays, atLocal(2026, 3, 15, 12, 0)), false)
  assert.equal(scheduleAvailableAt(weekdays, atLocal(2026, 3, 16, 12, 0)), true)
})

run('scheduleNextOpen skips closed weekdays', () => {
  // Friday evening → Monday 09:00
  const friday = atLocal(2026, 3, 13, 20, 0)
  const next = scheduleNextOpen({ start: '09:00', end: '18:00', days: '1,2,3,4,5' }, friday)
  assert.ok(next)
  assert.equal(next!.getFullYear(), 2026)
  assert.equal(next!.getMonth(), 2)
  assert.equal(next!.getDate(), 16)
  assert.equal(next!.getHours(), 9)
  assert.equal(next!.getMinutes(), 0)
})

run('scheduleNextOpen returns null when already open', () => {
  const openNow = atLocal(2026, 3, 15, 10, 0)
  assert.equal(scheduleNextOpen({ start: '09:00', end: '18:00' }, openNow), null)
  assert.equal(scheduleNextOpen({}, openNow), null)
})

run('accountScheduleClosed only when restricted and closed', () => {
  assert.equal(accountScheduleClosed({}, atLocal(2026, 3, 15, 12, 0)), false)
  assert.equal(
    accountScheduleClosed({ available_start: '09:00', available_end: '18:00' }, atLocal(2026, 3, 15, 12, 0)),
    false,
  )
  assert.equal(
    accountScheduleClosed({ available_start: '09:00', available_end: '18:00' }, atLocal(2026, 3, 15, 20, 0)),
    true,
  )
  assert.equal(
    accountScheduleClosed({ available_days: '1,2,3,4,5' }, atLocal(2026, 3, 15, 12, 0)),
    true,
  )
})

run('Asia/Shanghai timezone closes UTC noon for 09–18 window', () => {
  const weekdays: AvailabilitySchedule = {
    start: '09:00',
    end: '18:00',
    timezone: 'Asia/Shanghai',
    days: '1,2,3,4,5',
  }
  // Monday 2026-03-16 12:00 UTC = 20:00 Shanghai
  const utcNoon = new Date(Date.UTC(2026, 2, 16, 12, 0, 0))
  assert.equal(scheduleAvailableAt(weekdays, utcNoon), false)
  // Monday 04:00 UTC = 12:00 Shanghai
  const shanghaiNoon = new Date(Date.UTC(2026, 2, 16, 4, 0, 0))
  assert.equal(scheduleAvailableAt(weekdays, shanghaiNoon), true)
})

run('overnight weekday window continues past midnight', () => {
  const night: AvailabilitySchedule = { start: '22:00', end: '06:00', days: '1,2,3,4,5' }
  // Friday 2026-03-13
  assert.equal(scheduleAvailableAt(night, atLocal(2026, 3, 13, 23, 0)), true)
  // Saturday 03:00 continues Friday's shift
  assert.equal(scheduleAvailableAt(night, atLocal(2026, 3, 14, 3, 0)), true)
  assert.equal(scheduleAvailableAt(night, atLocal(2026, 3, 14, 12, 0)), false)
  // Sunday 03:00 — Saturday was not an allowed start day
  assert.equal(scheduleAvailableAt(night, atLocal(2026, 3, 15, 3, 0)), false)
})

console.log('schedule.test.ts passed')
