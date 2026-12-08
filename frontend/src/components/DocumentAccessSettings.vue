<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { DialogPlugin } from 'tdesign-vue-next'
import { listMembers, type TenantMember } from '@/api/tenant/members'
import { del, get, post, put } from '@/utils/request'

const props = defineProps<{ tenantId: number; kbId?: string; kbName?: string; shareCount?: number }>()
const emit = defineEmits<{ close: []; saved: [] }>()
type Group = { id: string; name: string; user_ids: string[] }
type Role = 'viewer' | 'editor' | 'editor_download'
type Mode = 'space' | 'preparing' | 'restricted'
type Grant = { group_id: string; role: Role }
type LibrarySettings = {
  state: Mode
  grants: Grant[]
  link_check?: { status: 'waiting' | 'needs_ops'; retry_at?: string }
}

const { locale } = useI18n()
const label = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const groupPath = '/api/v1/document-access/groups'
const libraryPath = computed(() => '/api/v1/knowledge-bases/' + encodeURIComponent(props.kbId || '') + '/document-access')
const groups = ref<Group[]>([])
const members = ref<TenantMember[]>([])
const selected = ref('')
const groupName = ref('')
const userIDs = ref<string[]>([])
const currentState = ref<Mode>('space')
const grantByGroup = ref<Record<string, Role>>({})
const savedGrants = ref<Record<string, Role>>({})
const linkCheck = ref<LibrarySettings['link_check']>()
const loading = ref(false)
const checking = ref(false)
const loaded = ref(false)
const error = ref('')
const notice = ref('')
const memberQuery = ref('')
const managingGroups = ref(false)
const showLibrary = computed(() => Boolean(props.kbId) && !managingGroups.value)
let checkTimer: ReturnType<typeof setTimeout> | undefined
let closed = false
let confirmationOpen = false
const visibleMembers = computed(() => members.value.filter(member =>
  (member.username + ' ' + member.email).toLowerCase().includes(memberQuery.value.trim().toLowerCase()),
))
const memberAccess = computed(() => {
  const roles = new Map<string, Role>()
  for (const group of groups.value) {
    const role = grantByGroup.value[group.id]
    if (!role) continue
    for (const id of group.user_ids || []) {
      const current = roles.get(id)
      if (!current || role === 'editor_download' || (role === 'editor' && current === 'viewer')) {
        roles.set(id, role)
      }
    }
  }
  return members.value.flatMap<{ member: TenantMember; role: Role | 'admin' }>(member => {
    if (member.role === 'owner' || member.role === 'admin') return [{ member, role: 'admin' }]
    const role = roles.get(member.user_id)
    return role ? [{ member, role }] : []
  })
})
const authorizedGroups = computed(() => groups.value.filter(group => !!grantByGroup.value[group.id]))
const addGroupOptions = computed(() => groups.value.filter(group => !grantByGroup.value[group.id])
  .map(group => ({ label: group.name, value: group.id })))
const roleOptions = computed(() => [
  { value: 'viewer', label: label('访问者', 'Viewer') },
  { value: 'editor', label: label('编辑', 'Editor') },
  { value: 'editor_download', label: label('编辑＋下载原件', 'Editor + original downloads') },
])
const memberRoleLabel = (role: Role | 'admin') => role === 'admin'
  ? label('管理员', 'Admin')
  : roleOptions.value.find(option => option.value === role)?.label
const hasGrantChanges = computed(() => !sameGrants(savedGrants.value, grantByGroup.value))
const statusText = computed(() => {
  if (currentState.value === 'restricted') {
    return label('按权限组访问', 'Access follows permission groups')
  }
  return label('按空间权限访问', 'Access follows workspace permissions')
})
const audienceTitle = computed(() => {
  if (currentState.value === 'space') return label('启用后谁能访问', 'Who can access after enabling')
  if (hasGrantChanges.value) return label('保存后谁能访问', 'Who can access after saving')
  return label('目前谁能访问', 'Who can access now')
})

