import {
  Check,
  Search,
  MessageCircle,
  ShieldCheck,
  Clock,
  UsersRound,
  UserRound,
  LogOut,
  Pencil,
  Wrench,
  Image,
  Mic,
  Heart,
  Link,
  Globe,
  Info,
  KeyRound,
  Power,
  type LucideIcon,
} from 'lucide-react'
import { type ReactNode, useState } from 'react'
import type { UseFormReturn } from 'react-hook-form'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FormField } from '../../../components/form-field'
import { Input } from '../../../components/ui/input'
import { Label } from '../../../components/ui/label'
import { Select } from '../../../components/ui/select'
import { Switch } from '../../../components/ui/switch'
import {
  REPLY_MODE_HINTS,
  REPLY_MODE_LABELS,
  type GroupRole,
  type ReplyMode,
  type ToolPermission,
  type ToolsCatalog,
} from '../../../lib/api/contracts'
import { cn } from '../../../lib/utils'
import type { ScopeFormValues } from '../schema'

// always_reply is being removed from the backend reply_mode enum; new forms
// must not offer it. Stored rows with the legacy value still render its label.
// always_reply 即将从后端 reply_mode 枚举删除；新建表单不再提供该选项，
// 存量数据中的旧值仍按其标签展示。
const REPLY_MODE_OPTIONS: ReplyMode[] = [
  'mention_only',
  'intent_based',
  'observe_only',
]

interface SwitchRowProps {
  id: string
  label: string
  description: string
  checked: boolean
  disabled: boolean
  onChange: (checked: boolean) => void
  warning?: string
  showWarningWhenUnchecked?: boolean
}

function SwitchRow({
  id,
  label,
  description,
  checked,
  disabled,
  onChange,
  warning,
  showWarningWhenUnchecked = false,
}: SwitchRowProps) {
  const showWarning = (checked || showWarningWhenUnchecked) && Boolean(warning)
  return (
    <div className="flex items-start justify-between gap-4 border-b border-border/60 py-3 last:border-b-0">
      <div className="min-w-0">
        <Label htmlFor={id} className="text-sm">
          {label}
        </Label>
        <p
          id={`${id}-hint`}
          className="mt-0.5 text-meta leading-relaxed text-muted-foreground"
        >
          {description}
        </p>
        {showWarning ? (
          <p
            id={`${id}-warning`}
            className="mt-1.5 rounded-md border border-warning/25 bg-warning/10 px-2 py-1 text-meta leading-relaxed text-warning"
          >
            {warning}
          </p>
        ) : null}
      </div>
      <Switch
        id={id}
        checked={checked}
        disabled={disabled}
        onCheckedChange={onChange}
        aria-describedby={
          showWarning ? `${id}-hint ${id}-warning` : `${id}-hint`
        }
      />
    </div>
  )
}

function NumberField({
  id,
  label,
  unit,
  hint,
  error,
  registration,
  disabled,
}: {
  id: string
  label: string
  unit: string
  hint: string
  error?: string
  registration: ReturnType<UseFormReturn<ScopeFormValues>['register']>
  disabled: boolean
}) {
  return (
    <FormField id={id} label={label} hint={hint} error={error}>
      <div className="relative">
        <Input
          id={id}
          inputMode="numeric"
          autoComplete="off"
          className={cn('pr-12 text-right font-mono tabular-nums')}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? `${id}-error` : `${id}-hint`}
          disabled={disabled}
          {...registration}
        />
        <span className="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 text-meta text-muted-foreground">
          {unit}
        </span>
      </div>
    </FormField>
  )
}

function Section({
  title,
  description,
  children,
  hidden = false,
}: {
  hidden?: boolean
  title: string
  description: string
  children: ReactNode
}) {
  return (
    <section hidden={hidden} className={hidden ? 'hidden' : 'space-y-5'}>
      <header>
        <h2 className="text-base font-semibold">{title}</h2>
        <p className="mt-2 text-sm leading-relaxed text-muted-foreground">
          {description}
        </p>
      </header>
      <div>{children}</div>
    </section>
  )
}

