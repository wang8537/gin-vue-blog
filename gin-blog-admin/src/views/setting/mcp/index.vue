<script setup>
import { useClipboard } from '@vueuse/core'
import { NAlert, NButton, NDataTable, NDescriptions, NDescriptionsItem, NInput, NSelect, NSwitch, NTabPane, NTabs, NTag } from 'naive-ui'
import { computed, h, onMounted, reactive, ref } from 'vue'

import api from '@/api'
import CommonPage from '@/components/common/CommonPage.vue'

// KeepAlive 的 include 按组件名匹配, 必须和种子菜单名一致, 不能改成 PascalCase
defineOptions({ name: 'MAC服务' })

const { copy } = useClipboard()

const loading = ref(true)
// 接口失败时不能显示成「没有工具」, 会让人以为服务端没注册任何工具
const loadError = ref(false)
const errorMessage = ref('')
// 正在切换的工具名: 同一条连点只发一次请求
const updating = reactive(new Set())

const tools = ref([])
const status = ref(null)
const activeTab = ref('connect')

// MCP 服务总开关: 停用后客户端无法连接或调用工具, 但管理页仍可访问并重新启用
const serviceUpdating = ref(false)
const serviceEnabled = computed(() => status.value?.serviceEnabled !== false)

// 客户端配置单独加载, 配置接口失败不应影响工具列表的展示
const clientConfig = ref(null)
const clientConfigLoading = ref(true)
const clientConfigError = ref('')
const clientAuthModeLabel = computed(() => ({
  oauth: 'OAuth 授权',
  token: '固定 Token',
  none: '无鉴权',
}[clientConfig.value?.authMode] ?? clientConfig.value?.authMode ?? '-'))

const keyword = ref('')
const groupFilter = ref('all')
const enabledFilter = ref('all')

const groupOptions = [
  { label: '全部类型', value: 'all' },
  { label: '只读（read）', value: 'read' },
  { label: '可写（write）', value: 'write' },
]
const enabledOptions = [
  { label: '全部状态', value: 'all' },
  { label: '已启用', value: 'enabled' },
  { label: '已停用', value: 'disabled' },
]

const visibleTools = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  return tools.value.filter((tool) => {
    if (groupFilter.value !== 'all' && tool.group !== groupFilter.value) {
      return false
    }
    if (enabledFilter.value === 'enabled' && !tool.enabled) {
      return false
    }
    if (enabledFilter.value === 'disabled' && tool.enabled) {
      return false
    }
    if (!kw) {
      return true
    }
    return [tool.name, tool.title, tool.description]
      .some(v => String(v ?? '').toLowerCase().includes(kw))
  })
})

onMounted(() => {
  fetchData()
  fetchClientConfig()
})

function refreshAll() {
  fetchData()
  fetchClientConfig()
}

async function fetchData() {
  loading.value = true
  try {
    const resp = await api.getMcpTools()
    loadError.value = false
    errorMessage.value = ''
    tools.value = Array.isArray(resp.data?.tools) ? resp.data.tools : []
    status.value = resp.data?.status ?? null
  }
  catch (err) {
    console.error(err)
    loadError.value = true
    errorMessage.value = err?.message || ''
    tools.value = []
    status.value = null
  }
  finally {
    loading.value = false
  }
}

async function fetchClientConfig() {
  clientConfigLoading.value = true
  try {
    const resp = await api.getMcpClientConfig()
    clientConfig.value = resp.data ?? null
    clientConfigError.value = ''
  }
  catch (err) {
    console.error(err)
    clientConfig.value = null
    clientConfigError.value = err?.message || ''
  }
  finally {
    clientConfigLoading.value = false
  }
}

async function toggleTool(tool, enabled) {
  if (!tool || updating.has(tool.name) || tool.enabled === enabled) {
    return
  }
  updating.add(tool.name)
  try {
    const resp = await api.updateMcpTool(tool.name, enabled)
    // 只更新请求对应的这一个工具, 不整表替换: 期间别的工具可能被其他人改过
    const updated = resp.data?.tool
    if (updated) {
      Object.assign(tool, updated)
    }
    else {
      tool.enabled = enabled
    }
    if (resp.data?.status) {
      status.value = resp.data.status
    }
    window.$message?.success(enabled ? `已启用 ${tool.name}` : `已停用 ${tool.name}`)
  }
  catch (err) {
    console.error(err)
    // 请求失败时开关要回到真实状态, 不能让人以为已经改成功了
    tool.enabled = !enabled
  }
  finally {
    updating.delete(tool.name)
  }
}