async function run(action: () => Promise<void>, background = false) {
  if (loading.value || checking.value || closed) return
  if (background) {
    checking.value = true
  } else {
    loading.value = true
    error.value = ''
    notice.value = ''
  }
  try {
    await action()
  } catch (err: unknown) {
    if (!background) {
      error.value = err instanceof Error ? err.message : label('操作失败，请重试。', 'The request failed. Please try again.')
    }
  } finally {
    checking.value = false
    loading.value = false
    scheduleLinkCheck()
  }
}

function scheduleLinkCheck() {
  clearTimeout(checkTimer)
  if (closed || confirmationOpen || !loaded.value || currentState.value !== 'preparing') return
  const retryAt = linkCheck.value?.retry_at
  const delay = retryAt ? Math.min(15000, Math.max(1000, Date.parse(retryAt) - Date.now())) : 5000
  checkTimer = setTimeout(() => void run(checkLinks, true), delay)
}

onBeforeUnmount(() => {
  closed = true
  clearTimeout(checkTimer)
})

async function loadGroups() {
  const response = await get<{ data: Group[] }>(groupPath)
  groups.value = response.data || []
}

function loadSelected() {
  const group = groups.value.find(item => item.id === selected.value)
  groupName.value = group?.name || ''
  userIDs.value = [...(group?.user_ids || [])]
}

function sameGrants(left: Record<string, Role>, right: Record<string, Role>) {
  return Object.keys(left).length === Object.keys(right).length &&
    Object.entries(left).every(([id, role]) => right[id] === role)
}

function grantMap(grants: Grant[]) {
  return Object.fromEntries((grants || []).map(grant => [grant.group_id, grant.role]))
}

function applyLibrary(data: LibrarySettings) {
  currentState.value = data.state
  grantByGroup.value = grantMap(data.grants)
  savedGrants.value = { ...grantByGroup.value }
  linkCheck.value = data.link_check
}

async function checkLinks() {
  const { data } = await post<{ data: LibrarySettings }>(libraryPath.value + '/check', {})
  if (closed) return
  error.value = ''
  applyLibrary(data)
  if (data.state !== 'preparing') emit('saved')
  if (data.state === 'restricted') notice.value = label('访问限制已启用', 'Access restrictions enabled')
}

function addGrant(id: unknown) {
  if (typeof id === 'string' && id && !grantByGroup.value[id]) setRole(id, 'viewer')
}

function setRole(id: string, role: unknown) {
  if (role === 'viewer' || role === 'editor' || role === 'editor_download') {
    grantByGroup.value[id] = role
    notice.value = ''
  }
}

function removeGrant(id: string) {
  delete grantByGroup.value[id]
  notice.value = ''
}

function confirmAction(
  title: string,
  body: string,
  action: () => void,
  confirmLabel = title,
  cancelLabel = label('返回', 'Back'),
) {
  confirmationOpen = true
  clearTimeout(checkTimer)
  const closeConfirmation = () => {
    confirmationOpen = false
    dialog.hide()
    scheduleLinkCheck()
  }
  const dialog = DialogPlugin.confirm({
    header: title,
    body,
    confirmBtn: confirmLabel,
    cancelBtn: cancelLabel,
    onConfirm: () => {
      closeConfirmation()
      action()
    },
    onClose: closeConfirmation,
  })
}

function loadSettings() {
  return run(async () => {
    await loadGroups()
    if (props.kbId) {
      const { data } = await get<{ data: LibrarySettings }>(libraryPath.value)
      applyLibrary(data)
    } else if (groups.value.length) {
      selected.value = groups.value[0].id
      loadSelected()
    }
    const allMembers: TenantMember[] = []
    for (let page = 1; ; page++) {
      const { data, success, message } = await listMembers(props.tenantId, { page, page_size: 100 })
      if (!success || !data) throw new Error(message || label('无法读取空间成员。', 'Could not load workspace members.'))
      const rows = data.members || []
      allMembers.push(...rows)
      if (rows.length === 0 || allMembers.length >= data.total) break
    }
    members.value = allMembers.filter(member => member.status === 'active')
    loaded.value = true
    if (props.kbId && currentState.value === 'preparing') await checkLinks()
  })
}

onMounted(loadSettings)

