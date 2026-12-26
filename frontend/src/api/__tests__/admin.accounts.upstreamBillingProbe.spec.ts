import { beforeEach, describe, expect, it, vi } from 'vitest'

const { get, post, put } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn()
}))

vi.mock('@/api/client', () => ({
  apiClient: { get, post, put }
}))

import {
  fetchNewAPIGroups,
  fetchXcpcaiModelRatios,
  getUpstreamBillingProbeSettings,
  previewUpstreamGroup,
  probeUpstreamBilling,
  probeUpstreamBillingBatch,
  setUpstreamBillingProbeEnabled,
  updateUpstreamBillingProbeSettings
} from '@/api/admin/accounts'

describe('admin account upstream billing probe API', () => {
  beforeEach(() => {
    get.mockReset()
    post.mockReset()
    put.mockReset()
  })

  it('reads and updates global settings', async () => {
    const settings = {
      enabled: true,
      interval_minutes: 30,
      dingtalk_webhook_url: '',
      dingtalk_webhook_secret: '',
      balance_alert_threshold: 0
    }
    get.mockResolvedValueOnce({ data: settings })
    put.mockResolvedValueOnce({ data: settings })

    await expect(getUpstreamBillingProbeSettings()).resolves.toEqual(settings)
    await expect(updateUpstreamBillingProbeSettings(settings)).resolves.toEqual(settings)
    expect(get).toHaveBeenCalledWith('/admin/accounts/upstream-billing-probe/settings')
    expect(put).toHaveBeenCalledWith('/admin/accounts/upstream-billing-probe/settings', settings)
  })

  it('uses dedicated account and batch endpoints', async () => {
    const result = { account_id: 7, snapshot: { status: 'unsupported' } }
    put.mockResolvedValueOnce({ data: {} })
    post.mockResolvedValueOnce({ data: result })
    post.mockResolvedValueOnce({ data: { results: [result] } })

    await setUpstreamBillingProbeEnabled(7, true)
    await expect(probeUpstreamBilling(7)).resolves.toEqual(result)
    await expect(probeUpstreamBillingBatch([7])).resolves.toEqual([result])

    expect(put).toHaveBeenCalledWith('/admin/accounts/7/upstream-billing-probe', { enabled: true })
    expect(post).toHaveBeenNthCalledWith(1, '/admin/accounts/7/upstream-billing-probe')
    expect(post).toHaveBeenNthCalledWith(2, '/admin/accounts/upstream-billing-probe/batch', { account_ids: [7] })
  })

  it('maps upstream group text to editable fields and skips empty values', async () => {
    const source = { account_id: 7 }
    post.mockResolvedValueOnce({ data: { group_name: '标准组', group_description: '共享账号' } })
    await expect(previewUpstreamGroup(source)).resolves.toEqual({ name: '标准组', notes: '共享账号' })
    post.mockResolvedValueOnce({ data: { group_name: '标准组', group_description: '' } })
    await expect(previewUpstreamGroup(source)).resolves.toEqual({ name: '标准组' })
    expect(post).toHaveBeenCalledWith('/admin/accounts/upstream-billing-probe/group-preview', source, { signal: undefined })
  })

  it('fetches NewAPI groups from the dedicated endpoint', async () => {
    const source = {
      platform: 'openai',
      base_url: 'https://newapi.example.com/v1',
      access_token: 'tok',
      user_id: '34',
      proxy_id: null
    }
    const groups = [{ name: 'ChatGPT', ratio: 0.08, description: 'ChatGPT group' }]
    post.mockResolvedValueOnce({ data: { groups } })

    await expect(fetchNewAPIGroups(source)).resolves.toEqual(groups)
    expect(post).toHaveBeenCalledWith('/admin/accounts/newapi/group-list', source, { signal: undefined })
  })

  it('fetches xcpcai computed model ratios from the dedicated endpoint', async () => {
    const source = {
      platform: 'openai',
      base_url: 'https://xcpcai.com/v1',
      portal_token: 'pat-test-token',
      proxy_id: null
    }
    const models = [
      {
        model_id: 'gpt-6.3-astra',
        display_name: 'gpt-6.3-astra',
        input_price: 0.4,
        output_price: 2,
        cached_price: 0.02,
        ratio: 0.05
      }
    ]
    post.mockResolvedValueOnce({ data: { models } })
    const controller = new AbortController()

    await expect(fetchXcpcaiModelRatios(source, controller.signal)).resolves.toEqual(models)
    expect(post).toHaveBeenCalledWith('/admin/accounts/xcpcai/model-ratios', source, { signal: controller.signal })
  })
})
