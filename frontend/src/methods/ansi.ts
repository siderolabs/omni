// Copyright (c) 2026 Sidero Labs, Inc.
//
// Use of this software is governed by the Business Source License
// included in the LICENSE file.
/** Removes ANSI colour codes (SGR sequences such as `\x1b[31m`) that programs write into their logs. */
export function stripAnsiColours(text: string) {
  return text.replace(/\x1b\[[\d;]*m/g, '')
}

// Escape sequences: CSI (cursor moves, screen clears, colours), OSC (window titles), and the
// two-character ones (charset and keypad modes)
const escapeSequences =
  /\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()*+][0-~]|\x1b[@-Z\\-_=>]/g

// Control characters other than tab and carriage return, e.g. a bell or backspace
const controlCharacters = /[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]/g

/**
 * Turns a line of terminal output, such as a VM's serial console, into plain text: removes escape
 * sequences and control characters, and keeps what a terminal would show after a carriage return
 * rewrote the line (a progress counter, or the screen redraws of a firmware menu).
 */
export function terminalLineText(line: string) {
  // Strip first, so a segment that holds only a control character, such as the shift-in that ends
  // a reset on TERM=linux, doesn't count as what the terminal shows
  const segments = line.replace(escapeSequences, '').replace(controlCharacters, '').split('\r')

  return segments.findLast((segment) => segment.trim()) ?? ''
}