function saveGroup() {
  return run(async () => {
    const payload = { name: groupName.value, user_ids: userIDs.value }
    const result = selected.value
      ? await put<{ data: Group }>(groupPath + '/' + encodeURIComponent(selected.value), payload)
      : await post<{ data: Group }>(groupPath, payload)
    await loadGroups()
    selected.value = result.data.id
    loadSelected()
    if (managingGroups.value) {
      managingGroups.value = false
      notice.value = label('权限组已创建，可在下方选择。', 'Access group created. Select it below.')
    } else {
      notice.value = label('权限组已保存', 'Access group saved')
    }
  })
}

function removeGroup() {
  confirmAction(
    label('删除权限组', 'Delete access group'),
    label('使用该组的所有知识库都将撤销这条授权。', 'This grant will be removed from all knowledge bases that use this group.'),
    () => run(async () => {
      await del(groupPath + '/' + encodeURIComponent(selected.value))
      await loadGroups()
      selected.value = ''
      loadSelected()
    }),
  )
}

function saveLibrary(next: Mode) {
  return run(async () => {
    const previous = currentState.value
    const savingSpaceGrants = previous === 'space' && next === 'space'
    const intendedGrants = next === 'space' && !savingSpaceGrants ? savedGrants.value : grantByGroup.value
    const grants = Object.entries(intendedGrants)
      .map(([group_id, role]) => ({ group_id, role }))
    const update = { state: next, grants, ...(savingSpaceGrants ? { expected_state: 'space' } : {}) }
    try {
      const { data } = await put<{ data: LibrarySettings }>(libraryPath.value, update)
      applyLibrary(data)
    } catch (err) {
      if (err && typeof err === 'object' && 'code' in err && err.code === 'DOCUMENT_LINKS_UNVERIFIED') {
        throw new Error(label('无法核验此库的旧文件链接，当前权限保持不变。', 'Old file links could not be verified. Current access is unchanged.'))
      }
      // A dropped response can leave a committed change. Read back the
      // persisted state, leaving an unmatched draft available for retry.
      const result = await get<{ data: LibrarySettings }>(libraryPath.value).catch(() => null)
      const saved = result?.data
      if (savingSpaceGrants && saved && saved.state !== 'space') {
        throw new Error(label('访问方式已变更。请重新打开文档权限后再操作。', 'The access mode changed. Reopen document access and try again.'))
      }
      const stateMatches = saved?.state === next || (next === 'preparing' && saved?.state === 'restricted')
      if (!saved || !stateMatches || !sameGrants(grantMap(saved.grants), intendedGrants)) throw err
      applyLibrary(saved)
      if (currentState.value === 'preparing') await checkLinks()
    }
    emit('saved')
    if (currentState.value === 'restricted') {
      notice.value = previous === 'space'
        ? label('访问限制已启用', 'Access restrictions enabled')
        : label('授权已保存', 'Access grants saved')
    } else if (currentState.value === 'space' && previous !== 'space') {
      notice.value = previous === 'preparing'
        ? label('已撤回启用申请', 'Enable request withdrawn')
        : label('已改回空间权限', 'Workspace permissions restored')
    } else if (savingSpaceGrants) {
      notice.value = label('授权已保存，仍按空间权限访问。', 'Grants saved. Workspace permissions still apply.')
    }
  })
}

function saveGrants(next: 'preparing' | 'restricted') {
  if (!authorizedGroups.value.length) {
    confirmAction(
      label('仅管理员可访问', 'Workspace admins only'),
      label('新权限生效后，只有本空间管理员可以访问此库文档。', 'When these permissions take effect, only workspace admins can access documents in this knowledge base.'),
      () => saveLibrary(next),
      next === 'preparing' ? label('仅向管理员开放', 'Enable for admins only') : label('保存为仅管理员可访问', 'Save admin-only access'),
      label('返回选择权限组', 'Back to group selection'),
    )
    return
  }
  return saveLibrary(next)
}

