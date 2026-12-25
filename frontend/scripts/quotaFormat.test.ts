import assert from 'node:assert/strict'
import { formatQuotaAmount, formatQuotaAmountExact } from '../src/lib/account.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

run('quota windows keep exact grouped token amounts', () => {
  assert.equal(formatQuotaAmountExact(500_000_000), '500,000,000')
  assert.equal(formatQuotaAmountExact(499_999_999), '499,999,999')
  assert.equal(formatQuotaAmountExact(450.25), '450.25')
  assert.equal(formatQuotaAmountExact(undefined), '—')
})

run('compact quota display remains available for dense summaries', () => {
  assert.equal(formatQuotaAmount(500_000_000), '500000k')
  assert.equal(formatQuotaAmount(4200), '4.2k')
  assert.equal(formatQuotaAmount(450.25), '450.25')
})

console.log('all quota format tests passed')
