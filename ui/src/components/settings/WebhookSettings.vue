<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Copy, RefreshCw, Send } from '@lucide/vue'
import UiButton from '@/components/ui/UiButton.vue'
import UiField from '@/components/ui/UiField.vue'
import UiSwitch from '@/components/ui/UiSwitch.vue'
import { webhookApi, type EmbyWebhookSettings } from '@/api'
import { confirm } from '@/stores/confirm'
import { errorMessage, toast } from '@/stores/toast'
import { copyText } from '@/utils/format'

const settings = ref<EmbyWebhookSettings>({
  enabled: false,
  token: '',
  notify_library_new: true,
  notify_playback_start: false,
})
const loading = ref(true)
const saving = ref(false)
const rotating = ref(false)
const testing = ref(false)

const webhookUrl = computed(() => {
  const token = settings.value.token?.trim()
  if (!token) return ''
  const origin = typeof window !== 'undefined' ? window.location.origin : ''
  return `${origin}/api/webhook/emby?token=${encodeURIComponent(token)}`
})

async function load() {
  loading.value = true
  try {
    settings.value = await webhookApi.getSettings()
  } catch (err) {
    toast.error(errorMessage(err, '读取 Webhook 配置失败'))
  } finally {
    loading.value = false
  }
}

onMounted(load)

async function save() {
  saving.value = true
  try {
    settings.value = await webhookApi.saveSettings(settings.value)
    toast.success('入库通知 Webhook 配置已保存')
  } catch (err) {
    toast.error(errorMessage(err, '保存失败'))
  } finally {
    saving.value = false
  }
}

async function rotateToken() {
  if (!(await confirm({ title: '重置 Webhook 密钥', message: '重置后旧的 Webhook URL 将立即失效，需要在 Emby 后台重新粘贴新地址。确定继续？', danger: true, confirmText: '重置' }))) return
  rotating.value = true
  try {
    settings.value = await webhookApi.rotateToken()
    toast.success('Webhook 密钥已重置')
  } catch (err) {
    toast.error(errorMessage(err, '重置失败'))
  } finally {
    rotating.value = false
  }
}

async function copyUrl() {
  if (!webhookUrl.value) return
  if (await copyText(webhookUrl.value)) toast.success('Webhook 地址已复制')
}

async function sendTest() {
  testing.value = true
  try {
    await webhookApi.test()
    toast.success('测试通知已发送到 Telegram')
  } catch (err) {
    toast.error(errorMessage(err, '发送测试通知失败'))
  } finally {
    testing.value = false
  }
}
</script>

<template>
  <section class="group">
    <h2>Emby 入库通知 Webhook</h2>
    <p class="faint p">在 Emby 后台「Webhooks」中添加下方地址，即可在媒体入库或开始播放时自动通过已配置的 Telegram 机器人推送通知。</p>
    <UiSwitch v-model="settings.enabled" label="启用 Emby Webhook 接收" description="开启后将校验 URL 中的 token 并把事件格式化推送到 Telegram。" />
    <UiField label="Webhook 接收地址" for="wh-url" help="请将该地址复制到 Emby 后台 → 设置 → Webhooks（支持 JSON 与 multipart/form-data）。">
      <div class="with-btn">
        <input id="wh-url" class="input mono" :value="webhookUrl" readonly />
        <UiButton variant="secondary" :disabled="!webhookUrl" @click="copyUrl"><Copy />复制</UiButton>
        <UiButton variant="secondary" :loading="rotating" @click="rotateToken"><RefreshCw />重置密钥</UiButton>
      </div>
    </UiField>
    <UiSwitch v-model="settings.notify_library_new" label="新媒体入库通知（library.new）" description="影视剧集或电影入库时推送标题、年份与简介。" />
    <UiSwitch v-model="settings.notify_playback_start" label="开始播放通知（playback.start）" description="有用户开始播放媒体时推送通知（用户较多时建议关闭以免刷屏）。" />
    <div class="actions">
      <UiButton variant="primary" :loading="saving" :disabled="loading" @click="save">保存设置</UiButton>
      <UiButton variant="secondary" :loading="testing" :disabled="loading" @click="sendTest"><Send />发送测试通知</UiButton>
    </div>
  </section>
</template>

<style scoped>
.group { display: flex; flex-direction: column; gap: 14px; }
h2 { margin: 0; font-size: 16px; }
.p { margin: 0; font-size: 13px; line-height: 1.55; }
.with-btn { display: flex; gap: 8px; flex-wrap: wrap; }
.with-btn .input { flex: 1; min-width: 220px; }
.actions { display: flex; gap: 10px; flex-wrap: wrap; padding-top: 4px; }
</style>