interface ScopeFormProps {
  modelAvailability?: { generation: boolean; asr: boolean; tts: boolean }
  canConfigureProactive?: boolean
  form: UseFormReturn<ScopeFormValues>
  disabled?: boolean
  /**
   * Tools registered at startup, filtered by the edited scope kind; undefined
   * hides the section.
   * 启动时注册成功的工具，已按当前编辑的会话类型过滤；未加载时隐藏该区块。
   */
  section?: string
  catalog?: ToolsCatalog
  /**
   * Bot role for a concrete group scope. Undefined means role gating does not
   * apply (private scope or the group default template).
   * 具体群作用域的机器人角色；未传表示不启用角色门禁（好友作用域或群默认模板）。
   */
  groupRole?: GroupRoleState
}

export interface GroupRoleState {
  status: 'loading' | 'ready' | 'error'
  role?: GroupRole
}

/**
 * Checks whether a bot role satisfies one capability's minimum role.
 * Owner passes every requirement; admin passes admin; empty role never passes.
 * 判断机器人角色是否满足能力的最低角色要求：群主满足全部，管理员满足 admin，
 * 空角色一律不满足。
 */
function satisfiesGroupRole(role: GroupRole | undefined, required: GroupRole | undefined): boolean {
  if (!required) return true
  if (required === 'owner') return role === 'owner'
  if (required === 'admin') return role === 'owner' || role === 'admin'
  return role === 'owner' || role === 'admin' || role === 'member'
}

/**
 * Resolves the effective grant of one permission: an explicit override wins,
 * otherwise the backend default applies.
 * 解析单个权限的生效授予：显式覆盖优先，否则使用后端默认。
 */
function grantedPermission(
  permission: ToolPermission,
  overrides: Record<string, boolean>,
): boolean {
  return overrides[permission.id] ?? permission.defaultGranted
}

const CAPABILITY_PRESENTATION: Record<
  string,
  { label: string; description: string; icon: LucideIcon; category: string }
