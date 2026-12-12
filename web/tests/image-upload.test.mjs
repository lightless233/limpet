import assert from 'node:assert/strict'
import { test } from 'node:test'
import { draftFrames, imageSizeError, uploadFeedback } from '../src/image-upload.ts'

test('image preflight accepts exactly 10 MiB and rejects empty or larger files', () => {
  assert.equal(imageSizeError(0), '图片不能为空')
  assert.equal(imageSizeError(10485760), '')
  assert.equal(imageSizeError(10485761), '单张图片不能超过 10 MiB')
})

test('partial uploads summarize completed files and group repeated failures', () => {
  assert.equal(uploadFeedback(3, []), '')
  assert.equal(uploadFeedback(0, ['网络错误']), '网络错误')
  assert.equal(uploadFeedback(2, ['格式不支持', '图片不能为空', '格式不支持']),
    '已添加 2 张，格式不支持（2 张），图片不能为空')
})

test('only text drafts auto-submit, retaining the original Enter framing', () => {
  assert.deepEqual(draftFrames([], '文字', false), ['文字\r'])
  assert.deepEqual(draftFrames([], '文字', true), ['\x1b[200~文字\x1b[201~', '\r'])
  assert.deepEqual(draftFrames([], '\x1b[200~\x1b[201~', true), [])
})

test('each image is an independent paste, with spaces outside the blocks and no final Enter', () => {
  const paths = ['/a.png', '/b.jpg']
  const a = '\x1b[200~/a.png\x1b[201~'
  const b = '\x1b[200~/b.jpg\x1b[201~'
  assert.deepEqual(draftFrames(['/a.png'], '', true), [a])
  assert.deepEqual(draftFrames(paths, '', true), [a, ' ', b])
  assert.deepEqual(draftFrames(paths, '前\n后', true), [a, ' ', b, ' ', '\x1b[200~前\r后\x1b[201~'])
  assert.deepEqual(draftFrames(paths, '说明', false), ['/a.png', ' ', '/b.jpg', ' ', '说明'])
  assert.deepEqual(draftFrames(paths, '', false), ['/a.png', ' ', '/b.jpg'])
})
