import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountBalanceCell from '../AccountBalanceCell.vue'
import type { Account } from '@/types'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${Object.values(params).join(',')}` : key
    })
  }
})

vi.mock('@/utils/format', () => ({
  formatCurrency: (amount: number, currency: string) => `${currency} ${amount.toFixed(2)}`
}))

const makeAccount = (overrides: Partial<Account> = {}): Account => ({
  id: 1,
  name: 'upstream',
  platform: 'openai',
  type: 'apikey',
  proxy_id: null,
  concurrency: 1,
  priority: 1,
  status: 'active',
  error_message: null,
  last_used_at: null,
  expires_at: null,
  auto_pause_on_expired: false,
  created_at: '2026-07-13T00:00:00Z',
  updated_at: '2026-07-13T00:00:00Z',
  schedulable: true,
  rate_limited_at: null,
  rate_limit_reset_at: null,
  overload_until: null,
  temp_unschedulable_until: null,
  temp_unschedulable_reason: null,
  session_window_start: null,
  session_window_end: null,
  session_window_status: null,
  ...overrides
})

const billingData = {
  object: 'sub2api.key_billing' as const,
  schema_version: 1 as const,
  billing_scope: 'token' as const,
  group_rate_multiplier: 0.8,
  resolved_rate_multiplier: 0.8,
  peak_rate_enabled: false,
  effective_rate_multiplier: 0.8,
  observed_at: '2026-07-13T00:00:00Z',
  balance: 12.34,
  balance_unit: 'USD',
  balance_observed_at: '2026-07-13T01:00:00Z'
}

describe('AccountBalanceCell', () => {
  it('renders the upstream balance and its update time', () => {
    const wrapper = mount(AccountBalanceCell, {
      props: {
        account: makeAccount({
          extra: {
            upstream_billing_probe: {
              status: 'ok',
              data: billingData,
              last_attempt_at: '2026-07-13T01:00:00Z',
              next_probe_at: '2026-07-13T01:30:00Z'
            }
          }
        })
      }
    })

    const value = wrapper.get('[data-testid="account-balance-value"]')
    expect(value.text()).toBe('USD 12.34')
    expect(value.attributes('title')).toContain('admin.accounts.upstreamBilling.balanceUpdatedAt:')
    wrapper.unmount()
  })

  it('shows two dashes when the account has no probe snapshot', () => {
    const wrapper = mount(AccountBalanceCell, {
      props: { account: makeAccount() }
    })

    expect(wrapper.get('[data-testid="account-balance-empty"]').text()).toBe('--')
    wrapper.unmount()
  })

  it('shows two dashes when the snapshot has no balance field', () => {
    const { balance: _balance, balance_unit: _unit, balance_observed_at: _observedAt, ...withoutBalance } = billingData
    const wrapper = mount(AccountBalanceCell, {
      props: {
        account: makeAccount({
          extra: {
            upstream_billing_probe: {
              status: 'ok',
              data: withoutBalance,
              last_attempt_at: '2026-07-13T01:00:00Z',
              next_probe_at: '2026-07-13T01:30:00Z'
            }
          }
        })
      }
    })

    expect(wrapper.get('[data-testid="account-balance-empty"]').text()).toBe('--')
    wrapper.unmount()
  })

  it('renders a zero balance as a real value', () => {
    const wrapper = mount(AccountBalanceCell, {
      props: {
        account: makeAccount({
          extra: {
            upstream_billing_probe: {
              status: 'ok',
              data: { ...billingData, balance: 0 },
              last_attempt_at: '2026-07-13T01:00:00Z',
              next_probe_at: '2026-07-13T01:30:00Z'
            }
          }
        })
      }
    })

    expect(wrapper.get('[data-testid="account-balance-value"]').text()).toBe('USD 0.00')
    wrapper.unmount()
  })
})
