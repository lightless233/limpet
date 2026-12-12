import { encodePaste } from './mobile-input.ts'

export function imageSizeError(size: number): string {
  if (size > 10 * 1024 * 1024) return '单张图片不能超过 10 MiB'
  return size === 0 ? '图片不能为空' : ''
}

export function uploadFeedback(added: number, errors: string[]): string {
  if (!errors.length) return ''
  const counts = new Map<string, number>()
  for (const message of errors) counts.set(message, (counts.get(message) ?? 0) + 1)
  const parts = added ? [`已添加 ${added} 张`] : []
  for (const [message, count] of counts) {
    parts.push(count > 1 ? `${message}（${count} 张）` : message)
  }
  return parts.join('，')
}

export function draftFrames(paths: string[], text: string, bracketed: boolean): string[] {
  const body = encodePaste(text, bracketed)
  if (!paths.length) {
    if (!body) return []
    return bracketed ? [body, '\r'] : [body + '\r']
  }

  // CLI 异步读图，含图时只粘贴，等用户确认附件就位后手动提交。
  const frames: string[] = []
  for (const path of paths) {
    if (frames.length) frames.push(' ')
    frames.push(encodePaste(path, bracketed))
  }
  if (body) frames.push(' ', body)
  return frames
}