> = {
  'system.current_time': {
    label: '查询当前时间',
    description: '获取当前日期、时间与时区。',
    icon: Clock,
    category: '系统',
  },
  'qq.get_group_info': {
    label: '查询当前群信息',
    description: '查看群名称、成员数量等基本资料。',
    icon: Search,
    category: '基础',
  },
  'qq.get_group_member_info': {
    label: '查询群成员',
    description: '查看群成员的名片、昵称与角色。',
    icon: UserRound,
    category: '基础',
  },
  'qq.mute_group_member': {
    label: '禁言群成员',
    description: '对当前群的指定成员禁言或解除禁言。',
    icon: ShieldCheck,
    category: '群管',
  },
  'qq.set_group_whole_ban': {
    label: '全员禁言',
    description: '开启或关闭当前群的全员禁言，enable 必填。',
    icon: ShieldCheck,
    category: '群管',
  },
  'qq.set_group_card': {
    label: '修改群名片',
    description: '修改指定群成员的群名片，跨群需要额外授权。',
    icon: Pencil,
    category: '群管',
  },
  'qq.kick_group_member': {
    label: '移出群成员',
    description: '将指定成员移出当前群。',
    icon: UsersRound,
    category: '群管',
  },
  'qq.leave_current_group': {
    label: '退出当前群',
    description: '让机器人退出当前群。',
    icon: LogOut,
    category: '群管',
  },
  'qq.clean_cache': {
    label: '清理缓存',
    description: '清理 OneBot 运行缓存。',
    icon: Wrench,
    category: '系统',
  },
  'qq.delete_msg': {
    label: '撤回消息',
    description: '撤回指定消息；消息归属未知时需要跨会话授权。',
    icon: MessageCircle,
    category: '基础',
  },
  'qq.get_cookies': {
    label: '获取 QQ Cookies',
    description: '读取敏感登录凭证，仅向明确授权的会话开放。',
    icon: KeyRound,
    category: '系统',
  },
  'qq.get_credentials': {
    label: '获取登录凭证',
    description: '读取 QQ Cookies 与 CSRF Token 等敏感凭证。',
    icon: KeyRound,
    category: '系统',
  },
  'qq.get_csrf_token': {
    label: '获取 CSRF Token',
    description: '读取敏感请求凭证。',
    icon: KeyRound,
    category: '系统',
  },
  'qq.get_forward_msg': {
    label: '查询合并转发消息',
    description: '读取合并转发内容，需要跨会话授权。',
    icon: MessageCircle,
    category: '基础',
  },
  'qq.get_friend_list': {
    label: '查询好友列表',
    description: '读取当前机器人账号的好友列表。',
    icon: UsersRound,
    category: '基础',
  },
  'qq.get_group_honor_info': {
    label: '查询群荣誉',
    description: '读取群成员的荣誉信息。',
    icon: UsersRound,
    category: '基础',
  },
  'qq.get_group_list': {
    label: '查询群列表',
    description: '读取当前机器人账号加入的群列表。',
    icon: UsersRound,
    category: '基础',
  },
  'qq.get_group_member_list': {
    label: '查询群成员列表',
    description: '读取群成员列表。',
    icon: UsersRound,
    category: '基础',
  },
  'qq.get_image': {
    label: '查询图片信息',
    description: '读取图片文件的信息。',
    icon: Image,
    category: '基础',
  },
  'qq.get_login_info': {
    label: '查询机器人资料',
    description: '读取当前机器人账号的登录资料。',
    icon: UserRound,
    category: '基础',
  },
  'qq.get_msg': {
    label: '查询消息',
    description: '读取指定消息；消息归属未知时需要跨会话授权。',
    icon: MessageCircle,
    category: '基础',
  },
  'qq.get_record': {
    label: '转换语音格式',
    description: '获取语音文件并转换为指定格式。',
    icon: Mic,
    category: '基础',
  },
  'qq.get_status': {
    label: '查询运行状态',
    description: '读取 OneBot 当前运行状态。',
    icon: Info,
    category: '系统',
  },
  'qq.get_stranger_info': {
    label: '查询用户资料',
    description: '读取指定用户的基本资料。',
    icon: UserRound,
    category: '基础',
  },
  'qq.get_version_info': {
    label: '查询运行版本',
    description: '读取 OneBot 版本信息。',
    icon: Info,
    category: '系统',
  },
  'qq.send_msg': {
    label: '发送消息',
    description: '默认允许向当前会话发送消息；向其他私聊或群聊发送时，还需开启跨会话操作。',
    icon: MessageCircle,
    category: '基础',
  },
  'qq.send_like': {
    label: '发送好友赞',
    description: '向指定好友发送点赞。',
    icon: Heart,
    category: '基础',
  },
  'qq.set_friend_add_request': {
    label: '审批好友申请',
    description: '同意或拒绝好友申请，需要跨会话授权。',
    icon: UserRound,
    category: '基础',
  },
  'qq.set_group_add_request': {
    label: '审批加群申请',
    description: '同意或拒绝加群申请或邀请，需要跨会话授权。',
    icon: UsersRound,
    category: '群管',
  },
  'qq.set_group_admin': {
    label: '设置群管理员',
    description: '设置或取消指定成员的管理员身份。',
    icon: ShieldCheck,
    category: '群管',
  },
  'qq.set_group_anonymous': {
    label: '设置匿名聊天',
    description: '开启或关闭群匿名聊天。',
    icon: ShieldCheck,
    category: '群管',
  },
  'qq.set_group_anonymous_ban': {
    label: '禁言匿名成员',
    description: '对指定匿名群成员禁言。',
    icon: ShieldCheck,
    category: '群管',
  },
  'qq.set_group_ban': {
    label: '设置群成员禁言',
    description: '禁言指定群成员，时长为零时解除禁言。',
    icon: ShieldCheck,
    category: '群管',
  },
  'qq.set_group_kick': {
    label: '移出指定群成员',
    description: '将指定成员移出群，可拒绝其再次申请。',
    icon: UsersRound,
    category: '群管',
  },
  'qq.set_group_leave': {
    label: '退出指定群',
    description: '让机器人退出指定群，不支持解散群。',
    icon: LogOut,
    category: '群管',
  },
  'qq.set_group_name': {
    label: '修改群名称',
    description: '修改指定群的名称。',
    icon: Pencil,
    category: '群管',
  },
  'qq.set_group_special_title': {
    label: '设置群头衔',
    description: '设置或清除指定成员的专属头衔。',
    icon: Pencil,
    category: '群管',
  },
  'qq.set_restart': {
    label: '重启 OneBot',
    description: '请求重启 OneBot 运行服务。',
    icon: Power,
    category: '系统',
  },
}

