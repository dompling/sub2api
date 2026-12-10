import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { CheckinPage } from '@/api/admin/accountCheckin'

const api = vi.hoisted(() => ({
  list: vi.fn(),
  history: vi.fn(),
  save: vi.fn(),
  run: vi.fn(),
  remove: vi.fn()
}))

const showInfo = vi.hoisted(() => vi.fn())

vi.mock('@/api/admin/accountCheckin', () => ({ accountCheckinAPI: api }))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo })
}))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({
    t: (key: string, values?: { count?: number }) => key === 'admin.accountCheckin.selectedCount' ? key + ':' + values?.count : key,
    te: () => true
  })
}))

import AccountCheckinView from '../AccountCheckinView.vue'

const DialogStub = defineComponent({
  props: { show: Boolean },
  setup(props, { slots }) {
    return () => props.show ? h('section', [slots.default?.(), slots.footer?.()]) : null
  }
})

const page: CheckinPage = {
  providers: [{ id: 'workbuddy', label: 'WorkBuddy', timezone: 'Asia/Shanghai' }],
  accounts: [
    { id: 7, name: 'First', provider: 'workbuddy' },
    { id: 8, name: 'Second', provider: 'workbuddy' },
    { id: 9, name: 'Occupied', provider: 'workbuddy' }
  ],
  tasks: [{
    id: 42, name: 'Existing', provider: 'workbuddy', enabled: true, schedule_time: '09:00',
    account_ids: [9], members: [{ account_id: 9, name: 'Occupied', status: 'pending', credit: 0, detail: '', can_run: true }]
  }]
}

let wrapper: VueWrapper
async function mountPage() {
  wrapper = mount(AccountCheckinView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, BaseDialog: DialogStub, Icon: true } } })
  await flushPromises()
}

function button(key: string) {
  const result = wrapper.findAll('button').find(b => b.text() === 'admin.accountCheckin.' + key)
  if (!result) throw new Error('Missing button ' + key)
  return result
}

