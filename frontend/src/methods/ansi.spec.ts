// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
import { expect, test } from 'vitest'

import { stripAnsiColours, terminalLineText } from './ansi'

test.each([
  ['plain', 'plain'],
  ['\x1b[31merror\x1b[0m open', 'error open'],
  ['\x1b[1;32mOK\x1b[m', 'OK'],
])('stripAnsiColours(%j)', (text, expected) => {
  expect(stripAnsiColours(text)).toBe(expected)
})

test.each([
  ['plain', 'plain'],
  ['login: \r', 'login: '],
  ['\x1b[2J\x1b[1;1HShell> ', 'Shell> '],
  ['\x1b[0m\x1b[37m\x1b[40mBdsDxe: loading Boot0001', 'BdsDxe: loading Boot0001'],
  ['10%\r50%\r100%', '100%'],
  ['\x1b]0;title\x07ready\x07', 'ready'],
  ['\x1b(Bkernel\tok', 'kernel\tok'],
  ['Booting kernel\r\x0f', 'Booting kernel'],
  ['grub> \r\x07', 'grub> '],
  ['50%\r\x1b[K\x0f', '50%'],
])('terminalLineText(%j)', (line, expected) => {
  expect(terminalLineText(line)).toBe(expected)
})
