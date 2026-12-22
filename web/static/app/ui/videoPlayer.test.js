// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
/**
 * Node unit tests for videoPlayer.js 远端优先播放开关（remote_save.prefer_remote / local_deleted）。
 */
'use strict'

const { test } = require('node:test')
const assert = require('node:assert')
const fs = require('node:fs')
const path = require('node:path')

const window = {}
window.UiHelpers = {
  pathToUrl: function (p) {
    var s = String(p || '').replace(/\\/g, '/')
    if (s.indexOf('/data/') === 0) s = s.slice('/data'.length)
    return '/files/' + s.replace(/^\/+/, '')
  }
}
window.__dm_runtime = { download_root: '/data' }
global.window = window
global.UiHelpers = window.UiHelpers
global.document = { addEventListener: function () {}, querySelector: function () { return null } }

const src = fs.readFileSync(path.join(__dirname, 'videoPlayer.js'), 'utf8')
;(new Function('window', src))(window)
const UiVideoPlayer = window.UiVideoPlayer

function sampleObj (extra) {
  return Object.assign({ save_path: '/data/videos/demo.mp4' }, extra)
}

test('getVideoUrl: 默认（prefer_remote=false）优先本地文件', () => {
  const obj = sampleObj({
    remote_save: { status: 'synced', play_url: 'https://sproxy.example/download?filename=x', prefer_remote: false }
  })
  assert.strictEqual(UiVideoPlayer.getVideoUrl(obj), '/files/videos/demo.mp4')
})

test('getVideoUrl: prefer_remote=true 且有 play_url → 优先远端播放链接', () => {
  const obj = sampleObj({
    remote_save: { status: 'synced', play_url: 'https://sproxy.example/download?filename=x', prefer_remote: true }
  })
  assert.strictEqual(UiVideoPlayer.getVideoUrl(obj), 'https://sproxy.example/download?filename=x')
})

test('getVideoUrl: local_deleted=true → 使用远端播放链接', () => {
  const obj = sampleObj({
    remote_save: { status: 'synced', play_url: 'https://sproxy.example/download?filename=x', local_deleted: true }
  })
  assert.strictEqual(UiVideoPlayer.getVideoUrl(obj), 'https://sproxy.example/download?filename=x')
})

test('getVideoUrl: prefer_remote=true 但无 play_url → 回落本地文件', () => {
  const obj = sampleObj({
    remote_save: { status: 'synced', prefer_remote: true }
  })
  assert.strictEqual(UiVideoPlayer.getVideoUrl(obj), '/files/videos/demo.mp4')
})