async function toggleService(enabled) {
  if (serviceUpdating.value || !status.value || serviceEnabled.value === enabled) {
    return
  }
  serviceUpdating.value = true
  try {
    const resp = await api.updateMcpService(enabled)
    // 只合并服务开关与最新汇总, 不整表替换工具; 期间可能有别的工具被其他人改过
    status.value = { ...status.value, ...(resp.data?.status ?? {}), serviceEnabled: resp.data?.status?.serviceEnabled ?? enabled }
    window.$message?.success(enabled ? '已启用 MAC服务' : '已停用 MAC服务')
  }
  catch (err) {
    console.error(err)
    // 请求失败时 status 未变, 开关自然回到真实状态
  }
  finally {
    serviceUpdating.value = false
  }
}

function handleServiceToggle(enabled) {
  if (serviceUpdating.value || !status.value || serviceEnabled.value === enabled) {
    return
  }
  window.$dialog?.warning({
    title: enabled ? '启用 MAC服务' : '停用 MAC服务',
    content: enabled
      ? '启用后 MCP 客户端可以重新连接并调用已启用的工具。确定启用吗？'
      : '停用后 MCP 客户端将无法连接或调用任何工具，MCP 端点会返回 503；管理页仍可重新启用。确定停用吗？',
    positiveText: enabled ? '确定启用' : '确定停用',
    negativeText: '取消',
    onPositiveClick: () => toggleService(enabled),
  })
}

async function copyClientConfig() {
  const text = clientConfig.value?.json
  if (!text) {
    return
  }
  try {
    await copy(text)
    window.$message?.success('客户端配置已复制')
  }
  catch (err) {
    console.error(err)
    window.$message?.error('复制失败，请手动选择配置文本复制')
  }
}

function flagTags(tool) {
  const flags = [{ label: tool.group === 'read' || tool.readOnly ? '只读' : '可写', type: tool.group === 'write' && !tool.readOnly ? 'warning' : 'info' }]
  if (tool.destructive && !tool.readOnly) {
    flags.push({ label: '可破坏', type: 'error' })
  }
  if (tool.idempotent) {
    flags.push({ label: '幂等', type: 'default' })
  }
  return flags
}

const columns = computed(() => [
  {
    key: 'enabled',
    title: '启用',
    width: 80,
    align: 'center',
    render(row) {
      return h(NSwitch, {
        'value': row.enabled,
        'loading': updating.has(row.name),
        'rubberBand': false,
        'aria-label': `${row.enabled ? '停用' : '启用'} ${row.name}`,
        'onUpdateValue': (value) => {
          if (updating.has(row.name)) {
            return
          }
          toggleTool(row, value)
        },
      })
    },
  },
  {
    key: 'name',
    title: '工具名称',
    minWidth: 180,
    render(row) {
      return h('div', [
        h('code', { class: 'font-mono text-sm' }, row.name),
        row.title ? h('div', { class: 'text-xs text-gray-400' }, row.title) : null,
      ])
    },
  },
  {
    key: 'group',
    title: '类型',
    width: 190,
    render(row) {
      const tags = flagTags(row).map(flag => h(NTag, { type: flag.type, size: 'small', bordered: false }, { default: () => flag.label }))
      return h('div', { class: 'flex flex-wrap gap-1' }, tags)
    },
  },
  {
    key: 'description',
    title: '工具说明',
    minWidth: 320,
    render(row) {
      return h('span', { class: 'text-sm whitespace-pre-wrap' }, row.description || '-')
    },
  },
])
</script>

