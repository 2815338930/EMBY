<script setup lang="ts">
import { ref, watch } from 'vue'
import { ShieldAlert, Trash2 } from '@lucide/vue'
import UiDrawer from '@/components/ui/UiDrawer.vue'
import UiButton from '@/components/ui/UiButton.vue'
import UiSwitch from '@/components/ui/UiSwitch.vue'
import { shareRiskApi, type ShareRiskEvent, type ShareRiskSettings } from '@/api'
import { errorMessage, toast } from '@/stores/toast'

const props = defineProps<{ open: boolean }>()
const emit = defineEmits<{ close: []; updated: [] }>()

const settings = ref<ShareRiskSettings>({
  enabled: true,
  window_minutes: 60,
  max_ips: 5,
  max_regions: 3,
  auto_suspend: false,
  notify_telegram: true,
  cooldown_minutes: 30,
})
const events = ref<ShareRiskEvent[]>([])
const loading = ref(false)
const saving = ref(false)

async function load() {
  loading.value = true
  try {
    const [s, e] = await Promise.all([shareRiskApi.getSettings(), shareRiskApi.listEvents()])
    settings.value = s
    events.value = e || []
  } catch (err) {
    toast.error(errorMessage(err, '读取风控配置失败'))
  } finally {
    loading.value = false
  }
}

watch(
  () => props.open,
  open => {
    if (open) load()
  },
  { immediate: true },
)

async function save() {
  saving.value = true
  try {
    settings.value = await shareRiskApi.saveSettings(settings.value)
    toast.success('防倒卖风控规则已保存')
  } catch (err) {
    toast.error(errorMessage(err, '保存失败'))
  } finally {
    saving.value = false
  }
}

async function clearEvents() {
  try {
    await shareRiskApi.clearEvents()
    events.value = []
    toast.success('风控记录已清空')
  } catch (err) {
    toast.error(errorMessage(err))
  }
}
</script>

<template>
  <UiDrawer :open="open" title="防倒卖风控中心" subtitle="检测短时间多 IP / 跨地区登录与播放异常，防止账号倒卖" :width="520" @close="emit('close')">
    <div class="risk-stack">
      <section class="risk-card">
        <div class="risk-head">
          <h3>风控策略</h3>
          <UiSwitch v-model="settings.enabled" label="启用风控" />
        </div>
        <div class="risk-grid">
          <label>
            <span>检测时间窗（分钟）</span>
            <input v-model.number="settings.window_minutes" class="input" type="number" min="5" max="1440" />
          </label>
          <label>
            <span>触发告警冷却（分钟）</span>
            <input v-model.number="settings.cooldown_minutes" class="input" type="number" min="1" max="1440" />
          </label>
          <label>
            <span>单账号最大不同 IP 数（0 不限）</span>
            <input v-model.number="settings.max_ips" class="input" type="number" min="0" max="100" />
          </label>
          <label>
            <span>单账号最大跨地区数（0 不限）</span>
            <input v-model.number="settings.max_regions" class="input" type="number" min="0" max="50" />
          </label>
        </div>
        <div class="risk-toggles">
          <UiSwitch v-model="settings.notify_telegram" label="触发时发送 Telegram 告警" />
          <UiSwitch v-model="settings.auto_suspend" label="触发时自动封禁账号并踢出在线会话" />
        </div>
        <div class="risk-actions">
          <UiButton variant="primary" :disabled="saving" @click="save">{{ saving ? '保存中…' : '保存风控规则' }}</UiButton>
        </div>
      </section>

      <section class="risk-card">
        <div class="risk-head">
          <h3><ShieldAlert class="ico" />近期风险事件（{{ events.length }}）</h3>
          <UiButton v-if="events.length" variant="ghost" size="sm" @click="clearEvents"><Trash2 />清空</UiButton>
        </div>
        <p v-if="loading && !events.length" class="faint">正在加载…</p>
        <p v-else-if="!events.length" class="faint">暂无异常风控记录。</p>
        <ul v-else class="event-list">
          <li v-for="ev in events" :key="ev.id" class="event-item">
            <div class="event-top">
              <strong>{{ ev.username }}</strong>
              <span class="pill" :class="ev.action_taken === 'suspended' ? 'bad' : 'warn'">
                {{ ev.action_taken === 'suspended' ? '已自动封禁' : '仅告警' }}
              </span>
              <span class="faint time">{{ ev.created_at }}</span>
            </div>
            <p class="event-detail">{{ ev.detail }}</p>
            <p v-if="ev.sample_ips" class="mono event-ips">{{ ev.sample_ips }}</p>
          </li>
        </ul>
      </section>
    </div>
  </UiDrawer>
</template>

<style scoped>
.risk-stack { display: flex; flex-direction: column; gap: 16px; }
.risk-card { padding: 16px; border-radius: var(--radius-md); background: var(--surface); border: 1px solid var(--border); display: flex; flex-direction: column; gap: 12px; }
.risk-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.risk-head h3 { margin: 0; font-size: 14.5px; font-weight: 700; display: flex; align-items: center; gap: 6px; }
.ico { width: 16px; height: 16px; color: var(--warn); }
.risk-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.risk-grid label { display: flex; flex-direction: column; gap: 5px; font-size: 12px; color: var(--text-2); }
.risk-toggles { display: flex; flex-direction: column; gap: 8px; padding-top: 4px; }
.risk-actions { display: flex; justify-content: flex-end; }
.faint { margin: 0; font-size: 12.5px; color: var(--text-3); }
.event-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.event-item { padding: 10px 12px; border-radius: var(--radius-sm); background: var(--surface-2); border: 1px solid var(--border); display: flex; flex-direction: column; gap: 4px; }
.event-top { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.event-top .time { margin-left: auto; font-size: 11.5px; }
.event-detail { margin: 0; font-size: 12.5px; color: var(--text-2); }
.event-ips { margin: 0; font-size: 11.5px; color: var(--text-3); word-break: break-all; }
.pill { display: inline-flex; align-items: center; height: 20px; padding: 0 8px; border-radius: 999px; font-size: 11px; font-weight: 600; }
.pill.warn { color: var(--warn); background: var(--warn-soft); }
.pill.bad { color: var(--bad); background: var(--bad-soft); }
@media (max-width: 560px) {
  .risk-grid { grid-template-columns: 1fr; }
}
</style>
