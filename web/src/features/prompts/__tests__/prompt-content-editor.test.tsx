import { fireEvent, render, screen } from '@testing-library/react'
import type { MutableRefObject } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { CLASSIFICATION_CONTRACT_NOTE, PromptEditor, PromptContentView, type InsertToken } from '../prompt-content-editor'
import type { ManagedPromptContent } from '../../../lib/api/contracts'

describe('PromptEditor', () => {
  it('shows the fixed classification contract instead of a question editor for intent SystemOne prompts', () => {
    const onChange = vi.fn()
    const content: ManagedPromptContent = {
      provider: 'systemone',
      systemOne: {
        questions: { directed_to_bot: { type: 'noul', instructions: '是否对机器人说' } },
      },
    }
    render(
      <PromptEditor
        kind="intent_participation"
        provider="systemone"
        scope="account"
        content={content}
        onChange={onChange}
      />,
    )
    expect(screen.getByText(CLASSIFICATION_CONTRACT_NOTE)).toBeVisible()
    expect(screen.queryByLabelText(/Instructions/)).toBeNull()
    expect(screen.queryByLabelText('添加问题类型')).toBeNull()
    expect(screen.queryByRole('button', { name: '添加' })).toBeNull()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('limits chat supplement editing to append-only system text', () => {
    render(
      <PromptEditor
        kind="chat_reply"
        provider="openai"
        scope="group"
        content={{ provider: 'openai', openai: { systemPrompt: '' } }}
        onChange={() => undefined}
      />,
    )
    expect(screen.getByText('System Prompt 补充文本')).toBeVisible()
    expect(screen.queryByLabelText('UserTemplate')).toBeNull()
    expect(screen.getByText(/不覆盖账号默认内容/)).toBeVisible()
  })

  it('inserts a token into the focused textarea through insertRef', () => {
    const insertRef: MutableRefObject<InsertToken | null> = { current: null }
    const onChange = vi.fn()
    render(
      <PromptEditor
        kind="chat_reply"
        provider="openai"
        scope="account"
        content={{ provider: 'openai', openai: { systemPrompt: '你好 ' } }}
        onChange={onChange}
        insertRef={insertRef}
      />,
    )
    fireEvent.focus(screen.getByLabelText('System Prompt'))
    expect(insertRef.current).not.toBeNull()
    expect(insertRef.current!('{{user_name}}')).toBe(true)
    expect(onChange).toHaveBeenCalled()
    const next = onChange.mock.calls[0][0] as ManagedPromptContent
    expect(next.openai?.systemPrompt).toContain('{{user_name}}')
  })

  it('routes messages_json into UserTemplate even when System Prompt is focused', () => {
    const insertRef: MutableRefObject<InsertToken | null> = { current: null }
    const onChange = vi.fn()
    render(
      <PromptEditor
        kind="memory_extraction"
        provider="openai"
        scope="account"
        content={{ provider: 'openai', openai: { systemPrompt: '抽取 {{bot_name}}', userTemplate: '' } }}
        onChange={onChange}
        insertRef={insertRef}
      />,
    )
    fireEvent.focus(screen.getByLabelText('System Prompt'))
    expect(insertRef.current!('{{messages_json}}')).toBe(true)
    const next = onChange.mock.calls[0][0] as ManagedPromptContent
    expect(next.openai?.userTemplate).toContain('{{messages_json}}')
    expect(next.openai?.systemPrompt).toBe('抽取 {{bot_name}}')
  })
})

describe('PromptContentView', () => {
  it('renders the fixed classification contract note instead of the stored question set', () => {
    render(
      <PromptContentView
        kind="intent_participation"
        provider="systemone"
        content={{
          provider: 'systemone',
          systemOne: {
            questions: {
              directed_to_bot: { type: 'noul', instructions: '是否对机器人说' },
              intent: { type: 'choice', instructions: '聊天功能', criteria: { closing: '告别' } },
            },
          },
        }}
      />,
    )
    expect(screen.getByText(CLASSIFICATION_CONTRACT_NOTE)).toBeVisible()
    expect(screen.queryByText('是否对机器人说')).toBeNull()
    expect(screen.getByText(/primary_scene/)).toBeVisible()
  })

  it('keeps the openai branch readable', () => {
    render(
      <PromptContentView
        kind="chat_reply"
        provider="openai"
        content={{ provider: 'openai', openai: { systemPrompt: '你是 {{bot_name}}' } }}
      />,
    )
    expect(screen.getByText(/你是 \{\{bot_name\}\}/)).toBeVisible()
  })
})