// Permission-level labels win over tool-level labels for groups that contain
// several tools; otherwise every cross-conversation card would be named after
// its first member tool.
// 多工具权限组优先使用权限级文案；否则每个跨会话卡片都会以首个成员工具命名。
const PERMISSION_PRESENTATION: Record<
  string,
  { label: string; description: string; icon: LucideIcon; category: string }
> = {
  'web.search': {
    label: '联网搜索',
    description: '回复时可直接访问当前消息中的首个公开网页链接，读取标题和正文。关键词搜索按配置顺序向搜索服务发送检索词，需要模型支持工具调用。',
    icon: Globe,
    category: '基础',
  },
  'media.video.read': {
    label: '查看视频',
    description: '分析当前会话的 QQ 视频附件和 B 站视频画面、字幕与对白。',
    icon: Image,
    category: '基础',
  },
  'media.video.authenticated': {
    label: '使用B站登录凭证',
    description: '允许通过管理员保存的 Cookie 读取账号有权访问的 B 站视频。',
    icon: KeyRound,
    category: '基础',
  },
  'media.voice.transcribe': {
    label: '识别收到的语音',
    description: '识别当前会话语音及视频音轨。',
    icon: Mic,
    category: '基础',
  },
  'qq.reply.current': {
    label: '发送消息',
    description: '默认允许向当前会话发送消息；向其他私聊或群聊发送时，还需开启跨会话操作。',
    icon: MessageCircle,
    category: '基础',
  },
  'media.voice.send': {
    label: '合成语音回复',
    description: '将回复合成为语音发送到当前会话，同时需要回复和媒体发送授权。',
    icon: Mic,
    category: '基础',
  },
  'qq.api.get_record': {
    label: '转换语音文件格式',
    description: '将收到的语音文件转换为指定格式，不会识别语音内容。',
    icon: Mic,
    category: '基础',
  },
  'qq.cross_conversation': {
    label: '跨会话操作',
    description:
      '将已授权能力用于其他私聊或群聊；跨会话发送还需开启“发送消息”。',
    icon: Globe,
    category: '基础',
  },
  'qq.content.links': {
    label: '发送链接',
    description: '允许消息内容包含链接。',
    icon: Link,
    category: '基础',
  },
  'qq.content.at_all': {
    label: '全体成员提醒',
    description: '允许在群消息中 @全体成员。',
    icon: UsersRound,
    category: '基础',
  },
  'qq.content.media': {
    label: '发送媒体',
    description: '允许图片、语音及其它非文本消息。',
    icon: Image,
    category: '基础',
  },
  'qq.group.read': {
    label: '查询当前群信息',
    description: '读取当前群的基本信息与成员资料。',
    icon: Search,
    category: '基础',
  },
}

// Icon colors distinguish group administration (violet), everyday tools (cyan),
// and system tools (blue); category names are not shown in the interface.
// 图标以紫色区分群管、青色区分基础能力、蓝色区分系统能力；界面不展示分类名称。
const CAPABILITY_CATEGORIES = [
  {
    label: '群管',
    color: 'bg-violet-500/10 text-violet-700 dark:text-violet-300',
  },
  { label: '基础', color: 'bg-cyan-500/10 text-cyan-700 dark:text-cyan-300' },
  { label: '系统', color: 'bg-blue-500/10 text-blue-700 dark:text-blue-300' },
]

const CAPABILITY_RISKS = {
  admin: {
    label: '高风险',
    color: 'bg-red-500/10 text-red-700 dark:text-red-300',
  },
  write: {
    label: '中风险',
    color: 'bg-amber-500/10 text-amber-700 dark:text-amber-300',
  },
  read: {
    label: '低风险',
    color: 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300',
  },
}