<template>
  <CommonPage title="MAC服务">
    <template #action>
      <NButton :loading="loading || clientConfigLoading" @click="refreshAll">
        刷新
      </NButton>
    </template>

    <NTabs :value="activeTab" type="line" animated @update:value="value => (activeTab = value)">
      <NTabPane name="connect" display-directive="show">
        <template #tab>
          接入配置
        </template>

        <div v-if="status" class="mb-4">
          <NDescriptions :column="4" label-placement="left" bordered size="small">
            <NDescriptionsItem label="服务">
              {{ status.name || '-' }} {{ status.version || '' }}
            </NDescriptionsItem>
            <NDescriptionsItem label="模式">
              {{ status.mode || '-' }}{{ status.readOnly ? '（只读）' : '' }}
            </NDescriptionsItem>
            <NDescriptionsItem label="工具总数">
              {{ status.total ?? tools.length }}
            </NDescriptionsItem>
            <NDescriptionsItem label="启用 / 停用">
              {{ status.enabled ?? 0 }} / {{ status.disabled ?? 0 }}
            </NDescriptionsItem>
          </NDescriptions>
        </div>

        <div v-if="status" class="mb-4 border border-gray-200 rounded p-4 dark:border-gray-700">
          <div class="flex flex-wrap items-center justify-between gap-3">
            <div>
              <div class="flex items-center gap-2">
                <span class="font-medium">MAC服务</span>
                <NTag :type="serviceEnabled ? 'success' : 'warning'" size="small" :bordered="false">
                  {{ serviceEnabled ? '运行中' : '已停用' }}
                </NTag>
              </div>
              <div class="mt-1 text-sm text-gray-500">
                {{ serviceEnabled
                  ? 'MAC服务客户端可以连接并调用已启用的工具；停用后客户端将无法连接或调用任何工具。'
                  : '服务端点已停用，客户端连接会被拒绝（HTTP 503）。工具列表仍可管理，重新启用后客户端即可恢复连接。' }}
              </div>
            </div>
            <NSwitch
              :value="serviceEnabled"
              :loading="serviceUpdating"
              :rubber-band="false"
              :aria-label="serviceEnabled ? '停用 MAC服务' : '启用 MAC服务'"
              @update:value="handleServiceToggle"
            />
          </div>
        </div>

        <div class="border border-gray-200 rounded p-4 dark:border-gray-700">
          <div class="mb-3 flex flex-wrap items-center justify-between gap-3">
            <div class="flex items-center gap-2">
              <span class="font-medium">客户端配置</span>
              <NTag v-if="clientConfig" size="small" :bordered="false" type="info">
                {{ clientAuthModeLabel }}
              </NTag>
            </div>
            <NButton size="small" :disabled="!clientConfig?.json" @click="copyClientConfig">
              复制配置
            </NButton>
          </div>

          <div v-if="clientConfigLoading && !clientConfig" class="text-sm text-gray-400">
            客户端配置加载中…
          </div>
          <NAlert v-else-if="clientConfigError" type="warning" title="客户端配置没加载出来">
            <div class="flex items-center justify-between gap-4">
              <span>{{ clientConfigError || '无法获取客户端配置' }}</span>
              <NButton size="small" @click="fetchClientConfig">
                重新加载
              </NButton>
            </div>
          </NAlert>
          <template v-else-if="clientConfig">
            <pre class="max-h-60 overflow-auto rounded bg-gray-50 p-3 text-sm dark:bg-gray-800">{{ clientConfig.json }}</pre>
            <div class="mt-2 text-sm text-gray-500">
              <template v-if="clientConfig.authMode === 'oauth'">
                把上面的 JSON 粘贴到支持 Streamable HTTP 的 MCP 客户端即可；首次连接会打开浏览器，使用博客后台账号登录授权。配置里不包含任何密钥。
              </template>
              <template v-else-if="clientConfig.authMode === 'token'">
                配置里包含固定访问令牌（Authorization 请求头），请妥善保管，不要公开分享；若已泄露请更换 auth-token 并重启 blog-mcp。
              </template>
              <template v-else>
                当前端点未启用鉴权（auth-mode=none），任何能访问 {{ clientConfig.url }} 的人都能调用已启用的工具，仅建议在本机临时调试使用。
              </template>
            </div>
          </template>
        </div>
      </NTabPane>

      <NTabPane name="tools" display-directive="show">
        <template #tab>
          工具管理
        </template>

        <NAlert v-if="loadError" type="error" class="mb-4" title="工具列表没加载出来">
          <div class="flex items-center justify-between gap-4">
            <span>{{ errorMessage || '无法连接 MCP 工具管理服务' }}。请确认 blog-mcp 已启动，并检查后端 MCP_ADMIN_URL / MCP_ADMIN_TOKEN 配置。</span>
            <NButton size="small" @click="fetchData">
              重新加载
            </NButton>
          </div>
        </NAlert>

        <div class="mb-4 flex flex-wrap items-center gap-3">
          <NInput v-model:value="keyword" clearable placeholder="搜索工具名称或说明" class="!w-[240px]" />
          <NSelect v-model:value="groupFilter" :options="groupOptions" class="!w-[150px]" :consistent-menu-width="false" />
          <NSelect v-model:value="enabledFilter" :options="enabledOptions" class="!w-[130px]" :consistent-menu-width="false" />
          <span class="text-sm text-gray-400">共 {{ visibleTools.length }} / {{ tools.length }} 个工具</span>
        </div>

        <NDataTable
          v-if="!loadError"
          :columns="columns"
          :data="visibleTools"
          :loading="loading"
          :row-key="row => row.name"
          :bordered="false"
          :single-line="false"
          size="small"
          :locale="{ emptyText: loading ? '工具加载中…' : (tools.length ? '没有符合筛选条件的工具' : 'MAC服务当前没有注册任何工具') }"
        />
      </NTabPane>
    </NTabs>
  </CommonPage>
</template>
