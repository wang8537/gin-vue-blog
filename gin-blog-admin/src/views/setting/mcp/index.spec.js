import { mount } from '@vue/test-utils'
import { NDataTable } from 'naive-ui'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import api from '@/api'

import McpPage from './index.vue'

vi.mock('@/api', () => ({
  default: {
    getMcpTools: vi.fn(),
    updateMcpTool: vi.fn(),
    getMcpClientConfig: vi.fn(),
    updateMcpService: vi.fn(),
  },
}))

const clipboard = vi.hoisted(() => ({ copy: vi.fn() }))
vi.mock('@vueuse/core', async importOriginal => ({
  ...await importOriginal(),
  useClipboard: () => ({ copy: clipboard.copy }),
}))

function tool(name, overrides = {}) {
  return {
    name,
    title: name,
    description: `说明 ${name}`,
    group: 'read',
    enabled: true,
    readOnly: true,
    destructive: false,
    idempotent: false,
    ...overrides,
  }
}

const status = { name: 'gin-vue-blog-mcp', version: '1.0.0', mode: 'readwrite', readOnly: false, total: 2, enabled: 1, disabled: 1, serviceEnabled: true }
const clientConfig = {
  serverName: 'blog-mcp',
  url: 'http://127.0.0.1:18960/mcp',
  authMode: 'oauth',
  json: JSON.stringify({ mcpServers: { 'blog-mcp': { url: 'http://127.0.0.1:18960/mcp' } } }, null, 2),
}

function mountPage() {
  return mount(McpPage, {
    global: { stubs: { CommonPage: { template: '<div><slot name="action" /><slot /></div>' } } },
  })
}

function rows(wrapper) {
  return wrapper.findComponent(NDataTable).props('data')
}

