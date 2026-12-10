import { apiClient } from '../client'

export interface CheckinProvider {
  id: string
  label: string
  timezone: string
}

export interface CheckinAccount {
  id: number
  name: string
  provider: string
}

export interface CheckinTask {
  id: number
  name: string
  account_ids: number[]
  provider: string
  enabled: boolean
  schedule_time: string
}

export interface CheckinOutcome {
  status: string
  credit: number
  detail: string
}

export interface CheckinTaskMember extends CheckinOutcome {
  can_run?: boolean
  attempts?: number
  account_id: number
  name: string
}

export interface CheckinTaskView extends CheckinTask {
  members: CheckinTaskMember[]
}

export interface CheckinQueued {
  queued: number
  reason?: string
}

export interface CheckinPage {
  providers: CheckinProvider[]
  accounts: CheckinAccount[]
  tasks: CheckinTaskView[]
}

export interface CheckinRecord extends CheckinOutcome {
  account_id: number
  provider: string
  name: string
  day: string
  attempts: number
  updated_at: string
}

export interface CheckinTaskRecord {
  task_id: number
  name: string
  provider: string
  day: string
  updated_at: string
  members: CheckinRecord[]
}

export interface NotificationSettings {
  telegram_enabled: boolean
  telegram_configured: boolean
  telegram_chat_id: string
  checkin_success: boolean
  checkin_failure: boolean
}

export interface NotificationSettingsUpdate extends Omit<NotificationSettings, 'telegram_configured'> {
  telegram_token: string
  clear_token: boolean
}

export interface NotificationDelivery {
  id: number
  event: string
  channel: string
  title: string
  status: string
  detail: string
  created_at: string
}

const tasks = '/admin/account-checkins'
const notifications = '/admin/notification-center'

export const accountCheckinAPI = {
  async list(): Promise<CheckinPage> {
    return (await apiClient.get<CheckinPage>(tasks)).data
  },
  async save(task: CheckinTask) {
    await apiClient.put(tasks, task)
  },
  async remove(id: number) {
    await apiClient.delete(`${tasks}/${id}`)
  },
  async run(id: number): Promise<CheckinQueued> {
    return (await apiClient.post<CheckinQueued>(`${tasks}/${id}/run`)).data
  },
  async history(): Promise<CheckinTaskRecord[]> {
    return (await apiClient.get<CheckinTaskRecord[]>(`${tasks}/history`)).data
  },
  async getNotificationSettings(): Promise<NotificationSettings> {
    return (await apiClient.get<NotificationSettings>(`${notifications}/settings`)).data
  },
  async saveNotificationSettings(settings: NotificationSettingsUpdate) {
    await apiClient.put(`${notifications}/settings`, settings)
  },
  async testNotification() {
    await apiClient.post(`${notifications}/test`)
  },
  async notificationHistory(): Promise<NotificationDelivery[]> {
    return (await apiClient.get<NotificationDelivery[]>(`${notifications}/history`)).data
  },
}
