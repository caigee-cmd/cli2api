import assert from 'node:assert/strict'
import { createLoadCoordinator } from '../src/lib/loadCoordinator.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

run('tickets are monotonic and only the newest is latest', () => {
  const loads = createLoadCoordinator()
  const first = loads.begin(true)
  const second = loads.begin(true)
  assert.ok(second.seq > first.seq)
  assert.equal(first.isLatest(), false)
  assert.equal(second.isLatest(), true)
  assert.equal(loads.latestSeq(), second.seq)
})

run('a quiet load never blocks polling', () => {
  const loads = createLoadCoordinator()
  const ticket = loads.begin(true)
  assert.equal(loads.canPoll(), true)
  assert.equal(loads.manualInFlight(), 0)
  ticket.release()
  assert.equal(loads.canPoll(), true)
})

run('a manual load holds polling off until it settles', () => {
  const loads = createLoadCoordinator()
  const ticket = loads.begin(false)
  assert.equal(loads.canPoll(), false)
  assert.equal(loads.manualInFlight(), 1)
  ticket.release()
  assert.equal(loads.canPoll(), true)
  assert.equal(loads.manualInFlight(), 0)
})

run('release is idempotent', () => {
  const loads = createLoadCoordinator()
  const ticket = loads.begin(false)
  ticket.release()
  ticket.release()
  assert.equal(loads.manualInFlight(), 0)
})

run('a superseded manual load still releases its slot', () => {
  // Regression: the manual flag used to be cleared only when the load was
  // still the newest. A poll that started first and a manual refresh that
  // started second left the flag set forever, which froze polling and left
  // the page loading permanently.
  const loads = createLoadCoordinator()
  const poll = loads.begin(true)
  const manual = loads.begin(false)
  assert.equal(manual.isLatest(), true)
  assert.equal(poll.isLatest(), false, 'the older poll must not repaint')
  // The superseded load finishes last and must still clear its slot.
  manual.release()
  assert.equal(loads.canPoll(), true)
  poll.release()
  assert.equal(loads.canPoll(), true)
})

run('overlapping manual loads resolve loading when the last one settles', () => {
  const loads = createLoadCoordinator()
  const first = loads.begin(false)
  const second = loads.begin(false)
  assert.equal(loads.manualInFlight(), 2)
  first.release()
  assert.equal(loads.manualInFlight(), 1)
  assert.equal(loads.canPoll(), false, 'still one manual load in flight')
  second.release()
  assert.equal(loads.manualInFlight(), 0)
  assert.equal(loads.canPoll(), true)
})

run('a poll started before a manual refresh cannot repaint', () => {
  const loads = createLoadCoordinator()
  const poll = loads.begin(true)
  const manual = loads.begin(false)
  // Poll response lands after the manual response.
  assert.equal(manual.isLatest(), true)
  assert.equal(poll.isLatest(), false)
  manual.release()
  poll.release()
})

run('a poll started after a manual refresh is the newest and may repaint', () => {
  const loads = createLoadCoordinator()
  const manual = loads.begin(false)
  manual.release()
  const poll = loads.begin(true)
  assert.equal(poll.isLatest(), true)
  assert.equal(manual.isLatest(), false)
})

console.log('all loadCoordinator tests passed')
