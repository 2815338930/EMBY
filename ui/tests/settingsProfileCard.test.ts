import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import SettingsView from '@/views/SettingsView.vue'

const mockApi = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
}))

const mockSitesApi = vi.hoisted(() => ({
  capabilities: vi.fn(),
}))

const mockToast = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
  info: vi.fn(),
}))

vi.mock('vue-router', () => ({
  useRoute: () => ({ query: {} }),
}))

vi.mock('@/api', () => ({
  api: mockApi,
  sitesApi: mockSitesApi,
}))

vi.mock('@/stores/toast', () => ({
  toast: mockToast,
  errorMessage: (err: unknown, fallback = 'error') => (err instanceof Error ? err.message : fallback),
}))

vi.mock('@/stores/confirm', () => ({
  confirm: vi.fn().mockResolvedValue(true),
}))

describe('SettingsView 播放器首页个人信息卡片设置 (v1.8.5)', () => {
  const baseSettings = {
    traffic_billing_mode: 'bidirectional',
    traffic_reset_day: 1,
    schedule_timezone: 'Asia/Shanghai',
    probe_timeout_ms: 5000,
    ping_cache_minutes: 10,
    in_player_site_switch_enabled: true,
    in_player_profile_enabled: true,
    in_player_profile_notice: '',
    log_enabled: true,
    log_level: 'info',
    log_retention_days: 30,
  }

  beforeEach(() => {
    vi.clearAllMocks()
    mockApi.get.mockResolvedValue({ ...baseSettings })
    mockSitesApi.capabilities.mockResolvedValue({ app_version: 'v1.8.5' })
    mockApi.post.mockImplementation(async (_url: string, body: Record<string, unknown>) => ({ ...body }))
  })

  it('renders profile card switch and notice input and submits updates', async () => {
    const wrapper = mount(SettingsView, {
      global: {
        stubs: {
          RouterLink: true,
          TlsSettings: true,
          EdgeAutoHttpsSettings: true,
          TelegramSettings: true,
          UpdateSettings: true,
          ClientFilterSettings: true,
        },
      },
    })
    await flushPromises()

    const textarea = wrapper.find('#st-profile-notice')
    expect(textarea.exists()).toBe(true)
    expect((textarea.element as HTMLTextAreaElement).disabled).toBe(false)

    await textarea.setValue('今晚维护 10 分钟')
    await flushPromises()

    const saveBtn = wrapper.findAll('.savebar button').find(b => b.text().trim() === '保存')
    expect(saveBtn).toBeTruthy()
    await saveBtn!.trigger('click')
    await flushPromises()

    expect(mockApi.post).toHaveBeenCalledWith(
      '/api/system-settings',
      expect.objectContaining({
        in_player_profile_enabled: true,
        in_player_profile_notice: '今晚维护 10 分钟',
      }),
    )
    expect(mockToast.success).toHaveBeenCalled()
  })
})