describe('mcp 工具管理', () => {
  beforeEach(() => {
    api.getMcpTools.mockReset().mockResolvedValue({
      code: 0,
      data: {
        tools: [
          tool('blog_options'),
          tool('blog_article_update', { title: '编辑文章', group: 'write', enabled: false, readOnly: false, destructive: true, idempotent: true }),
        ],
        status,
      },
    })
    api.updateMcpTool.mockReset().mockResolvedValue({
      code: 0,
      data: { tool: tool('blog_article_update', { title: '编辑文章', group: 'write', enabled: true, readOnly: false, destructive: true, idempotent: true }), status: { ...status, enabled: 2, disabled: 0 } },
    })
    api.getMcpClientConfig.mockReset().mockResolvedValue({ code: 0, data: clientConfig })
    api.updateMcpService.mockReset().mockImplementation(async enabled => ({
      code: 0,
      data: { status: { ...status, serviceEnabled: enabled } },
    }))
    clipboard.copy.mockReset().mockResolvedValue(undefined)
    window.$message = { success: vi.fn(), error: vi.fn() }
    window.$dialog = { warning: vi.fn() }
  })

  it('加载后显示工具列表和服务状态', async () => {
    const wrapper = mountPage()
    await vi.waitFor(() => expect(wrapper.findComponent(NDataTable).props('loading')).toBe(false))

    expect(rows(wrapper).map(t => t.name)).toEqual(['blog_options', 'blog_article_update'])
    expect(wrapper.text()).toContain('gin-vue-blog-mcp 1.0.0')
    expect(wrapper.text()).toContain('1 / 1')
    expect(wrapper.text()).toContain('可写')
    expect(wrapper.text()).toContain('可破坏')
    // 页面分成接入配置 / 工具管理两块, 服务状态和客户端配置放在同一个标签页
    expect(wrapper.text()).toContain('接入配置')
    expect(wrapper.text()).toContain('工具管理')
    expect(wrapper.text()).not.toContain('概览')
  })

  it('加载失败时显示错误条, 不显示成没有工具', async () => {
    api.getMcpTools.mockRejectedValue({ message: '无法连接 MCP 工具管理服务' })
    const wrapper = mountPage()
    await vi.waitFor(() => expect(wrapper.text()).toContain('工具列表没加载出来'))

    expect(wrapper.text()).toContain('无法连接 MCP 工具管理服务')
    expect(wrapper.findComponent(NDataTable).exists()).toBe(false)

    api.getMcpTools.mockResolvedValue({ code: 0, data: { tools: [tool('blog_options')], status } })
    await wrapper.findAll('button').find(b => b.text().includes('重新加载')).trigger('click')
    await vi.waitFor(() => expect(wrapper.findComponent(NDataTable).exists()).toBe(true))
    expect(rows(wrapper)).toHaveLength(1)
  })

  it('工具开关不弹确认, 直接调用接口并更新状态', async () => {
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    await wrapper.vm.toggleTool(rows(wrapper)[1], true)

    // 工具启停是低风险操作, 不再弹二次确认
    expect(window.$dialog.warning).not.toHaveBeenCalled()
    expect(api.updateMcpTool).toHaveBeenCalledWith('blog_article_update', true)
    expect(rows(wrapper)[1].enabled).toBe(true)
    expect(wrapper.vm.status.enabled).toBe(2)
    expect(window.$message.success).toHaveBeenCalled()
  })

  it('接口失败时开关回到原状态', async () => {
    api.updateMcpTool.mockRejectedValue({ message: '保存失败' })
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    await wrapper.vm.toggleTool(rows(wrapper)[1], true)

    expect(rows(wrapper)[1].enabled).toBe(false)
    expect(window.$message.success).not.toHaveBeenCalled()
  })

  it('正在切换中的工具不重复发请求', async () => {
    let resolveUpdate
    api.updateMcpTool.mockImplementation(() => new Promise((resolve) => {
      resolveUpdate = resolve
    }))
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    const target = rows(wrapper)[1]
    const pending = wrapper.vm.toggleTool(target, true)
    await wrapper.vm.toggleTool(target, true)

    expect(api.updateMcpTool).toHaveBeenCalledTimes(1)
    resolveUpdate({ code: 0, data: { tool: { ...target, enabled: true }, status } })
    await pending
    expect(rows(wrapper)[1].enabled).toBe(true)
  })

  it('可以按关键字 / 类型 / 状态筛选', async () => {
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    wrapper.vm.keyword = '编辑'
    await wrapper.vm.$nextTick()
    expect(rows(wrapper).map(t => t.name)).toEqual(['blog_article_update'])

    wrapper.vm.keyword = ''
    wrapper.vm.groupFilter = 'read'
    wrapper.vm.enabledFilter = 'disabled'
    await wrapper.vm.$nextTick()
    expect(rows(wrapper)).toEqual([])
    expect(wrapper.vm.visibleTools).toHaveLength(0)

    wrapper.vm.groupFilter = 'all'
    wrapper.vm.enabledFilter = 'disabled'
    await wrapper.vm.$nextTick()
    expect(rows(wrapper).map(t => t.name)).toEqual(['blog_article_update'])
  })

  it('显示服务运行状态和客户端配置, 可一键复制', async () => {
    const wrapper = mountPage()
    await vi.waitFor(() => expect(wrapper.text()).toContain('mcpServers'))

    expect(wrapper.text()).toContain('运行中')
    expect(wrapper.text()).toContain('OAuth 授权')
    expect(wrapper.text()).toContain(clientConfig.url)
    expect(wrapper.text()).toContain('不包含任何密钥')

    await wrapper.findAll('button').find(b => b.text().includes('复制配置')).trigger('click')
    await vi.waitFor(() => expect(clipboard.copy).toHaveBeenCalledWith(clientConfig.json))
    expect(window.$message.success).toHaveBeenCalledWith('客户端配置已复制')
  })

  it('复制失败时给出错误提示', async () => {
    clipboard.copy.mockRejectedValue(new Error('denied'))
    const wrapper = mountPage()
    await vi.waitFor(() => expect(wrapper.text()).toContain('mcpServers'))

    await wrapper.findAll('button').find(b => b.text().includes('复制配置')).trigger('click')
    await vi.waitFor(() => expect(window.$message.error).toHaveBeenCalledWith('复制失败，请手动选择配置文本复制'))
    expect(window.$message.success).not.toHaveBeenCalled()
  })

  it('停用服务前弹确认, 确认后调用接口并持久化状态', async () => {
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    await wrapper.vm.handleServiceToggle(false)
    expect(window.$dialog.warning).toHaveBeenCalledTimes(1)
    expect(api.updateMcpService).not.toHaveBeenCalled()

    const options = window.$dialog.warning.mock.calls[0][0]
    expect(options.content).toContain('503')
    await options.onPositiveClick()

    expect(api.updateMcpService).toHaveBeenCalledWith(false)
    expect(wrapper.vm.serviceEnabled).toBe(false)
    expect(wrapper.text()).toContain('已停用')
    expect(window.$message.success).toHaveBeenCalledWith('已停用 MAC服务')
    // 停用服务不影响工具列表本身
    expect(rows(wrapper)).toHaveLength(2)

    await wrapper.vm.handleServiceToggle(true)
    const enableOptions = window.$dialog.warning.mock.calls[1][0]
    await enableOptions.onPositiveClick()
    expect(api.updateMcpService).toHaveBeenLastCalledWith(true)
    expect(wrapper.vm.serviceEnabled).toBe(true)
    expect(window.$message.success).toHaveBeenCalledWith('已启用 MAC服务')
  })

  it('服务开关接口失败时保持原状态', async () => {
    api.updateMcpService.mockRejectedValue({ message: '保存失败' })
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    await wrapper.vm.handleServiceToggle(false)
    await window.$dialog.warning.mock.calls[0][0].onPositiveClick()

    expect(wrapper.vm.serviceEnabled).toBe(true)
    expect(wrapper.text()).toContain('运行中')
    expect(window.$message.success).not.toHaveBeenCalled()
  })

  it('服务切换请求进行中不重复发请求', async () => {
    let resolveUpdate
    api.updateMcpService.mockImplementation(() => new Promise((resolve) => {
      resolveUpdate = resolve
    }))
    const wrapper = mountPage()
    await vi.waitFor(() => expect(rows(wrapper)).toHaveLength(2))

    await wrapper.vm.handleServiceToggle(false)
    const pending = window.$dialog.warning.mock.calls[0][0].onPositiveClick()
    await wrapper.vm.handleServiceToggle(true)

    expect(window.$dialog.warning).toHaveBeenCalledTimes(1)
    expect(api.updateMcpService).toHaveBeenCalledTimes(1)
    resolveUpdate({ code: 0, data: { status: { ...status, serviceEnabled: false } } })
    await pending
    expect(wrapper.vm.serviceEnabled).toBe(false)
  })

  it('客户端配置加载失败不影响工具列表, 且可单独重试', async () => {
    api.getMcpClientConfig.mockRejectedValue({ message: '配置接口不可用' })
    const wrapper = mountPage()
    await vi.waitFor(() => expect(wrapper.text()).toContain('客户端配置没加载出来'))

    expect(wrapper.text()).toContain('配置接口不可用')
    expect(rows(wrapper)).toHaveLength(2)
    expect(wrapper.text()).not.toContain('工具列表没加载出来')

    api.getMcpClientConfig.mockResolvedValue({ code: 0, data: clientConfig })
    await wrapper.findAll('button').find(b => b.text().includes('重新加载')).trigger('click')
    await vi.waitFor(() => expect(wrapper.text()).toContain('mcpServers'))
    expect(wrapper.text()).not.toContain('客户端配置没加载出来')
  })

  it('固定 Token 模式提示配置包含令牌', async () => {
    api.getMcpClientConfig.mockResolvedValue({
      code: 0,
      data: { ...clientConfig, authMode: 'token', headers: { Authorization: 'Bearer secret' } },
    })
    const wrapper = mountPage()
    await vi.waitFor(() => expect(wrapper.text()).toContain('mcpServers'))

    expect(wrapper.text()).toContain('固定 Token')
    expect(wrapper.text()).toContain('请妥善保管')
  })
})
