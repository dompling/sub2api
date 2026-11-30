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

vi.mock('@/api/admin/accountCheckin', () => ({ accountCheckinAPI: api }))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() })
}))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({
    t: (key: string) => key,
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
    account_ids: [9], members: [{ account_id: 9, name: 'Occupied', status: 'pending', credit: 0, detail: '' }]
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

  it('edits a group and runs by task ID, not account ID', async () => {
    await mountPage()
    await button('edit').trigger('click')
    expect((wrapper.get('input[value="9"]').element as HTMLInputElement).checked).toBe(true)
    await wrapper.get('input[value="7"]').setValue(true)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.save).toHaveBeenCalledWith(expect.objectContaining({ id: 42, account_ids: [9, 7] }))
    await button('run').trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledWith(42)
  })
})