function restoreWorkspace() {
  const preparing = currentState.value === 'preparing'
  const actionLabel = preparing ? label('撤回启用申请', 'Withdraw enable request') : label('改回空间权限', 'Use workspace permissions')
  confirmAction(
    actionLabel,
    preparing
      ? label('撤回后将停止本次启用，文档继续按空间权限访问。仍有效且未撤销的旧链接可能重新可用。', 'Withdrawing stops this request. Documents will still follow workspace permissions. Old links that are still valid may work again.')
      : label('此库文档将按空间权限访问。仍有效且未撤销的旧链接可能重新可用。', 'Documents will follow workspace permissions. Old links that are still valid may work again.'),
    () => saveLibrary('space'),
    actionLabel,
    preparing ? label('继续等待', 'Keep waiting') : label('保留权限组限制', 'Keep group restrictions'),
  )
}

function startNewGroup() {
  selected.value = ''
  memberQuery.value = ''
  loadSelected()
}
</script>

<template>
  <t-dialog
    :visible="true"
    width="min(660px, calc(100vw - 28px))"
    :header="showLibrary ? label('文档权限', 'Document access') : label('权限组', 'Access groups')"
    :close-on-overlay-click="false"
    @close="!loading && emit('close')"
  >
    <p v-if="error" class="access-feedback is-error" role="alert">{{ error }}</p>
    <p v-if="notice" class="access-feedback is-success" role="status">{{ notice }}</p>
    <t-loading v-if="loading && !loaded" :loading="true" />
    <fieldset v-if="loaded && showLibrary" :disabled="loading" class="document-access-form">
      <div class="access-context">
        <div>
          <p v-if="props.kbName" class="access-note">{{ props.kbName }}</p>
          <div class="access-current">
            <span class="access-note">{{ label('当前访问方式', 'Current access mode') }}</span>
            <strong>{{ statusText }}</strong>
          </div>
        </div>
        <t-button v-if="currentState === 'restricted'" size="small" variant="text" @click="restoreWorkspace">
          {{ label('改回空间权限', 'Use workspace permissions') }}
        </t-button>
      </div>
      <template v-if="currentState === 'preparing'">
        <div class="access-feedback access-pending is-pending" role="status">
          <strong v-if="linkCheck?.status === 'waiting'">{{ label('等待旧文件链接过期', 'Waiting for old file links to expire') }}</strong>
          <strong v-else>{{ label('限制尚未启用', 'Restrictions are not active') }}</strong>
          <p>{{ label('启用申请已提交。返回知识库会保留这次申请。', 'The enable request is saved. Returning to the library keeps the request.') }}</p>
          <p v-if="linkCheck?.retry_at" class="access-note">
            {{ label('预计可启用时间', 'Expected enable time') }}
            <time :datetime="linkCheck.retry_at">{{ new Date(linkCheck.retry_at).toLocaleString(locale) }}</time>
          </p>
        </div>
        <t-button size="small" variant="text" class="access-withdraw" :disabled="loading || checking" @click="restoreWorkspace">
          {{ label('撤回启用申请', 'Withdraw enable request') }}
        </t-button>
      </template>
      <template v-else>
        <section class="access-section">
          <div class="access-section-heading">
            <h3>{{ label('授权权限组', 'Authorize groups') }}</h3>
            <t-select v-if="addGroupOptions.length" class="access-options" :value="''" :options="addGroupOptions"
              :aria-label="label('添加权限组', 'Add group')" :placeholder="label('添加权限组', 'Add group')" filterable @change="addGrant" />
            <t-button v-else-if="!groups.length" variant="outline" theme="default" class="access-options" @click="managingGroups = true">
              {{ label('创建权限组', 'Create access group') }}
            </t-button>
          </div>
          <div v-if="authorizedGroups.length" class="access-table">
            <div class="access-table-row access-table-header">
              <span>{{ label('权限组', 'Group') }}</span>
              <span>{{ label('成员', 'Members') }}</span>
              <span>{{ label('文档权限', 'Document access') }}</span>
              <span></span>
            </div>
            <div v-for="group in authorizedGroups" :key="group.id" class="access-table-row access-grant-row">
              <span class="access-group-name">{{ group.name }}</span>
              <span>{{ group.user_ids.length }}</span>
              <t-select :value="grantByGroup[group.id]" :options="roleOptions" size="small"
                :aria-label="group.name" @change="(value: unknown) => setRole(group.id, value)" />
              <t-button size="small" variant="text" :aria-label="label('移除此库授权', 'Remove grant')"
                @click="removeGrant(group.id)">
                {{ label('移除授权', 'Remove') }}
              </t-button>
            </div>
          </div>
          <p v-else class="access-empty access-note">
            {{ groups.length ? label('尚未添加权限组。', 'No groups selected.') : label('此空间还没有权限组。', 'This workspace has no access groups.') }}
          </p>
          <p v-if="authorizedGroups.length" class="access-note access-role-summary">
            {{ label('访问者可查看正文，编辑还可上传、新建和编辑。要下载或预览原件，请选择「编辑＋下载原件」。', 'Viewers can read the text. Editors can also upload, create, and edit. Choose “Editor + original downloads” to download or preview originals.') }}
          </p>
          <p v-if="currentState === 'space' && hasGrantChanges" class="access-note">
            {{ label('保存授权后，文档仍按空间权限访问。', 'Workspace permissions still apply after saving grants.') }}
          </p>
        </section>
        <section class="access-audience">
          <h3>{{ audienceTitle }}</h3>
          <p>{{ authorizedGroups.length
            ? label('所选权限组的成员和本空间管理员。', 'Members of the selected groups and workspace admins.')
            : label('只有本空间管理员。', 'Workspace admins only.') }}</p>
          <details class="access-members-preview">
            <summary>{{ label(`查看成员（${memberAccess.length} 人）`, `View members (${memberAccess.length})`) }}</summary>
            <ul class="document-access-members">
              <li v-for="{ member, role } in memberAccess" :key="member.user_id">
                {{ member.username || member.email }} ·
                {{ memberRoleLabel(role) }}
              </li>
            </ul>
          </details>
          <p v-if="currentState === 'space' && (props.shareCount || 0) > 0" class="access-note">
            {{ label(`启用后，现有 ${props.shareCount} 条知识库共享将无法提供文档访问权限。`, `After enabling, the ${props.shareCount} existing shares will stop granting access to library documents.`) }}
          </p>
        </section>
      </template>
    </fieldset>
    <fieldset v-else-if="loaded" :disabled="loading" class="document-access-form access-group-grid">
      <nav class="access-group-nav" :aria-label="label('权限组', 'Access groups')">
        <button v-for="group in groups" :key="group.id" type="button" class="access-group-choice"
          :aria-pressed="selected === group.id" @click="selected = group.id; memberQuery = ''; loadSelected()">
          <span>{{ group.name }}</span>
          <span>{{ group.user_ids.length }}</span>
        </button>
        <t-button variant="outline" @click="startNewGroup">{{ label('新建组', 'New group') }}</t-button>
      </nav>
      <div class="access-group-editor">
        <t-input v-model.trim="groupName" :maxlength="120" :placeholder="label('组名', 'Group name')" />
        <t-input v-model.trim="memberQuery" :placeholder="label('搜索成员', 'Search members')" />
        <t-checkbox-group v-model="userIDs" class="document-access-members">
          <t-checkbox v-for="member in visibleMembers" :key="member.user_id" :value="member.user_id">
            {{ member.username || member.email }}
          </t-checkbox>
        </t-checkbox-group>
        <p v-if="!visibleMembers.length" class="access-note">{{ label('没有匹配的成员', 'No matching members') }}</p>
        <p class="access-note">{{ label('成员变更会影响所有使用该组的知识库。', 'Membership changes apply to all knowledge bases using this group.') }}</p>
      </div>
    </fieldset>
    <template #footer>
      <div class="access-footer-actions">
        <t-button v-if="loaded && !showLibrary && selected" theme="danger" variant="text" :disabled="loading" @click="removeGroup">
          {{ label('删除组', 'Delete group') }}
        </t-button>
        <t-button v-if="managingGroups" variant="outline" :disabled="loading" @click="managingGroups = false">
          {{ label('返回授权', 'Back to grants') }}
        </t-button>
        <t-button v-else type="button" theme="default" variant="outline" :disabled="loading" @click="emit('close')">
          {{ !props.kbId ? label('关闭', 'Close') : hasGrantChanges
            ? label('取消修改', 'Discard changes')
            : label('返回知识库', 'Back to library') }}
        </t-button>
        <t-button v-if="!loaded && error" theme="primary" :loading="loading" @click="loadSettings">{{ label('重新加载', 'Retry') }}</t-button>
        <t-button v-else-if="loaded && !showLibrary" theme="primary" :loading="loading" :disabled="!groupName.trim()" @click="saveGroup">
          {{ managingGroups ? label('创建并返回', 'Create and return') : label('保存成员', 'Save members') }}
        </t-button>
        <template v-else-if="loaded && currentState === 'space'">
          <t-button v-if="hasGrantChanges" theme="default" variant="outline" :disabled="loading" @click="saveLibrary('space')">
            {{ label('保存授权', 'Save grants') }}
          </t-button>
          <t-button theme="primary" :loading="loading" @click="saveGrants('preparing')">
            {{ label('启用权限组限制', 'Enable group restrictions') }}
          </t-button>
        </template>
        <t-button v-else-if="loaded && currentState === 'restricted'" theme="primary" :loading="loading" :disabled="!hasGrantChanges" @click="saveGrants('restricted')">
          {{ label('保存权限', 'Save permissions') }}
        </t-button>
      </div>
    </template>
  </t-dialog>
