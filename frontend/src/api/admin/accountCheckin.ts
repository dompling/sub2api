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
  account_id: number
  provider: string
  enabled: boolean
  schedule_time: string
}

export interface CheckinOutcome {
  status: string
  credit: number
  detail: string
}

export interface CheckinTaskView extends CheckinTask, CheckinOutcome {
  name: string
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
  async run(id: number): Promise<CheckinOutcome> {
    return (await apiClient.post<CheckinOutcome>(`${tasks}/${id}/run`, undefined, { timeout: 60000 })).data
  },
  async history(): Promise<CheckinRecord[]> {
    return (await apiClient.get<CheckinRecord[]>(`${tasks}/history`)).data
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
