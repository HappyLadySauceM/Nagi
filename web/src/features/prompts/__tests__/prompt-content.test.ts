import { describe, expect, it } from 'vitest'
import {
  extractVariables,
  normaliseContentForScope,
  promptContentToWire,
  validatePromptContent,
} from '../prompt-content'
import type { ManagedPromptContent } from '../../../lib/api/contracts'

const systemOneContent: ManagedPromptContent = {
  provider: 'systemone',
  systemOne: {
    questions: {
      directed_to_bot: { type: 'noul', instructions: '是否对机器人说', role: 'directed_to_bot', weight: 1 },
      intent: { type: 'choice', instructions: '聊天功能', role: 'intent', criteria: { closing: '告别' } },
    },
  },
}

describe('prompt content helpers', () => {
  it('extracts only explicit variables', () => {
    expect(extractVariables('你好 {{bot_name}}，当前 {{scope_type}} {{unknown}}')).toEqual([
      'bot_name',
      'scope_type',
      'unknown',
    ])
  })

  it('serialises supplement SystemOne content without Type or Criteria', () => {
    const supplement = normaliseContentForScope('intent_participation', 'systemone', 'group', systemOneContent)
    const wire = promptContentToWire(supplement, 'group')
    const systemOne = wire.SystemOne as { Questions: Record<string, Record<string, unknown>> }
    const source = systemOneContent.systemOne?.questions ?? {}
    for (const [key, question] of Object.entries(source)) {
      expect(systemOne.Questions[key]).toEqual({ Instructions: question.instructions })
    }
  })

  it('round-trips stored account questions untouched instead of seeding a template', () => {
    const normalised = normaliseContentForScope('intent_participation', 'systemone', 'account', {
      provider: 'systemone',
      systemOne: { questions: {} },
    })
    expect(normalised.systemOne?.questions).toEqual({})

    const stored = normaliseContentForScope('intent_participation', 'systemone', 'account', systemOneContent)
    expect(stored.systemOne?.questions).toEqual(systemOneContent.systemOne?.questions)
  })

  it('keeps stored account question fields in the wire shape without inventing values', () => {
    const wire = promptContentToWire(systemOneContent, 'account')
    const systemOne = wire.SystemOne as { Questions: Record<string, Record<string, unknown>> }
    expect(systemOne.Questions.directed_to_bot).toEqual({
      Instructions: '是否对机器人说',
      Type: 'noul',
      Role: 'directed_to_bot',
      Weight: 1,
    })
    expect(systemOne.Questions.intent).toEqual({
      Instructions: '聊天功能',
      Type: 'choice',
      Role: 'intent',
      Criteria: { closing: '告别' },
    })
    const bare = promptContentToWire(
      { provider: 'systemone', systemOne: { questions: { my_topic: { type: 'noul', instructions: 'x' } } } },
      'account',
    )
    const bareQuestions = bare.SystemOne as { Questions: Record<string, Record<string, unknown>> }
    expect(bareQuestions.Questions.my_topic).toEqual({ Instructions: 'x', Type: 'noul' })
    expect(bareQuestions.Questions.my_topic).not.toHaveProperty('Role')
    expect(bareQuestions.Questions.my_topic).not.toHaveProperty('Weight')
  })

  it('no longer validates the server-owned question set', () => {
    expect(validatePromptContent('intent_participation', 'systemone', 'account', {
      provider: 'systemone',
      systemOne: { questions: {} },
    })).toEqual([])
  })

  it('rejects forbidden variables in supplement text, including stored questions', () => {
    const supplement: ManagedPromptContent = {
      provider: 'systemone',
      systemOne: {
        questions: {
          directed_to_bot: { type: 'noul', instructions: '{{state}} 不应出现在补充层' },
        },
      },
    }
    expect(validatePromptContent('intent_participation', 'systemone', 'group', supplement)).toEqual(
      expect.arrayContaining(['补充层不能使用 {{state}}']),
    )
  })

  it('validates required templates exactly once', () => {
    const content: ManagedPromptContent = {
      provider: 'openai',
      openai: {
        systemPrompt: '你是 {{bot_name}}',
        userTemplate: '{{state}} {{question}}',
        responseShape: 'single-letter',
      },
    }
    expect(validatePromptContent('intent_participation', 'openai', 'account', content)).toEqual([])
    const bad = {
      ...content,
      openai: { ...content.openai, userTemplate: '{{state}} {{state}}' },
    }
    expect(validatePromptContent('intent_participation', 'openai', 'account', bad)).toEqual(
      expect.arrayContaining(['UserTemplate 必须且只能包含一次 {{question}}']),
    )
    const extraction: ManagedPromptContent = {
      provider: 'openai',
      openai: { systemPrompt: '抽取', userTemplate: '消息：{{messages_json}}' },
    }
    expect(validatePromptContent('memory_extraction', 'openai', 'account', extraction)).toEqual([])
  })

  it('allows the runtime variables target_id, sender_id and bot_id in System Prompt', () => {
    const content: ManagedPromptContent = {
      provider: 'openai',
      openai: { systemPrompt: '{{bot_name}} {{scope_type}} {{target_id}} {{sender_id}} {{bot_id}}' },
    }
    expect(validatePromptContent('chat_reply', 'openai', 'account', content)).toEqual([])
    const unknown = {
      ...content,
      openai: { systemPrompt: '{{bot_name}} {{chat_id}}' },
    }
    expect(validatePromptContent('chat_reply', 'openai', 'account', unknown)).toEqual([
      'System Prompt 包含未识别变量 {{chat_id}}',
    ])
  })

  it('allows the group nickname runtime variable in System Prompt and reply style', () => {
    const content: ManagedPromptContent = {
      provider: 'openai',
      openai: { systemPrompt: '群名片：{{bot_group_nickname}}', replyStyle: '使用 {{bot_group_nickname}} 称呼自己' },
    }
    expect(validatePromptContent('chat_reply', 'openai', 'group', content)).toEqual([])
  })

  it('allows custom variables in System Prompt only when passed as extraVariables', () => {
    const content: ManagedPromptContent = {
      provider: 'openai',
      openai: { systemPrompt: '你好 {{bot_name}}，用户 {{user_name}}' },
    }
    expect(validatePromptContent('chat_reply', 'openai', 'account', content)).toEqual([
      'System Prompt 包含未识别变量 {{user_name}}',
    ])
    expect(validatePromptContent('chat_reply', 'openai', 'account', content, ['user_name'])).toEqual([])
  })
})
