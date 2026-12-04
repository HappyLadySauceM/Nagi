import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { RefObject } from 'react'
import { ApiError, apiRequest } from '../../lib/api/client'
import { toSettingsPutBody, toSettingsView } from '../../lib/api/adapters/settings'
import type { SystemSettings, SystemSettingsView } from '../../lib/api/contracts'
import { queryKeys } from '../../lib/query-keys'

const SETTINGS_ENDPOINT = '/api/v1/settings'

/** Current revision, baseline and credential state of the system settings. */
export function useSystemSettings() {
  return useQuery({
    queryKey: queryKeys.settings,
    queryFn: ({ signal }) =>
      apiRequest(SETTINGS_ENDPOINT, { signal }).then(toSettingsView),
    staleTime: 15_000,
  })
}

interface SaveVariables {
  settings: SystemSettings
  version: number
  credentialOperation: 'keep' | 'replace' | 'clear'
  langfuseSecretOperation: 'keep' | 'replace' | 'clear'
}

/**
 * Replaces the whole configuration. The response is the stored revision, so the
 * screen shows server truth instead of an optimistic guess.
 * 整份覆盖配置。响应即服务端已存储的修订，界面展示服务端真相而不是乐观猜测。
 */
export function useSaveSystemSettings(
  credentialInput: RefObject<HTMLInputElement | null>,
  langfuseSecretInput: RefObject<HTMLInputElement | null>,
) {
  const queryClient = useQueryClient()
  return useMutation({
    // Read the password at dispatch so it never becomes a cached mutation variable.
    // 请求发出时才读取密码，避免密码进入 mutation 缓存。
    networkMode: 'always',
    mutationFn: async ({ settings, version, credentialOperation, langfuseSecretOperation }: SaveVariables) => {
      const credential = credentialOperation === 'clear' ? null
        : credentialOperation === 'replace' ? credentialInput.current?.value.trim() : undefined
      if (credentialOperation === 'replace' && !credential) {
        throw new ApiError({
          kind: 'invalid',
          endpoint: SETTINGS_ENDPOINT,
          message: '请重新填写 DeepSeek API 密钥',
          fields: { WebSearchCredential: '请重新填写 DeepSeek API 密钥' },
        })
      }
      const langfuseSecret = langfuseSecretOperation === 'clear' ? null
        : langfuseSecretOperation === 'replace' ? langfuseSecretInput.current?.value.trim() : undefined
      if (langfuseSecretOperation === 'replace' && !langfuseSecret) {
        throw new ApiError({
          kind: 'invalid',
          endpoint: SETTINGS_ENDPOINT,
          message: '请重新填写 Langfuse 密钥',
          fields: { LangfuseSecretKey: '请重新填写 Langfuse 密钥' },
        })
      }
      try {
        const raw = await apiRequest(SETTINGS_ENDPOINT, {
          method: 'PUT',
          body: toSettingsPutBody(settings, version, credential, langfuseSecret),
        })
        return toSettingsView(raw)
      } catch (error) {
        if (!langfuseSecret) throw error
        const apiError = error instanceof ApiError ? error : undefined
        const fieldMessages = {
          'Langfuse.BaseURL': '请检查 Langfuse 站点地址',
          'Langfuse.PublicKey': '请检查 Langfuse 公钥',
          LangfuseSecretKey: '请检查 Langfuse 密钥',
        }
        const fields = Object.fromEntries(Object.entries(fieldMessages)
          .filter(([field]) => Object.hasOwn(apiError?.fields ?? {}, field)))
        throw new ApiError({
          kind: apiError?.kind ?? 'server',
          endpoint: SETTINGS_ENDPOINT,
          message: '保存配置失败，请检查设置后重试',
          fields: Object.keys(fields).length ? fields : undefined,
        })
      }
    },
    onSuccess: (view) => {
      queryClient.setQueryData<SystemSettingsView>(queryKeys.settings, view)
      // The catalogue mirrors enabled providers and pipeline state.
      // 工具清单镜像启用的提供方与流水线状态，需要重新拉取。
      void queryClient.invalidateQueries({ queryKey: ['tools'] })
    },
  })
}

/** Restores the configuration-file baseline as a new revision. */
export function useResetSystemSettings() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: () =>
      apiRequest(`${SETTINGS_ENDPOINT}/reset`, { method: 'POST' }).then(toSettingsView),
    onSuccess: (view) => {
      queryClient.setQueryData<SystemSettingsView>(queryKeys.settings, view)
      void queryClient.invalidateQueries({ queryKey: ['tools'] })
    },
  })
}
