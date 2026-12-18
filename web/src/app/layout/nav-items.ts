import {
  Activity,
  KeyRound,
  BrainCircuit,
  LayoutDashboard,
  ScrollText,
  Settings2,
  SlidersHorizontal,
  Users,
  type LucideIcon,
} from 'lucide-react'

export type NavPath =
  | '/dashboard'
  | '/directory'
  | '/decisions'
  | '/memories'
  | '/settings'
  | '/langfuse'
  | '/mcp-clients'
  | '/agent-settings'

export interface NavItem {
  to: NavPath
  label: string
  hint: string
  icon: LucideIcon
}

export interface NavGroup {
  label: string
  items: NavItem[]
}

/**
 * Grouped navigation: run the bot, shape its knowledge, then configure it.
 * 分组导航：先看运行状态，再管知识与配置。
 */
export const NAV_GROUPS: NavGroup[] = [
  {
    label: '工作台',
    items: [
      { to: '/dashboard', label: '实时总览', hint: '账号状态与运行摘要', icon: LayoutDashboard },
      { to: '/directory', label: '联系人', hint: '好友与群聊统一入口', icon: Users },
    ],
  },
  {
    label: '智能',
    items: [
      { to: '/agent-settings', label: 'Agent 配置', hint: '角色、意图与上下文', icon: SlidersHorizontal },
      { to: '/memories', label: '知识与记忆', hint: '档案、维护与设置', icon: BrainCircuit },
      { to: '/decisions', label: '运行记录', hint: '决策过程、取材与送达', icon: ScrollText },
    ],
  },
  {
    label: '配置',
    items: [
      { to: '/settings', label: '系统配置', hint: '模型、限额与工具开关', icon: Settings2 },
      { to: '/langfuse', label: 'Langfuse 追踪', hint: '追踪导出与数据范围', icon: Activity },
      { to: '/mcp-clients', label: 'MCP 客户端', hint: '接入、授权与对话记录', icon: KeyRound },
    ],
  },
]
