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
              <tr v-for="task in page.tasks" :key="task.id" class="align-middle transition-colors hover:bg-gray-50/60 dark:hover:bg-dark-800/40">
                <td class="px-4 py-3">
                  <div class="max-w-56 truncate font-medium text-gray-900 dark:text-white" :title="task.name">{{ task.name }}</div>
                  <button type="button" class="mt-1 inline-flex items-center gap-1.5 rounded-md px-1 py-0.5 text-xs font-medium text-primary-600 hover:bg-primary-50 dark:text-primary-400 dark:hover:bg-primary-900/20" @click="openTaskDetails(task.id)">
                    <Icon name="eye" size="xs" />{{ t('admin.accountCheckin.memberCount', { count: task.members.length }) }}
                  </button>
                </td>
                <td class="px-4 py-3">{{ providerLabel(task.provider) }}</td>
                <td class="px-4 py-3">
                  <span>{{ task.schedule_time }}</span>
                  <span class="ml-1 text-xs text-gray-500">{{ providerTimezone(task.provider) }}</span>
                  <div class="mt-1 text-xs text-gray-500">{{ t(task.enabled ? 'admin.accountCheckin.enabled' : 'admin.accountCheckin.disabled') }}</div>
                </td>
                <td class="px-4 py-3">
                  <span :class="statusClass(groupStatus(task))">{{ statusLabel(groupStatus(task)) }}</span>
                  <div class="mt-1 flex items-center gap-2">
                    <div class="h-1.5 w-16 shrink-0 overflow-hidden rounded-full bg-gray-200 dark:bg-dark-700" role="progressbar" :aria-label="t('admin.accountCheckin.status')" :aria-valuenow="completedCount(task)" :aria-valuemin="0" :aria-valuemax="task.members.length || 1">
                      <div class="h-full rounded-full bg-emerald-500 transition-all" :style="{ width: task.members.length ? (100 * completedCount(task) / task.members.length) + '%' : '0%' }" />
                    </div>
                    <span class="text-xs tabular-nums text-gray-500 dark:text-dark-400">{{ completedCount(task) }}/{{ task.members.length }}</span>
                  </div>
                </td>
                <td class="px-4 py-3 font-medium tabular-nums text-gray-900 dark:text-white">{{ formatCredit(taskCredit(task)) }}</td>
                <td class="px-4 py-3">
                  <div class="flex gap-2">
                    <button class="btn btn-secondary btn-sm" :disabled="running.has(task.id)" :title="t('admin.accountCheckin.manualHint')" @click="run(task.id)">{{ t('admin.accountCheckin.run') }}</button>
                    <button class="btn btn-secondary btn-sm" :disabled="loading" @click="openTask(task.id)">{{ t('admin.accountCheckin.edit') }}</button>
                    <button class="btn btn-secondary btn-sm text-red-600" :disabled="running.has(task.id)" @click="deleting = task">{{ t('admin.accountCheckin.remove') }}</button>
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
                <th v-for="column in ['taskName', 'provider', 'day', 'recordStatus', 'credit', 'actions']" :key="column" class="px-3 py-2 font-medium">{{ t('admin.accountCheckin.' + column) }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
              <tr v-for="record in history" :key="historyKey(record)" class="align-middle hover:bg-gray-50/60 dark:hover:bg-dark-800/40">
                <td class="px-3 py-3">
                  <div class="max-w-56 truncate font-medium text-gray-900 dark:text-white" :title="historyName(record)">{{ historyName(record) }}</div>
                  <span class="mt-1 block text-xs text-gray-500">{{ t('admin.accountCheckin.memberCount', { count: record.members.length }) }}</span>
                </td>
                <td class="px-3 py-3">{{ providerLabel(record.provider) }}</td>
                <td class="px-3 py-3 tabular-nums">{{ record.day }}</td>
                <td class="px-3 py-3">
                  <span :class="statusClass(groupStatus(record))">{{ statusLabel(groupStatus(record)) }}</span>
                  <div class="mt-1 text-xs text-gray-500">{{ t('admin.accountCheckin.progress', { done: completedCount(record), total: record.members.length }) }}</div>
                </td>
                <td class="px-3 py-3 font-medium tabular-nums">{{ formatCredit(taskCredit(record)) }}</td>
                <td class="px-3 py-3"><button class="btn btn-secondary btn-sm" @click="openHistoryDetails(record)">{{ t('admin.accountCheckin.viewDetails') }}</button></td>
              </tr>
              <tr v-if="history.length === 0"><td colspan="6" class="py-6 text-center text-gray-500">{{ t('admin.accountCheckin.noRecords') }}</td></tr>
            </tbody>
          </table>
        </div>
      </div>
    </div>

    <BaseDialog :show="detailTask !== null" :title="t(selectedHistoryKey !== null ? 'admin.accountCheckin.recordDetails' : 'admin.accountCheckin.taskDetails')" width="wide" @close="closeDetails">
      <div v-if="detailTask" class="space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="min-w-0">
            <h3 class="break-words text-base font-semibold text-gray-900 dark:text-white">{{ 'day' in detailTask ? historyName(detailTask) : detailTask.name }}</h3>
            <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ providerLabel(detailTask.provider) }} · {{ 'day' in detailTask ? detailTask.day : detailTask.schedule_time + ' ' + providerTimezone(detailTask.provider) }}</p>
          </div>
          <span :class="statusClass(groupStatus(detailTask))">{{ statusLabel(groupStatus(detailTask)) }}</span>
        </div>
        <div class="grid grid-cols-2 gap-2 sm:grid-cols-4">
          <div v-for="stat in memberStats(detailTask)" :key="stat.label" class="rounded-lg border border-gray-200 px-3 py-2.5 dark:border-dark-700">
            <div class="text-xs text-gray-500 dark:text-dark-400">{{ stat.label }}</div>
            <div class="mt-1 text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ stat.value }}</div>
          </div>
        </div>
        <div class="max-h-[52vh] overflow-auto rounded-lg border border-gray-200 dark:border-dark-700">
          <table class="w-full text-left text-sm">
            <thead class="sticky top-0 bg-gray-50 text-xs text-gray-500 dark:bg-dark-800 dark:text-dark-400">
              <tr>
                <th class="px-3 py-2.5 font-medium">{{ t('admin.accountCheckin.account') }}</th>
                <th class="px-3 py-2.5 font-medium">{{ t('admin.accountCheckin.status') }}</th>
                <th class="px-3 py-2.5 text-right font-medium">{{ t('admin.accountCheckin.credit') }}</th>
                <th v-if="selectedHistoryKey !== null" class="px-3 py-2.5 text-right font-medium">{{ t('admin.accountCheckin.attempts') }}</th>
                <th class="px-3 py-2.5 font-medium">{{ t('admin.accountCheckin.detail') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
              <tr v-for="member in sortedMembers(detailTask)" :key="member.account_id" class="hover:bg-gray-50/60 dark:hover:bg-dark-800/40">
                <td class="max-w-40 break-words px-3 py-2.5 font-medium text-gray-900 dark:text-white">{{ member.name }}</td>
                <td class="whitespace-nowrap px-3 py-2.5"><span :class="statusClass(member.status)">{{ statusLabel(member.status) }}</span></td>
                <td class="whitespace-nowrap px-3 py-2.5 text-right tabular-nums">{{ member.credit > 0 ? '+' + formatCredit(member.credit) : '—' }}</td>
                <td v-if="selectedHistoryKey !== null" class="px-3 py-2.5 text-right tabular-nums">{{ member.attempts ?? 0 }}</td>
                <td class="min-w-28 max-w-72 break-words px-3 py-2.5 text-xs text-gray-500 dark:text-dark-400">{{ member.detail || '—' }}</td>
              </tr>
              <tr v-if="detailTask.members.length === 0"><td :colspan="selectedHistoryKey !== null ? 5 : 4" class="py-6 text-center text-gray-500">{{ t('admin.accountCheckin.noAccounts') }}</td></tr>
            </tbody>
          </table>
        </div>
      </div>
      <template #footer>
        <button class="btn btn-secondary" @click="closeDetails">{{ t('admin.accountCheckin.close') }}</button>
      </template>
    </BaseDialog>

    <BaseDialog :show="showTask" :title="t(editing ? 'admin.accountCheckin.edit' : 'admin.accountCheckin.add')" width="normal" @close="showTask = false">
      <form class="space-y-4" @submit.prevent="saveTask">
        <label class="block space-y-1">
          <span class="text-sm font-medium">{{ t('admin.accountCheckin.provider') }}</span>
          <select v-model="form.provider" class="input w-full" :disabled="editing" required @change="form.account_ids = []; accountSearch = ''">
            <option v-for="p in page.providers" :key="p.id" :value="p.id">{{ p.label }}</option>
          </select>
        </label>
        <label class="block space-y-1">
          <span class="text-sm font-medium">{{ t('admin.accountCheckin.taskName') }}</span>
          <input v-model.trim="form.name" class="input w-full" maxlength="100" :placeholder="providerLabel(form.provider)" />
        </label>
        <div class="space-y-2">
          <div class="flex items-center justify-between gap-2">
            <span class="text-sm font-medium">{{ t('admin.accountCheckin.chooseAccount') }}</span>
            <span class="text-xs text-gray-500">{{ t('admin.accountCheckin.selectedCount', { count: form.account_ids.length - retainedMembers.length }) }}</span>
          </div>
          <input v-model="accountSearch" type="search" class="input w-full" :placeholder="t('admin.accountCheckin.searchAccounts')" />
          <div class="rounded-lg border border-gray-200 dark:border-dark-700">
            <label class="flex items-center gap-2 border-b border-gray-200 px-3 py-2 text-sm dark:border-dark-700">
              <input type="checkbox" class="rounded" :checked="allVisibleSelected" :indeterminate="someVisibleSelected && !allVisibleSelected" :disabled="filteredAccounts.length === 0" @change="toggleVisible" />
              {{ t('admin.accountCheckin.selectAll') }}
            </label>
            <div class="max-h-56 overflow-auto p-1">
              <label v-for="account in filteredAccounts" :key="account.id" class="flex cursor-pointer items-center gap-2 rounded px-2 py-2 text-sm hover:bg-gray-50 dark:hover:bg-dark-800">
                <input v-model="form.account_ids" type="checkbox" class="rounded" :value="account.id" />
                <span class="flex-1 truncate" :title="account.name">{{ account.name }}</span>
                <span class="text-xs text-gray-400">#{{ account.id }}</span>
              </label>
              <div v-if="filteredAccounts.length === 0" class="py-6 text-center text-xs text-gray-500">{{ t('admin.accountCheckin.noAccounts') }}</div>
            </div>
          </div>
          <p class="text-xs text-gray-500">{{ t('admin.accountCheckin.membersHint') }}</p>
        </div>
        <div v-if="retainedMembers.length" class="space-y-1 text-sm">
          <p class="text-gray-500">{{ t('admin.accountCheckin.retainedMembers') }}</p>
          <div v-for="member in retainedMembers" :key="member.account_id" class="flex items-center justify-between">
            <span>{{ member.name }} · #{{ member.account_id }}</span>
            <button type="button" class="btn btn-secondary btn-sm" @click="form.account_ids = form.account_ids.filter(id => id !== member.account_id)">{{ t('admin.accountCheckin.remove') }}</button>
          </div>
        </div>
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
          <button type="submit" class="btn btn-primary" :disabled="saving || form.account_ids.length === 0">{{ t('admin.accountCheckin.save') }}</button>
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
              <p class="mt-1 max-w-lg text-xs text-gray-500">{{ t('admin.accountCheckin.telegramHint') }}</p>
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
            <p class="text-xs text-gray-500">{{ t('admin.accountCheckin.summaryHint') }}</p>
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
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores/app'
import { accountCheckinAPI, type CheckinPage, type CheckinTask, type CheckinTaskView, type CheckinTaskRecord, type CheckinTaskMember, type NotificationDelivery, type NotificationSettingsUpdate } from '@/api/admin/accountCheckin'

const { t, te } = useI18n()
const app = useAppStore()
const page = ref<CheckinPage>({ providers: [], accounts: [], tasks: [] })
const history = ref<CheckinTaskRecord[]>([])
const loading = ref(false)
const saving = ref(false)
const running = reactive(new Set<number>())
const showTask = ref(false)
const editing = ref(false)
const accountSearch = ref('')
const deleting = ref<CheckinTaskView | null>(null)
const detailTaskId = ref<number | null>(null)
const selectedHistoryKey = ref<string | null>(null)
const historyKey = (record: CheckinTaskRecord) => [record.provider, record.task_id, record.day].join(':')
const historyName = (record: CheckinTaskRecord) => record.name || t('admin.accountCheckin.legacyRecords')
const detailTask = computed(() => selectedHistoryKey.value !== null
  ? history.value.find(record => historyKey(record) === selectedHistoryKey.value) ?? null
  : page.value.tasks.find(task => task.id === detailTaskId.value) ?? null)
function openTaskDetails(id: number) {
  selectedHistoryKey.value = null
  detailTaskId.value = id
}
function openHistoryDetails(record: CheckinTaskRecord) {
  detailTaskId.value = null
  selectedHistoryKey.value = historyKey(record)
}
function closeDetails() {
  selectedHistoryKey.value = null
  detailTaskId.value = null
}
const form = reactive<CheckinTask>({ id: 0, name: '', account_ids: [], provider: '', enabled: false, schedule_time: '08:00' })
const columns = ['taskName', 'provider', 'schedule', 'status', 'credit', 'actions']
const stats = computed(() => [
  { label: t('admin.accountCheckin.taskCount'), value: page.value.tasks.length },
  { label: t('admin.accountCheckin.todaySuccess'), value: page.value.tasks.reduce((n, task) => n + completedCount(task), 0) },
  { label: t('admin.accountCheckin.todayCredit'), value: page.value.tasks.reduce((n, task) => n + taskCredit(task), 0).toLocaleString(undefined, { maximumFractionDigits: 2 }) },
])
const accountOptions = computed(() => {
  const taken = new Set(page.value.tasks.filter(task => task.id !== form.id).flatMap(task => task.account_ids))
  return page.value.accounts.filter(a => a.provider === form.provider && !taken.has(a.id))
})
// Preserve unavailable members without treating them as candidates for bulk selection.
const retainedMembers = computed(() => {
  const available = new Set(accountOptions.value.map(a => a.id))
  return page.value.tasks.find(task => task.id === form.id)?.members.filter(
    member => !available.has(member.account_id) && form.account_ids.includes(member.account_id)
  ) ?? []
})
const filteredAccounts = computed(() => {
  const query = accountSearch.value.trim().toLowerCase()
  return accountOptions.value.filter(a => a.name.toLowerCase().includes(query) || String(a.id).includes(query))
})
const allVisibleSelected = computed(() => filteredAccounts.value.length > 0 && filteredAccounts.value.every(a => form.account_ids.includes(a.id)))
const someVisibleSelected = computed(() => filteredAccounts.value.some(a => form.account_ids.includes(a.id)))
function toggleVisible() {
  const visible = new Set(filteredAccounts.value.map(a => a.id))
  form.account_ids = allVisibleSelected.value
    ? form.account_ids.filter(id => !visible.has(id))
    : [...new Set([...form.account_ids, ...visible])]
}
function completedCount(task: { members: CheckinTaskMember[] }) {
  return task.members.filter(m => completedStatuses.includes(m.status)).length
}
function taskCredit(task: { members: CheckinTaskMember[] }) {
  return task.members.reduce((n, member) => n + (member.credit || 0), 0)
}
const completedStatuses = ['success', 'already']
const failureStatuses = ['failed', 'auth_required', 'not_eligible', 'event_ended', 'skipped']
const formatCredit = (credit: number) => credit.toLocaleString(undefined, { maximumFractionDigits: 2 })
function memberStats(task: { members: CheckinTaskMember[] }) {
  const done = completedCount(task)
  const failed = task.members.filter(m => failureStatuses.includes(m.status)).length
  return [
    { label: t('admin.accountCheckin.memberTotal'), value: task.members.length },
    { label: t('admin.accountCheckin.checkedCount'), value: done },
    { label: t('admin.accountCheckin.failedCount'), value: failed },
    { label: t('admin.accountCheckin.credit'), value: formatCredit(taskCredit(task)) },
  ]
}
function sortedMembers(task: { members: CheckinTaskMember[] }) {
  const priority = (status: string) => failureStatuses.includes(status) ? 0 : completedStatuses.includes(status) ? 2 : 1
  return [...task.members].sort((a, b) => priority(a.status) - priority(b.status) || a.account_id - b.account_id)
}
function groupStatus(task: { members: CheckinTaskMember[] }) {
  if (task.members.some(m => ['queued', 'running'].includes(m.status))) return 'running'
  if (task.members.length && completedCount(task) === task.members.length) return 'success'
  if (task.members.some(m => m.status === 'retry')) return 'retry'
  if (completedCount(task) > 0) return 'partial'
  if (task.members.some(m => failureStatuses.includes(m.status))) return 'failed'
  return 'pending'
}
const providerLabel = (id: string) => page.value.providers.find(p => p.id === id)?.label || id
const providerTimezone = (id: string) => page.value.providers.find(p => p.id === id)?.timezone || ''
function statusLabel(status: string) {
  const key = 'admin.accountCheckin.states.' + status
  return te(key) ? t(key) : status
}
function statusClass(status: string) {
  if (['success', 'already', 'sent'].includes(status)) return 'badge badge-success'
  if (['retry', 'running', 'sending', 'pending', 'queued', 'partial'].includes(status)) return 'badge badge-warning'
  if (status === 'skipped') return 'badge badge-gray'
  if (failureStatuses.includes(status)) return 'badge badge-danger'
  return 'badge badge-gray'
}
function fail(error: unknown) {
  const message = error && typeof error === 'object' && 'message' in error ? String(error.message) : t('admin.accountCheckin.error')
  app.showError(message)
}
async function load() {
  if (loading.value) return
  loading.value = true
  try {
    const [result, records] = await Promise.all([accountCheckinAPI.list(), accountCheckinAPI.history()])
    page.value = result
    history.value = records
  } catch (error) { fail(error) } finally { loading.value = false }
}
async function openTask(id?: number) {
  if (loading.value) return
  loading.value = true
  try {
    const fresh = await accountCheckinAPI.list()
    page.value = fresh
    const task = id === undefined ? undefined : fresh.tasks.find(row => row.id === id)
    if ((id !== undefined && !task) || !fresh.providers.length) return
    editing.value = !!task
    accountSearch.value = ''
    Object.assign(form, task
      ? { id: task.id, name: task.name, account_ids: [...task.account_ids], provider: task.provider, enabled: task.enabled, schedule_time: task.schedule_time }
      : { id: 0, name: '', account_ids: [], provider: fresh.providers[0].id, enabled: false, schedule_time: '08:00' })
    showTask.value = true
  } catch (error) { fail(error) } finally { loading.value = false }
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
    await accountCheckinAPI.remove(deleting.value.id)
    deleting.value = null
    await load()
  } catch (error) { fail(error) } finally { saving.value = false }
}
async function run(id: number) {
  if (running.has(id)) return
  running.add(id)
  try {
    const outcome = await accountCheckinAPI.run(id)
    await load()
    if (outcome.queued > 0) {
      app.showSuccess(t('admin.accountCheckin.runQueued', { count: outcome.queued }))
    } else {
      app.showInfo(outcome.reason || t('admin.accountCheckin.noRunnableAccounts'))
      openTaskDetails(id)
    }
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
let refreshTimer: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  void load()
  refreshTimer = setInterval(() => {
    if (!showTask.value && !showNotifications.value && !saving.value && page.value.tasks.length > 0) void load()
  }, 15000)
})
onUnmounted(() => {
  if (refreshTimer !== undefined) clearInterval(refreshTimer)
})
</script>
