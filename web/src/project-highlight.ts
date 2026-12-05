import hljs from 'highlight.js/lib/core'
import bash from 'highlight.js/lib/languages/bash'
import css from 'highlight.js/lib/languages/css'
import dockerfile from 'highlight.js/lib/languages/dockerfile'
import go from 'highlight.js/lib/languages/go'
import ini from 'highlight.js/lib/languages/ini'
import javascript from 'highlight.js/lib/languages/javascript'
import json from 'highlight.js/lib/languages/json'
import makefile from 'highlight.js/lib/languages/makefile'
import markdown from 'highlight.js/lib/languages/markdown'
import python from 'highlight.js/lib/languages/python'
import rust from 'highlight.js/lib/languages/rust'
import sql from 'highlight.js/lib/languages/sql'
import typescript from 'highlight.js/lib/languages/typescript'
import xml from 'highlight.js/lib/languages/xml'
import yaml from 'highlight.js/lib/languages/yaml'

for (const [name, grammar] of Object.entries({ bash, css, dockerfile, go, ini, javascript, json, makefile, markdown, python, rust, sql, typescript, xml, yaml })) {
  hljs.registerLanguage(name, grammar)
}
hljs.registerAliases('vue', { languageName: 'xml' })
hljs.registerAliases('toml', { languageName: 'ini' })

function escapeCode(text: string) {
  return text.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;')
}

export function highlightCode(text: string, language?: string) {
  return language && hljs.getLanguage(language)
    ? hljs.highlight(text, { language, ignoreIllegals: true }).value
    : escapeCode(text)
}

export function highlightFileLines(text: string, language: string): string[] {
  // Highlight the entire source to keep multiline strings and comments in the same grammar state.
  // Close and reopen the nested highlight spans at line boundaries for the line-number grid.
  const html = highlightCode(text.replace(/\r\n/g, '\n'), language)
  const lines: string[] = []
  const spans: string[] = []
  let start = 0
  let opening = ''
  for (const match of html.matchAll(/<span class="[^"]+">|<\/span>|\n/g)) {
    const token = match[0]
    if (token === '\n') {
      lines.push(opening + html.slice(start, match.index) + '</span>'.repeat(spans.length))
      opening = spans.join('')
      start = match.index + 1
    } else if (token === '</span>') spans.pop()
    else spans.push(token)
  }
  if (start < html.length) lines.push(opening + html.slice(start))
  return lines
}
