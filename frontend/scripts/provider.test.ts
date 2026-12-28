import assert from 'node:assert/strict'
import { accountProviderFamilyLabel, accountProviderLabel, isKiroProvider } from '../src/lib/provider.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

const key = (name: string) => name

run('Kiro family and region labels resolve to i18n keys', () => {
  assert.equal(isKiroProvider('Kiro'), true)
  assert.equal(accountProviderFamilyLabel('kiro', key), 'Kiro')
  assert.equal(accountProviderLabel('kiro', 'us-east-1', key), 'accountTypeKiroUS')
  assert.equal(accountProviderLabel('kiro', 'eu-central-1', key), 'accountTypeKiroEU')
})

run('existing provider labels stay unchanged', () => {
  assert.equal(accountProviderFamilyLabel('qoder', key), 'Qoder')
  assert.equal(accountProviderLabel('qoder', 'cn', key), 'accountTypeQoderCN')
  assert.equal(accountProviderLabel('opencode', 'zen', key), 'accountTypeOpenCodeZen')
  assert.equal(accountProviderLabel('opencode', 'go', key), 'accountTypeOpenCodeGo')
})

console.log('all provider tests passed')