export function ScopeFormFields({
  form,
  disabled = false,
  catalog,
  section,
  modelAvailability,
  groupRole,
  canConfigureProactive = false,
}: ScopeFormProps) {
  const { register, formState, watch, setValue } = form
  const errors = formState.errors
  const generationReady = modelAvailability?.generation ?? false
  const enabled = watch('enabled')
  const replyMode = watch('replyMode')
  const overrides = watch('toolPermissions')
  const [pendingChange, setPendingChange] = useState<{ ids: string[]; next: boolean; label: string } | null>(null)
  const capabilities = (catalog?.permissions ?? [])
    .map((permission) => {
      const tools =
        catalog?.tools.filter(
          (tool) => tool.applicable && permission.tools.includes(tool.id),
        ) ?? []
      const presentation =
        (tools.length === 1 && tools[0].permission === permission.id
          ? CAPABILITY_PRESENTATION[tools[0].id]
          : undefined) ?? PERMISSION_PRESENTATION[permission.id]
      const category =
        presentation?.category ??
        (tools.every((tool) => tool.readOnly)
          ? '基础'
          : tools.some((tool) => tool.category === 'group')
            ? '群管'
            : '系统')
      const categories = CAPABILITY_CATEGORIES.filter(
        (item) => item.label === category,
      )
      return { permission, tools, categories, presentation }
    })
    .filter((item) =>
      item.permission.kind === 'pipeline'
        ? item.permission.applicable !== false
        : item.permission.applicable !== false && item.tools.length > 0,
    )
    .sort(
      (a, b) =>
        CAPABILITY_CATEGORIES.indexOf(a.categories[0]) -
        CAPABILITY_CATEGORIES.indexOf(b.categories[0]),
    )

  const capabilityLabel = (id: string) => {
    const item = capabilities.find(({ permission }) => permission.id === id)
    return item?.presentation?.label || item?.permission.description || id
  }

  // Overrides equal to the backend default are removed, so changing the
  // default baseline later still applies to this scope.
  // 与后端默认一致的覆盖会被移除，因此以后调整默认基线仍会作用于该作用域。
  const applyPermissions = (ids: string[], next: boolean) => {
    const updated = { ...form.getValues('toolPermissions') }
    for (const id of ids) {
      const permission = catalog?.permissions.find((entry) => entry.id === id)
      if (!permission) continue
      if (next === permission.defaultGranted) delete updated[id]
      else updated[id] = next
    }
    setValue('toolPermissions', updated, { shouldDirty: true })
    setPendingChange(null)
  }

  const togglePermission = (permission: ToolPermission, next: boolean) => {
    const affected = new Set<string>()
    const include = (id: string) => {
      if (affected.has(id)) return
      affected.add(id)
      if (next) {
        catalog?.permissions.find((entry) => entry.id === id)?.requires?.forEach(include)
      } else {
        catalog?.permissions.filter((entry) => entry.requires?.includes(id)).forEach((entry) => include(entry.id))
      }
    }
    include(permission.id)
    const ids = [...affected].filter((id) => {
      const entry = catalog?.permissions.find((item) => item.id === id)
      return entry && grantedPermission(entry, overrides) !== next
    })
    if (ids.length > 1) setPendingChange({ ids, next, label: capabilityLabel(permission.id) })
    else applyPermissions(ids, next)
  }

  return (
    <div className="space-y-3">
      <Section
        hidden={Boolean(section && section !== 'participation')}
        title="参与控制"
        description="关闭时该好友/群完全不参与对话；开启后按回复模式决定何时发言。"
      >
        <SwitchRow
          id="enabled"
          label="启用该作用域"
          description={
            generationReady
              ? '只有显式开启并保存后，机器人才会处理该会话的消息。'
              : '请先配置并测试生成模型，当前策略不可用。'
          }
          checked={enabled}
          disabled={disabled || (!enabled && !generationReady)}
          onChange={(checked) =>
            setValue('enabled', checked, { shouldDirty: true })
          }
        />
        {!generationReady && (
          <a href="/settings" className="block text-xs text-primary underline">
            前往模型配置
          </a>
        )}
        <div className="pt-3">
          <FormField
            id="replyMode"
            label="回复模式"
            hint={REPLY_MODE_HINTS[replyMode]}
            error={errors.replyMode?.message}
          >
            <Select
              id="replyMode"
              disabled={disabled}
              aria-describedby="replyMode-hint"
              {...register('replyMode')}
            >
              {REPLY_MODE_OPTIONS.map((mode) => (
                <option key={mode} value={mode}>
                  {REPLY_MODE_LABELS[mode]}
                </option>
              ))}
            </Select>
          </FormField>
        </div>
        {canConfigureProactive && (
          <SwitchRow
            id="allowProactive"
            label="主动模式"
            description="开启后，Agent 会在群友公开求助、需要补充回答或有合适的玩笑话题时更积极地接话。仅在意图回复模式下生效，仍遵守发言频率限制。"
            checked={watch('allowProactive')}
            disabled={disabled}
            onChange={(checked) => setValue('allowProactive', checked, { shouldDirty: true })}
          />
        )}
        {canConfigureProactive && watch('allowProactive') && (
          <fieldset className="mt-3 rounded-md border px-4">
            <legend className="px-1 text-sm font-medium">主动回复可用的资料</legend>
            <p className="py-2 text-xs text-muted-foreground">
              仅对本群生效。仍需开启对应的数据和工具权限。关闭主动模式后保留以下设置。
            </p>
            {[
              ['web.search', '公开搜索', '仅查询公开信息，查询失败时不回复。'],
              ['media', '当前附件', '仅使用当前消息的一张图片或已获准转写的语音。'],
              ['history', '本群历史', '只读取与当前问题有关的群聊记录。'],
              ['group_memory', '群记忆', '使用当前群内获准读取的群记忆。'],
              ['personal_memory', '群内公开的个人资料', '只使用已核验主体且允许在当前群分享的资料。'],
            ].map(([key, label, description]) => {
              const id = `proactive.${key}`
              return (
                <SwitchRow
                  key={id}
                  id={id}
                  label={label}
                  description={description}
                  checked={overrides[id] === true}
                  disabled={disabled}
                  onChange={(checked) => {
                    const updated = { ...form.getValues('toolPermissions') }
                    if (checked) updated[id] = true
                    else delete updated[id]
                    setValue('toolPermissions', updated, { shouldDirty: true })
                  }}
                />
              )
            })}
          </fieldset>
        )}
      </Section>

      <Section
        hidden={Boolean(section && section !== 'data')}
        title="数据权限"
        description="消息内容默认入库，用于上下文与后续检索；这里控制机器人还能读取和留下什么。"
      >
        <SwitchRow
          id="allowHistoryRead"
          label="允许读取聊天历史"
          description="回复时可以回溯该会话更早的消息。"
          checked={watch('allowHistoryRead')}
          disabled={disabled}
          onChange={(checked) =>
            setValue('allowHistoryRead', checked, { shouldDirty: true })
          }
          warning="机器人将读取开启前的历史消息，可能包含未预期内容。"
        />
        <SwitchRow
          id="allowMemoryRead"
          label="允许读取长期记忆"
          description="回复时可以使用管理员已批准且当前会话可见的长期记忆。"
          checked={watch('allowMemoryRead')}
          disabled={disabled}
          onChange={(checked) =>
            setValue('allowMemoryRead', checked, { shouldDirty: true })
          }
          warning="只会注入已批准、未过期的记忆，不包含原始聊天记录。"
        />
        <SwitchRow
          id="allowMemoryWrite"
          label="允许写入长期记忆"
          description="该会话中的信息可被提取为长期记忆，影响后续回复。"
          checked={watch('allowMemoryWrite')}
          disabled={disabled}
          onChange={(checked) =>
            setValue('allowMemoryWrite', checked, { shouldDirty: true })
          }
          warning="写入的记忆可能在其它会话被检索（取决于记忆可见性），请先在记忆页审查。"
        />
      </Section>

      {catalog ? (
        <Section
          hidden={Boolean(section && section !== 'capabilities')}
          title="能力授权"
          description="为当前会话选择允许使用的能力，保存后生效。跨会话操作仅适用于此处已授权的能力。"
        >
          <div className="overflow-hidden rounded-xl border border-border bg-card">
            <header className="flex items-center justify-between gap-3 px-4 py-4">
              <h3 className="text-sm font-semibold">Agent 能力</h3>
              <span className="rounded-full bg-secondary px-2 py-1 text-caption text-muted-foreground">
                {capabilities.length} 项能力
              </span>
            </header>
            {capabilities.map(
              ({ permission, tools, categories, presentation }) => {
                const label =
                  presentation?.label ??
                  (permission.description ||
                    tools.map((tool) => tool.description || tool.id).join('、'))
                const description =
                  presentation?.description ??
                  (permission.description ||
                    tools
                      .map((tool) => tool.description || '服务端已注册的能力。')
                      .join(' '))
                const Icon =
                  presentation?.icon ??
                  (tools.some((tool) => tool.riskLevel === 'admin')
                    ? ShieldCheck
                    : Wrench)
                const riskLevel =
                  permission.riskLevel ||
                  (tools.some((tool) => tool.riskLevel === 'admin')
                    ? 'admin'
                    : tools.some(
                          (tool) =>
                            tool.riskLevel === 'write' || !tool.readOnly,
                        )
                      ? 'write'
                      : 'read')
                const risk =
                  CAPABILITY_RISKS[
                    riskLevel === 'admin'
                      ? 'admin'
                      : riskLevel === 'write'
                        ? 'write'
                        : 'read'
                  ]
                const granted = grantedPermission(permission, overrides)
                const dependency =
                  permission.id === 'media.voice.send'
                    ? 'tts'
                    : permission.id === 'media.voice.transcribe'
                      ? 'asr'
                      : null
                const ready =
                  !dependency || Boolean(modelAvailability?.[dependency])
                const dependencyHint = ready
                  ? ''
                  : granted
                    ? `已授权，但${dependency === 'tts' ? '语音合成' : '语音识别'}模型未就绪。`
                    : `请先配置并测试${dependency === 'tts' ? '语音合成' : '语音识别'}模型，当前能力不可用。`
                const roleRequirement = permission.requiresGroupRole ?? ''
                const roleGateEnabled = Boolean(groupRole)
                const roleAllowed = !roleRequirement || satisfiesGroupRole(groupRole?.role, roleRequirement)
                const rolePending = roleGateEnabled && Boolean(roleRequirement) && groupRole?.status === 'loading'
                const roleError = roleGateEnabled && Boolean(roleRequirement) && (groupRole?.status === 'error' || (groupRole?.status === 'ready' && !groupRole.role))
                const roleBlocked = roleGateEnabled && Boolean(roleRequirement) && Boolean(groupRole?.role) && !roleAllowed
                const roleHint = rolePending
                  ? '正在确认机器人在该群的角色…'
                  : roleError
                    ? '无法确认机器人在该群的角色，暂不能开启需要管理员的能力。'
                    : roleBlocked
                      ? granted
                        ? roleRequirement === 'owner'
                          ? '该能力仅群主可用；已开启但当前无法使用，建议关闭。'
                          : '机器人不是该群管理员；该能力已开启但当前无法使用，建议关闭。'
                        : roleRequirement === 'owner'
                          ? groupRole?.role === 'admin'
                            ? '该能力仅群主可用，当前机器人是群管理员，无法开启。'
                            : '该能力仅群主可用，当前机器人不是群主，无法开启。'
                          : '机器人不是该群管理员，无法开启。'
                      : ''
                const roleLocksGrant = (rolePending || roleError || roleBlocked) && !granted
                const id = `tool-${permission.id}`
                return (
                  <article
                    key={permission.id}
                    className="border-t border-border/70 px-3 py-2"
                  >
                    <label
                      htmlFor={id}
                      className={cn(
                        'relative flex min-h-16 items-center gap-3 rounded-lg px-1 py-2 transition-colors',
                        disabled
                          ? 'cursor-not-allowed opacity-50'
                          : 'cursor-pointer hover:bg-secondary/50',
                      )}
                    >
                      <span
                        className={cn(
                          'flex size-9 shrink-0 items-center justify-center rounded-full',
                          categories[0]?.color,
                        )}
                      >
                        <Icon className="size-5" aria-hidden />
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                          <span className="text-sm font-medium">{label}</span>
                          <span
                            className={cn(
                              'rounded-md px-2 py-0.5 text-caption font-normal',
                              risk.color,
                            )}
                          >
                            {risk.label}
                          </span>
                        </span>
                        <span
                          id={`${id}-hint`}
                          className="mt-0.5 block text-meta leading-relaxed text-muted-foreground"
                        >
                          {description}
                          {dependencyHint && (
                            <span className="mt-1 block text-amber-500">
                              {dependencyHint}{' '}
                              <a href="/settings" className="underline">
                                前往模型配置
                              </a>
                            </span>
                          )}
                          {roleHint && (
                            <span id={`${id}-role`} className="mt-1 block text-amber-500">
                              {roleHint}
                            </span>
                          )}
                        </span>
                      </span>
                      <input
                        id={id}
                        type="checkbox"
                        aria-label={label}
                        aria-describedby={`${id}-hint${roleHint ? ` ${id}-role` : ''}`}
                        checked={granted}
                        disabled={disabled || (!granted && !ready) || roleLocksGrant}
                        onChange={(event) =>
                          togglePermission(permission, event.target.checked)
                        }
                        className="peer sr-only"
                      />
                      <span
                        className={cn(
                          'mr-1 flex size-5 shrink-0 items-center justify-center rounded-full border transition-colors peer-focus-visible:outline peer-focus-visible:outline-2 peer-focus-visible:outline-offset-4 peer-focus-visible:outline-ring',
                          granted
                            ? 'border-primary bg-primary text-primary-foreground'
                            : 'border-muted-foreground/60',
                        )}
                        aria-hidden
                      >
                        {granted ? (
                          <Check className="size-3.5" strokeWidth={3} />
                        ) : null}
                      </span>
                    </label>
                  </article>
                )
              },
            )}
            {capabilities.length === 0 ? (
              <p className="px-4 py-5 text-meta text-muted-foreground">
                当前会话没有可授权的能力。
              </p>
            ) : null}
            <p className="border-t border-border/60 px-4 py-3 text-meta leading-relaxed text-muted-foreground">
              清单来自后端实际注册结果；未列出的工具，模型无法调用。
            </p>
          </div>
        </Section>
      ) : null}

      <Section
        hidden={Boolean(section && section !== 'sending')}
        title="发送设置"
        description="数值由后端校验，0 表示不限制。消息留存已在「系统配置」中统一设置。"
      >
        <div className="grid gap-3 sm:grid-cols-2">
          {(
            [
              [
                'maxMessagesPerRun',
                '每轮最多消息',
                '条',
                '0 表示不限；对工具发送和最终回复共同生效。',
              ],
              [
                'maxCharsPerMessage',
                '单条字数上限',
                '字',
                '默认 4500，即 QQ 单条文本上限；0 表示不限。',
              ],
              [
                'maxTotalCharsPerRun',
                '整轮字数上限',
                '字',
                '0 表示不限；对工具发送和最终回复共同生效。',
              ],
              [
                'messageIntervalMs',
                '气泡间隔',
                'ms',
                '连续消息之间的最小间隔。',
              ],
            ] as const
          ).map(([name, label, unit, hint]) => (
            <NumberField
              key={name}
              id={name}
              label={label}
              unit={unit}
              hint={hint}
              error={errors[name]?.message}
              registration={register(name)}
              disabled={disabled}
            />
          ))}
          <NumberField
            id="minReplyIntervalMs"
            label="最小回复间隔"
            unit="ms"
            hint="同一会话两次回复的最小间隔。"
            error={errors.minReplyIntervalMs?.message}
            registration={register('minReplyIntervalMs')}
            disabled={disabled}
          />
          <NumberField
            id="maxRepliesPerHour"
            label="每小时上限"
            unit="次"
            hint="防止刷屏，超出后停止主动回复；0 表示不限。"
            error={errors.maxRepliesPerHour?.message}
            registration={register('maxRepliesPerHour')}
            disabled={disabled}
          />
        </div>
      </Section>
      <ConfirmDialog
        open={pendingChange !== null}
        onOpenChange={(open) => { if (!open) setPendingChange(null) }}
        title={pendingChange?.next ? '同时开启前置能力？' : '同时关闭依赖能力？'}
        description={pendingChange?.next
          ? `开启“${pendingChange.label}”需要同时开启以下前置能力，确认后一起修改，保存策略后生效。`
          : `关闭“${pendingChange?.label ?? ''}”将使以下能力无法使用，确认后一起关闭，保存策略后生效。`}
        details={pendingChange?.ids.slice(1).map(capabilityLabel)}
        confirmLabel={pendingChange?.next ? '一起开启' : '一起关闭'}
        destructive={!pendingChange?.next}
        pending={disabled}
        onConfirm={() => { if (pendingChange) applyPermissions(pendingChange.ids, pendingChange.next) }}
      />
    </div>
  )
}