</template>

<style scoped>
.document-access-form { display: grid; gap: 16px; min-width: 0; margin: 0; border: 0; padding: 0; }
.access-context, .access-section-heading { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; }
.access-context, .access-audience { padding: 12px 14px; border-radius: 8px; background: var(--td-bg-color-secondarycontainer); }
.access-current { display: flex; align-items: baseline; flex-wrap: wrap; gap: 4px 10px; margin-top: 4px; }
.access-section, .access-audience { display: grid; gap: 8px; }
.access-section h3, .access-audience h3 { margin: 0; font-size: 14px; font-weight: 600; }
.document-access-form p { margin: 0; }
.access-note { color: var(--td-text-color-secondary); font-size: 13px; }
.access-empty { padding: 12px; border: 1px solid var(--td-component-border); border-radius: 6px; }
.access-members-preview summary { color: var(--td-brand-color); cursor: pointer; width: fit-content; }
.access-table { border: 1px solid var(--td-component-border); border-radius: 6px; }
.access-table-row { display: grid; align-items: center; gap: 8px; grid-template-columns: minmax(64px, 1fr) 58px minmax(100px, 1fr) 109px; padding: 8px 12px; }
.access-table-header { background: var(--td-bg-color-secondarycontainer); color: var(--td-text-color-secondary); }
.access-grant-row { border-top: 1px solid var(--td-component-border); }
.access-group-name { overflow-wrap: anywhere; }
.access-options { width: min(210px, 100%); }
.access-withdraw { justify-self: start; }
.access-pending { display: grid; gap: 4px; margin: 0; }
.document-access-members { display: grid; gap: 8px; max-height: 210px; margin: 8px 0 0; padding: 0; list-style: none; overflow: auto; }
.access-feedback { margin: 0 0 12px; padding: 10px 12px; border-radius: 6px; background: var(--td-bg-color-secondarycontainer); }
.is-pending { background: var(--td-warning-color-1); }
.is-error { color: var(--td-error-color); background: var(--td-error-color-1); }
.is-success { color: var(--td-success-color); background: var(--td-success-color-1); }
.access-group-grid { grid-template-columns: minmax(130px, 0.35fr) 1fr; }
.access-group-nav, .access-group-editor { display: grid; align-content: start; gap: 10px; min-width: 0; }
.access-group-choice { display: flex; justify-content: space-between; gap: 8px; min-width: 0; padding: 8px; border: 0; border-radius: 4px; background: none; color: inherit; text-align: left; cursor: pointer; }
.access-group-choice[aria-pressed="true"] { background: var(--td-brand-color-1); color: var(--td-brand-color); }
.access-group-choice span:first-child { overflow-wrap: anywhere; }
.access-footer-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
.access-footer-actions :deep(.t-button + .t-button) { margin-left: 0; }
@media (max-width: 520px) {
  .access-table-row { gap: 4px; padding-inline: 6px; grid-template-columns: minmax(0, 1fr) 36px minmax(120px, 1fr) 70px; }
  .access-group-grid { grid-template-columns: 1fr; }
}
</style>
