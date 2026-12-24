<template>
  <span
    v-if="hasBalance"
    class="inline-flex items-center font-mono text-sm text-gray-700 dark:text-gray-300"
    :title="tooltip"
    data-testid="account-balance-value"
  >
    {{ formattedBalance }}
  </span>
  <span v-else class="text-sm text-gray-400 dark:text-dark-500" data-testid="account-balance-empty">--</span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatCurrency } from '@/utils/format'
import type { Account } from '@/types'

const props = defineProps<{
  account: Account
}>()

const { t } = useI18n()

const data = computed(() => props.account.extra?.upstream_billing_probe?.data)
const balance = computed(() => {
  const value = data.value?.balance
  return typeof value === 'number' && Number.isFinite(value) ? value : null
})
const unit = computed(() => {
  const value = data.value?.balance_unit
  return typeof value === 'string' && value.trim() ? value.trim() : 'USD'
})
const hasBalance = computed(() => balance.value !== null)
const formattedBalance = computed(() => {
  const value = balance.value
  if (value === null) return '--'
  try {
    return formatCurrency(value, unit.value)
  } catch {
    return `${unit.value} ${value.toFixed(2)}`
  }
})
const tooltip = computed(() => {
  const raw = data.value?.balance_observed_at
  if (typeof raw !== 'string' || !raw) return ''
  const date = new Date(raw)
  if (!Number.isFinite(date.getTime())) return ''
  return t('admin.accounts.upstreamBilling.balanceUpdatedAt', { value: date.toLocaleString() })
})
</script>
