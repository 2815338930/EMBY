<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ShieldAlert, Trash2 } from '@lucide/vue'
import UiButton from '@/components/ui/UiButton.vue'
import UiField from '@/components/ui/UiField.vue'
import UiSwitch from '@/components/ui/UiSwitch.vue'
import { shareRiskApi, type ShareRiskEvent, type ShareRiskSettings } from '@/api'
import { errorMessage, toast } from '@/stores/toast'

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
const loading = ref(true)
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

onMounted(load)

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
  <section class="group">
    <h2>防倒卖风控策略</h2>
    <p class="faint p">通过滑动时间窗实时统计单账号的不同 IP 与跨地区跳变数量，及时发现账号合租或倒卖行为。</p>
    <UiSwitch v-model="settings.enabled" label="启用防倒卖风控引擎" description="关闭后不再统计或触发 IP 异常告警。" />
    <div class="grid">
      <UiField label="检测时间窗（分钟）" for="rk-win" help="5–1440 分钟">
        <input id="rk-win" v-model.number="settings.window_minutes" class="input num" type="number" min="5" max="1440" />
      </UiField>
      <UiField label="触发告警冷却（分钟）" for="rk-cd" help="同一账号在此时间内不重复告警">
        <input id="rk-cd" v-model.number="settings.cooldown_minutes" class="input num" type="number" min="1" max="1440" />
      </UiField>
      <UiField label="最大不同 IP 数" for="rk-ips" help="0 表示不限制">
        <input id="rk-ips" v-model.number="settings.max_ips" class="input num" type="number" min="0" max="100" />
      </UiField>
      <UiField label="最大跨地区数" for="rk-reg" help="0 表示不限制">
        <input id="rk-reg" v-model.number="settings.max_regions" class="input num" type="number" min="0" max="50" />
      </UiField>
    </div>
    <UiSwitch v-model="settings.notify_telegram" label="触发时推送 Telegram 告警" />
    <UiSwitch v-model="settings.auto_suspend" label="触发时自动封禁账号并踢出在线会话" description="开启后，一旦超过阈值会自动停用该分享账号并强制下线其所有设备。" />
    <div class="actions">
      <UiButton variant="primary" :loading="saving" @click="save">保存风控规则</UiButton>
    </div>
  </section>

  <section class="group">
    <div class="head-row">
      <h2><ShieldAlert class="ico" />近期风控事件（{{ events.length }}）</h2>
      <UiButton v-if="events.length" variant="ghost" size="sm" @click="clearEvents"><Trash2 />清空记录</UiButton>
    </div>
    <p v-if="loading && !events.length" class="faint p">正在加载…</p>
    <p v-else-if="!events.length" class="faint p">暂无异常风控记录。</p>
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
</template>

<style scoped>
.group { display: flex; flex-direction: column; gap: 12px; padding-bottom: 22px; margin-bottom: 22px; border-bottom: 1px solid var(--border); }
.group:last-child { padding-bottom: 0; margin-bottom: 0; border-bottom: 0; }
.group h2 { margin: 0; font-size: 14.5px; font-weight: 700; display: flex; align-items: center; gap: 6px; }
.head-row { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.ico { width: 16px; height: 16px; color: var(--warn); }
.p { margin: 0; font-size: 12.5px; }
.grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.actions { display: flex; justify-content: flex-start; padding-top: 4px; }
.event-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.event-item { padding: 11px 13px; border-radius: var(--radius-sm); background: var(--surface-2); border: 1px solid var(--border); display: flex; flex-direction: column; gap: 4px; }
.event-top { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.event-top .time { margin-left: auto; font-size: 11.5px; }
.event-detail { margin: 0; font-size: 12.5px; color: var(--text-2); }
.event-ips { margin: 0; font-size: 11.5px; color: var(--text-3); word-break: break-all; }
.pill { display: inline-flex; align-items: center; height: 20px; padding: 0 8px; border-radius: 999px; font-size: 11px; font-weight: 600; }
.pill.warn { color: var(--warn); background: var(--warn-soft); }
.pill.bad { color: var(--bad); background: var(--bad-soft); }
@media (max-width: 640px) {
  .grid { grid-template-columns: 1fr; }
}
</style>
