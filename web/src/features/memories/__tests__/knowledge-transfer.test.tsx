import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { apiRequest } from '../../../lib/api/client'
import { KnowledgeTransfer } from '../knowledge-transfer'

vi.mock('../../../lib/api/client', () => ({ apiRequest: vi.fn() }))

const archive = { Payload: 'e30=', SHA256: 'a'.repeat(64) }
const preview = { Facts: 1, Observations: 0, Relations: 0, Portraits: 0, Messages: 1, Skipped: 0, Unavailable: 0 }

afterEach(() => {
  cleanup()
  vi.resetAllMocks()
})

function selectFile() {
  render(<QueryClientProvider client={new QueryClient()}><KnowledgeTransfer bot={12345} /></QueryClientProvider>)
  fireEvent.click(screen.getByText('导入记忆'))
  const file = { size: 100, text: async () => JSON.stringify(archive) }
  fireEvent.change(screen.getByLabelText('记忆迁移文件'), { target: { files: [file] } })
}

it('先预览，确认后提交同一份文件并显示实际结果', async () => {
  vi.mocked(apiRequest).mockResolvedValueOnce(preview).mockResolvedValueOnce({ ...preview, Facts: 0, Messages: 0, Skipped: 1 })
  selectFile()
  await screen.findByText('导入预览 · 尚未写入')
  expect(apiRequest).toHaveBeenCalledTimes(1)
  expect(apiRequest).toHaveBeenCalledWith('/api/v1/knowledge/transfer/preview?bot_id=12345', expect.objectContaining({ body: archive }))
  fireEvent.click(screen.getByText('确认导入'))
  await screen.findByText('导入完成')
  expect(apiRequest).toHaveBeenLastCalledWith('/api/v1/knowledge/transfer/import?bot_id=12345', expect.objectContaining({ body: archive }))
  expect(screen.getByText(/跳过重复/)).toBeVisible()
  expect(screen.queryByText('确认导入')).toBeNull()
})

it('全部重复时禁止确认', async () => {
  vi.mocked(apiRequest).mockResolvedValueOnce({ ...preview, Facts: 0, Messages: 0, Skipped: 1 })
  selectFile()
  await screen.findByText('导入预览 · 尚未写入')
  expect(screen.getByText('确认导入')).toBeDisabled()
})
