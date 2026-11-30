<template>
  <AppLayout>
    <div class="space-y-5">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ t('admin.accountCheckin.title') }}</h2>
          <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.accountCheckin.description') }}</p>
        </div>
        <div class="flex flex-wrap gap-2">
          <button class="btn btn-secondary" :disabled="loading" @click="load"><Icon name="refresh" size="sm" :class="{ 'animate-spin': loading }" />{{ t('admin.accountCheckin.refresh') }}</button>
          <button class="btn btn-secondary" @click="openNotifications"><Icon name="bell" size="sm" />{{ t('admin.accountCheckin.notificationSettings') }}</button>
          <button class="btn btn-primary" :disabled="loading || page.providers.length === 0" @click="openTask()"><Icon name="plus" size="sm" />{{ t('admin.accountCheckin.add') }}</button>
        </div>
      </div>

      <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <div v-for="stat in stats" :key="stat.label" class="card p-4">
          <p class="text-sm text-gray-500 dark:text-dark-400">{{ stat.label }}</p>
          <p class="mt-2 text-2xl font-semibold text-gray-900 dark:text-white">{{ stat.value }}</p>
        </div>
      </div>

      <div class="card overflow-hidden">
        <div class="overflow-x-auto">
          <table class="w-full whitespace-nowrap text-left text-sm">
            <thead class="bg-gray-50 text-gray-500 dark:bg-dark-800 dark:text-dark-400">
              <tr>
                <th v-for="column in columns" :key="column" class="px-4 py-3 font-medium">{{ t('admin.accountCheckin.' + column) }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
              <tr v-for="task in page.tasks" :key="task.account_id">
                <td class="px-4 py-4 font-medium text-gray-900 dark:text-white">{{ task.name }}</td>
                <td class="px-4 py-4">{{ providerLabel(task.provider) }}</td>
                <td class="px-4 py-4">
                  <span>{{ task.schedule_time }}</span>
                  <span class="ml-1 text-xs text-gray-500">{{ providerTimezone(task.provider) }}</span>
                  <div class="mt-1 text-xs text-gray-500">{{ t(task.enabled ? 'admin.accountCheckin.enabled' : 'admin.accountCheckin.disabled') }}</div>
                </td>
                <td class="px-4 py-4">
                  <span :class="statusClass(task.status)">{{ statusLabel(task.status) }}</span>
                  <div v-if="task.detail" class="mt-1 max-w-56 truncate text-xs text-gray-500" :title="task.detail">{{ task.detail }}</div>
                </td>
                <td class="px-4 py-4 tabular-nums">{{ task.credit || 0 }}</td>
                <td class="px-4 py-4">
                  <div class="flex gap-2">
                    <button class="btn btn-secondary btn-sm" :disabled="running.has(task.account_id) || ['success', 'already', 'running'].includes(task.status)" @click="run(task.account_id)">{{ t('admin.accountCheckin.run') }}</button>
                    <button class="btn btn-secondary btn-sm" @click="openTask(task)">{{ t('admin.accountCheckin.edit') }}</button>
                    <button class="btn btn-secondary btn-sm text-red-600" :disabled="running.has(task.account_id)" @click="deleting = task">{{ t('admin.accountCheckin.remove') }}</button>
                  </div>
                </td>
              </tr>
              <tr v-if="page.tasks.length === 0">
                <td :colspan="columns.length" class="px-4 py-10 text-center text-gray-500">{{ t(loading ? 'admin.accountCheckin.loading' : 'admin.accountCheckin.empty') }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <div class="card p-4">
        <div class="mb-3 flex items-center justify-between">
          <h3 class="font-semibold text-gray-900 dark:text-white">{{ t('admin.accountCheckin.history') }}</h3>
          <button class="btn btn-secondary btn-sm" :disabled="loading" @click="load">{{ t('admin.accountCheckin.refresh') }}</button>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full whitespace-nowrap text-left text-sm">
            <thead class="text-gray-500 dark:text-dark-400">
              <tr>
                <th v-for="column in ['account', 'provider', 'day', 'status', 'credit', 'attempts', 'detail']" :key="column" class="px-3 py-2 font-medium">{{ t('admin.accountCheckin.' + column) }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
              <tr v-for="record in history" :key="record.provider + ':' + record.account_id + ':' + record.day">
                <td class="px-3 py-2">{{ record.name }}</td>
                <td class="px-3 py-2">{{ providerLabel(record.provider) }}</td>
                <td class="px-3 py-2">{{ record.day }}</td>
                <td class="px-3 py-2"><span :class="statusClass(record.status)">{{ statusLabel(record.status) }}</span></td>
                <td class="px-3 py-2">{{ record.credit }}</td>
                <td class="px-3 py-2">{{ record.attempts }}</td>
                <td class="px-3 py-2">{{ record.detail }}</td>
              </tr>
              <tr v-if="history.length === 0"><td colspan="7" class="py-6 text-center text-gray-500">{{ t('admin.accountCheckin.noRecords') }}</td></tr>
            </tbody>
          </table>
        </div>
      </div>
    </div>

    <BaseDialog :show="showTask" :title="t(editing ? 'admin.accountCheckin.edit' : 'admin.accountCheckin.add')" width="normal" @close="showTask = false">
      <form class="space-y-4" @submit.prevent="saveTask">
        <label class="block space-y-1">
          <span class="text-sm font-medium">{{ t('admin.accountCheckin.provider') }}</span>
          <select v-model="form.provider" class="input w-full" :disabled="editing" required @change="form.account_id = 0">
            <option v-for="p in page.providers" :key="p.id" :value="p.id">{{ p.label }}</option>
          </select>
        </label>
        <label class="block space-y-1">
          <span class="text-sm font-medium">{{ t('admin.accountCheckin.account') }}</span>
          <select v-model.number="form.account_id" class="input w-full" :disabled="editing" required>
            <option :value="0" disabled>{{ t('admin.accountCheckin.chooseAccount') }}</option>
            <option v-if="editing && !accountOptions.some(a => a.id === form.account_id)" :value="form.account_id">{{ editingName }}</option>
            <option v-for="account in accountOptions" :key="account.id" :value="account.id">{{ account.name }}</option>
          </select>
        </label>
        <label class="block space-y-1">
          <span class="text-sm font-medium">{{ t('admin.accountCheckin.schedule') }} ({{ providerTimezone(form.provider) }})</span>
          <input v-model="form.schedule_time" type="time" class="input w-full" required />
        </label>
        <label class="flex items-center gap-2 text-sm">
          <input v-model="form.enabled" type="checkbox" class="rounded" />{{ t('admin.accountCheckin.auto') }}
        </label>
        <p class="text-xs text-gray-500">{{ t('admin.accountCheckin.scheduleHint') }}</p>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary" @click="showTask = false">{{ t('admin.accountCheckin.cancel') }}</button>
          <button type="submit" class="btn btn-primary" :disabled="saving || !form.account_id">{{ t('admin.accountCheckin.save') }}</button>
        </div>
      </form>
    </BaseDialog>

    <BaseDialog :show="!!deleting" :title="t('admin.accountCheckin.remove')" width="narrow" @close="deleting = null">
      <p class="text-sm">{{ t('admin.accountCheckin.removeConfirm', { name: deleting?.name }) }}</p>
      <template #footer>
        <button class="btn btn-secondary" @click="deleting = null">{{ t('admin.accountCheckin.cancel') }}</button>
        <button class="btn btn-primary" :disabled="saving" @click="removeTask">{{ t('admin.accountCheckin.remove') }}</button>
      </template>
    </BaseDialog>

    <BaseDialog :show="showNotifications" :title="t('admin.accountCheckin.notificationSettings')" width="wide" @close="closeNotifications">
      <div v-if="notificationLoading" class="py-6 text-center text-gray-500">{{ t('admin.accountCheckin.loading') }}</div>
      <div v-else class="space-y-5">
        <div class="space-y-4 rounded-xl border border-gray-200 p-4 dark:border-dark-700">
          <div class="flex items-center justify-between">
            <div>
              <h3 class="font-semibold text-gray-900 dark:text-white">Telegram</h3>
              <p class="mt-1 text-xs text-gray-500">{{ t('admin.accountCheckin.telegramHint') }}</p>
            </div>
            <label class="flex items-center gap-2 text-sm"><input v-model="notificationForm.telegram_enabled" type="checkbox" class="rounded" />{{ t('admin.accountCheckin.enabled') }}</label>
          </div>
          <label class="block space-y-1">
            <span class="text-sm font-medium">Bot Token</span>
            <input v-model="notificationForm.telegram_token" type="password" autocomplete="new-password" class="input w-full" :disabled="notificationForm.clear_token" :placeholder="t(notificationConfigured ? 'admin.accountCheckin.tokenSaved' : 'admin.accountCheckin.enterToken')" />
          </label>
          <label v-if="notificationConfigured" class="flex items-center gap-2 text-xs text-gray-500"><input v-model="notificationForm.clear_token" type="checkbox" class="rounded" @change="notificationForm.telegram_token = ''" />{{ t('admin.accountCheckin.clearToken') }}</label>
          <label class="block space-y-1">
            <span class="text-sm font-medium">Chat ID</span>
            <input v-model.trim="notificationForm.telegram_chat_id" class="input w-full" placeholder="-100..." />
          </label>
          <div class="space-y-2">
            <h4 class="text-sm font-medium">{{ t('admin.accountCheckin.events') }}</h4>
            <label class="flex items-center gap-2 text-sm"><input v-model="notificationForm.checkin_success" type="checkbox" class="rounded" />{{ t('admin.accountCheckin.successNotice') }}</label>
            <label class="flex items-center gap-2 text-sm"><input v-model="notificationForm.checkin_failure" type="checkbox" class="rounded" />{{ t('admin.accountCheckin.failureNotice') }}</label>
          </div>
          <div class="flex flex-wrap justify-end gap-2">
            <button class="btn btn-secondary" :disabled="notificationSaving || notificationTesting" @click="testNotification">{{ t('admin.accountCheckin.testNotification') }}</button>
            <button class="btn btn-primary" :disabled="notificationSaving" @click="saveNotifications">{{ t('admin.accountCheckin.save') }}</button>
          </div>
        </div>
        <div>
          <div class="mb-2 flex items-center justify-between">
            <h3 class="font-semibold">{{ t('admin.accountCheckin.deliveryHistory') }}</h3>
            <button class="btn btn-secondary btn-sm" @click="loadDeliveries">{{ t('admin.accountCheckin.refresh') }}</button>
          </div>
          <div class="max-h-72 overflow-auto">
            <table class="w-full whitespace-nowrap text-left text-sm">
              <thead class="text-gray-500"><tr><th class="p-2">{{ t('admin.accountCheckin.day') }}</th><th class="p-2">{{ t('admin.accountCheckin.events') }}</th><th class="p-2">{{ t('admin.accountCheckin.status') }}</th><th class="p-2">{{ t('admin.accountCheckin.detail') }}</th></tr></thead>
              <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
                <tr v-for="delivery in deliveries" :key="delivery.id"><td class="p-2">{{ new Date(delivery.created_at).toLocaleString() }}</td><td class="p-2">{{ t('admin.accountCheckin.event.' + delivery.event) }}</td><td class="p-2"><span :class="statusClass(delivery.status)">{{ statusLabel(delivery.status) }}</span></td><td class="p-2">{{ delivery.detail || '—' }}</td></tr>
                <tr v-if="deliveries.length === 0"><td colspan="4" class="py-5 text-center text-gray-500">{{ t('admin.accountCheckin.noRecords') }}</td></tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores/app'
import { accountCheckinAPI, type CheckinPage, type CheckinTask, type CheckinTaskView, type CheckinRecord, type NotificationDelivery, type NotificationSettingsUpdate } from '@/api/admin/accountCheckin'

const { t, te } = useI18n()
const app = useAppStore()
const page = ref<CheckinPage>({ providers: [], accounts: [], tasks: [] })
const history = ref<CheckinRecord[]>([])
const loading = ref(false)
const saving = ref(false)
const running = reactive(new Set<number>())
const showTask = ref(false)
const editing = ref(false)
const editingName = ref('')
const deleting = ref<CheckinTaskView | null>(null)
const form = reactive<CheckinTask>({ account_id: 0, provider: '', enabled: false, schedule_time: '08:00' })
const columns = ['account', 'provider', 'schedule', 'status', 'credit', 'actions']
const stats = computed(() => [
  { label: t('admin.accountCheckin.taskCount'), value: page.value.tasks.length },
  { label: t('admin.accountCheckin.todaySuccess'), value: page.value.tasks.filter(task => ['success', 'already'].includes(task.status)).length },
  { label: t('admin.accountCheckin.todayCredit'), value: page.value.tasks.reduce((n, task) => n + (task.credit || 0), 0).toLocaleString(undefined, { maximumFractionDigits: 2 }) },
])
const accountOptions = computed(() => page.value.accounts.filter(a => a.provider === form.provider && (editing.value || !page.value.tasks.some(task => task.account_id === a.id))))
const providerLabel = (id: string) => page.value.providers.find(p => p.id === id)?.label || id
const providerTimezone = (id: string) => page.value.providers.find(p => p.id === id)?.timezone || ''
function statusLabel(status: string) {
  const key = 'admin.accountCheckin.states.' + status
  return te(key) ? t(key) : status
}
function statusClass(status: string) {
  if (['success', 'already', 'sent'].includes(status)) return 'badge badge-success'
  if (['retry', 'running', 'sending', 'pending'].includes(status)) return 'badge badge-warning'
  if (['failed', 'not_eligible', 'auth_required'].includes(status)) return 'badge badge-danger'
  return 'badge badge-gray'
}
function fail(error: unknown) {
  const message = error && typeof error === 'object' && 'message' in error ? String(error.message) : t('admin.accountCheckin.error')
  app.showError(message)
}
async function load() {
  loading.value = true
  try {
    const [result, records] = await Promise.all([accountCheckinAPI.list(), accountCheckinAPI.history()])
    page.value = result
    history.value = records
  } catch (error) { fail(error) } finally { loading.value = false }
}
function openTask(task?: CheckinTaskView) {
  editing.value = !!task
  editingName.value = task?.name || ''
  Object.assign(form, task ? { account_id: task.account_id, provider: task.provider, enabled: task.enabled, schedule_time: task.schedule_time } : { account_id: 0, provider: page.value.providers[0]?.id || '', enabled: false, schedule_time: '08:00' })
  showTask.value = true
}
async function saveTask() {
  saving.value = true
  try {
    await accountCheckinAPI.save({ ...form })
    showTask.value = false
    app.showSuccess(t('admin.accountCheckin.saved'))
    await load()
  } catch (error) { fail(error) } finally { saving.value = false }
}
async function removeTask() {
  if (!deleting.value) return
  saving.value = true
  try {
    await accountCheckinAPI.remove(deleting.value.account_id)
    deleting.value = null
    await load()
  } catch (error) { fail(error) } finally { saving.value = false }
}
async function run(id: number) {
  running.add(id)
  try {
    const outcome = await accountCheckinAPI.run(id)
    if (['success', 'already'].includes(outcome.status)) app.showSuccess(statusLabel(outcome.status))
    else app.showError(statusLabel(outcome.status) + (outcome.detail ? ': ' + outcome.detail : ''))
    await load()
  } catch (error) { fail(error) } finally { running.delete(id) }
}
const showNotifications = ref(false)
const notificationLoading = ref(false)
const notificationSaving = ref(false)
const notificationTesting = ref(false)
const notificationConfigured = ref(false)
const notificationForm = reactive<NotificationSettingsUpdate>({ telegram_enabled: false, telegram_token: '', telegram_chat_id: '', clear_token: false, checkin_success: true, checkin_failure: true })
const deliveries = ref<NotificationDelivery[]>([])
async function readSettings() {
  const settings = await accountCheckinAPI.getNotificationSettings()
  notificationConfigured.value = settings.telegram_configured
  Object.assign(notificationForm, {
    telegram_enabled: settings.telegram_enabled,
    telegram_chat_id: settings.telegram_chat_id,
    checkin_success: settings.checkin_success,
    checkin_failure: settings.checkin_failure,
    telegram_token: '',
    clear_token: false,
  })
}
async function loadDeliveries() {
  try { deliveries.value = await accountCheckinAPI.notificationHistory() } catch (error) { fail(error) }
}
function closeNotifications() {
  notificationForm.telegram_token = ''
  showNotifications.value = false
}
async function openNotifications() {
  showNotifications.value = true
  notificationLoading.value = true
  try { await Promise.all([readSettings(), loadDeliveries()]) } catch (error) { fail(error); showNotifications.value = false } finally { notificationLoading.value = false }
}
async function saveNotifications() {
  notificationSaving.value = true
  try {
    await accountCheckinAPI.saveNotificationSettings({ ...notificationForm })
    await readSettings()
    app.showSuccess(t('admin.accountCheckin.saved'))
  } catch (error) { fail(error) } finally { notificationSaving.value = false }
}
async function testNotification() {
  notificationTesting.value = true
  try {
    await accountCheckinAPI.testNotification()
    app.showSuccess(t('admin.accountCheckin.testQueued'))
    await loadDeliveries()
  } catch (error) { fail(error) } finally { notificationTesting.value = false }
}
onMounted(load)
</script>
