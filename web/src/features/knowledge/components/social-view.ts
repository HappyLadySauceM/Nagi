import { z } from 'zod'

export const socialView = z.object({
  topics: z.array(z.object({
    root: z.string(), title: z.string(), message: z.string(), conversation: z.string(), sender: z.string(),
    kind: z.string(), target: z.string(), at: z.string(), text: z.string(),
  })).optional(),
  summary: z.string(),
  guidance: z.string(),
  traits: z.array(z.object({
    label: z.string(), dimension: z.string(), level: z.string(), count: z.number(), recent: z.number(), last: z.string(),
  })).default([]),
  observations: z.array(z.object({
    id: z.string(), revision: z.number(), dimension: z.string().optional(), excerpt: z.string().optional(), trait: z.string(), detail: z.string(), user: z.string(),
    conversation: z.string(), message: z.string(), target: z.string(), kind: z.string(), at: z.string(),
  })).default([]),
  relationships: z.array(z.object({
    user: z.string(), peer: z.string(), group: z.string(), groups: z.number().default(1), level: z.string(), days: z.number(), last: z.string(),
    help: z.number().default(0), humor: z.number().default(0), sent: z.number(), received: z.number(), conversation: z.string(), message: z.string(),
  })).default([]),
  revisions: z.array(z.object({ id: z.string(), action: z.string(), at: z.string() })).default([]),
})
export type SocialView = z.infer<typeof socialView>