describe('AccountCheckinView group tasks', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    api.list.mockResolvedValue(page)
    api.history.mockResolvedValue([])
    api.save.mockResolvedValue({})
    api.run.mockResolvedValue({ queued: 1 })
  })
  afterEach(() => wrapper?.unmount())

  it('keeps task rows compact and shows account outcomes in a separate details dialog', async () => {
    api.list.mockResolvedValue({
      ...page,
      tasks: [{
        ...page.tasks[0],
        account_ids: [9, 8],
        members: [
          { account_id: 9, name: 'Account succeeded', status: 'success', credit: 100, detail: '' },
          { account_id: 8, name: 'Account failed', status: 'auth_required', credit: 0, detail: 'OAuth authorization expired' },
        ],
      }],
    })
    await mountPage()
    const taskTable = wrapper.findAll('table')[0]
    expect(taskTable.findAll('tbody tr')).toHaveLength(1)
    expect(taskTable.text()).not.toContain('Account succeeded')
    expect(taskTable.text()).not.toContain('Account failed')
    await button('memberCount').trigger('click')
    expect(taskTable.findAll('tbody tr')).toHaveLength(1)
    expect(taskTable.text()).not.toContain('Account failed')
    const rows = wrapper.findAll('section table tbody tr')
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('Account failed')
    expect(rows[0].text()).toContain('OAuth authorization expired')
    expect(rows[1].text()).toContain('Account succeeded')
    await button('close').trigger('click')
    expect(wrapper.findAll('section table')).toHaveLength(0)
  })

  it('groups historical account results in one row with an independent details dialog', async () => {
    api.history.mockResolvedValue([{
      task_id: 17, name: 'Previous task', provider: 'workbuddy', day: '2026-11-29',
      updated_at: '2026-11-29T00:15:00Z',
      members: [
        { account_id: 7, name: 'Historical success', provider: 'workbuddy', day: '2026-11-29', status: 'success', credit: 100, detail: 'Checked in', attempts: 1 },
        { account_id: 8, name: 'Historical failure', provider: 'workbuddy', day: '2026-11-29', status: 'failed', credit: 0, detail: 'Temporary failure', attempts: 3 },
      ],
    }])
    await mountPage()
    const historyTable = wrapper.findAll('table')[1]
    expect(historyTable.findAll('tbody tr')).toHaveLength(1)
    expect(historyTable.text()).toContain('Previous task')
    expect(historyTable.text()).not.toContain('Historical success')
    expect(historyTable.text()).toContain('100')
    await button('viewDetails').trigger('click')
    const rows = wrapper.findAll('section table tbody tr')
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('Historical failure')
    expect(rows[0].text()).toContain('3')
    expect(rows[1].text()).toContain('Historical success')
    await button('close').trigger('click')
    expect(wrapper.findAll('section table')).toHaveLength(0)
  })

  it('allows manual check-in when a failed account is eligible for a retry', async () => {
    api.list.mockResolvedValue({
      ...page,
      tasks: [{
        ...page.tasks[0],
        account_ids: [7, 8],
        members: [
          { account_id: 7, name: 'Succeeded', status: 'success', credit: 100, detail: '', can_run: false },
          { account_id: 8, name: 'Failed', status: 'failed', credit: 0, detail: '', can_run: true },
        ],
      }],
    })
    await mountPage()
    expect((button('run').element as HTMLButtonElement).disabled).toBe(false)
    await button('run').trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledWith(42)
  })

  it('shows member outcomes when a repeated request queues nothing', async () => {
    api.run.mockResolvedValue({ queued: 0, reason: 'Daily retry already used' })
    api.list.mockResolvedValue({
      ...page,
      tasks: [{
        ...page.tasks[0],
        members: [
          { account_id: 7, name: 'Succeeded', status: 'success', credit: 100, detail: '', can_run: false },
          { account_id: 8, name: 'Rate-limited', status: 'failed', credit: 0, detail: 'Provider rate limit', can_run: false },
        ],
      }],
    })
    await mountPage()
    await button('run').trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledWith(42)
    expect(showInfo).toHaveBeenCalledWith('Daily retry already used')
    expect(wrapper.get('section table').text()).toContain('Provider rate limit')
  })

  it.each(['add', 'edit'])('refreshes candidates before showing the %s picker', async action => {
    await mountPage()
    let finish!: (result: CheckinPage) => void
    api.list.mockImplementationOnce(() => new Promise<CheckinPage>(resolve => { finish = resolve }))

    await button(action).trigger('click')
    // Account 8 was enabled when the page loaded, then disabled in another tab.
    expect(wrapper.find('form input[value="8"]').exists()).toBe(false)
    finish({ ...page, accounts: page.accounts.filter(a => a.id !== 8) })
    await flushPromises()
    expect(wrapper.get('form').text()).not.toContain('Second')
    await wrapper.get('input[type="search"]').setValue('Second')
    const selectAll = wrapper.get('form input[type="checkbox"]')
    expect((selectAll.element as HTMLInputElement).disabled).toBe(true)
    await wrapper.get('input[type="search"]').setValue('')
    await selectAll.setValue(true)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    const ids: number[] = api.save.mock.calls[0][0].account_ids
    expect([...ids].sort()).toEqual(action === 'edit' ? [7, 9] : [7])
  })

  it('does not offer stale accounts when the candidate refresh fails', async () => {
    await mountPage()
    api.list.mockRejectedValueOnce(new Error('unavailable'))
    await button('add').trigger('click')
    await flushPromises()
    expect(wrapper.find('form').exists()).toBe(false)
    expect(api.save).not.toHaveBeenCalled()
  })

  it('selects multiple available accounts and saves one task', async () => {
    await mountPage()
    await button('add').trigger('click')
    expect(wrapper.find('form').text()).not.toContain('Occupied')
    await wrapper.get('input[value="7"]').setValue(true)
    await wrapper.get('input[value="8"]').setValue(true)
    await wrapper.get('input[maxlength="100"]').setValue('Daily')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.save).toHaveBeenCalledTimes(1)
    expect(api.save).toHaveBeenCalledWith(expect.objectContaining({
      id: 0, name: 'Daily', provider: 'workbuddy', account_ids: [7, 8]
    }))
  })

  it('selects only visible search results and preserves selection across searches', async () => {
    await mountPage()
    await button('add').trigger('click')
    await wrapper.get('input[type="search"]').setValue('First')
    await wrapper.findAll('form input[type="checkbox"]')[0].setValue(true)
    await wrapper.get('input[type="search"]').setValue('Second')
    await wrapper.findAll('form input[type="checkbox"]')[0].setValue(true)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.save).toHaveBeenCalledWith(expect.objectContaining({ account_ids: [7, 8] }))
  })

  it('retains a member absent from the selectable accounts when editing', async () => {
    api.list.mockResolvedValue({
      ...page,
      accounts: page.accounts.filter(account => account.id !== 9),
      tasks: [{ ...page.tasks[0], enabled: false }],
    })
    await mountPage()
    await button('edit').trigger('click')
    expect(wrapper.find('input[value="9"]').exists()).toBe(false)
    expect(wrapper.get('form').text()).toContain('#9')
    expect(wrapper.get('form').text()).toContain('admin.accountCheckin.selectedCount:0')
    await wrapper.get('input[value="7"]').setValue(true)
    expect(wrapper.get('form').text()).toContain('admin.accountCheckin.selectedCount:1')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.save).toHaveBeenCalledWith(expect.objectContaining({ id: 42, account_ids: [9, 7] }))
    await button('run').trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledWith(42)
  })
})
