import {
  Bot,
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
  | '/accounts'
  | '/memories'
  | '/settings'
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
      { to: '/dashboard', label: '概览', hint: '账号状态与运行摘要', icon: LayoutDashboard },
      { to: '/directory', label: '联系人', hint: '好友与群聊统一入口', icon: Users },
    ],
  },
  {
    label: '智能',
    items: [
      { to: '/memories', label: '知识与记忆', hint: '记忆条目、档案与抽取设置', icon: BrainCircuit },
      { to: '/decisions', label: '意图识别', hint: '决策过程与识别配置', icon: ScrollText },
    ],
  },
  {
    label: '配置',
    items: [
      { to: '/accounts', label: '账号连接', hint: '端点、身份与运行时', icon: Bot },
      { to: '/agent-settings', label: 'Agent 配置', hint: '角色与提示词', icon: SlidersHorizontal },
      { to: '/settings', label: '系统配置', hint: '模型、限额与工具开关', icon: Settings2 },
    ],
  },
]
