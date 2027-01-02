// Small standalone renderer. Everything originating in a message is escaped at the output boundary.
export function escapeHTML(value) {
  return String(value ?? '').replace(/[&<>"']/g, ch =>
    ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[ch])
}

function inline(text) {
  const tokens = /`([^`\n]+)`|\[([^\]\n]{1,512})\]\(((?:https?:\/\/|mailto:)[^\s<>()]+)\)|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*|~~([^~\n]+)~~/gi
  let html = '', i = 0
  for (const m of text.matchAll(tokens)) {
    html += escapeHTML(text.slice(i, m.index))
    const [, code, label, href, strong, emphasis, strike] = m.map(escapeHTML)
    if (code) html += `<code>${code}</code>`
    else if (href) html += `<a href="${href}" target="_blank" rel="noopener noreferrer">${label}</a>`
    else if (strong) html += `<strong>${strong}</strong>`
    else if (emphasis) html += `<em>${emphasis}</em>`
    else html += `<del>${strike}</del>`
    i = m.index + m[0].length
  }
  return html + escapeHTML(text.slice(i))
}

function highlight(source) {
  const lex = /(\/\/[^\n]*|#[^\n]*)|("(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*')|\b(\d+(?:\.\d+)?)\b|\b(import|from|export|const|let|var|func|function|def|class|return|true|false|null|nil|if|elif|else|for|while|in|async|await|new|type|package|interface|struct|public|private|static|void|try|catch|throw|switch|case|break|continue)\b/g
  let html = '', i = 0
  for (const m of source.matchAll(lex)) {
    const kind = m[1] ? 'comment' : m[2] ? 'string' : m[3] ? 'number' : 'keyword'
    html += escapeHTML(source.slice(i, m.index)) + `<span class="syn-${kind}">${escapeHTML(m[0])}</span>`
    i = m.index + m[0].length
  }
  return html + escapeHTML(source.slice(i))
}

const cells = row => row.trim().replace(/^\||\|$/g, '').split('|').map(s => s.trim())
const separator = row => row?.includes('|') && cells(row).every(cell => /^:?-{3,}:?$/.test(cell))
const list = /^\s*([-+*]|\d+\.)\s+(.+)/
const fence = /^ {0,3}```(.*)$/
const heading = /^(#{1,6})\s+(.+)/
export function renderMarkdown(text, copyLabel = '复制') {
  const lines = String(text ?? '').replace(/\r\n?/g, '\n').split('\n')
  const blocks = []
  let i = 0
  while (i < lines.length) {
    const line = lines[i++]
    if (!line.trim()) continue
    const start = line.match(fence)
    const title = line.match(heading)
    if (start) {
      const code = []
      while (i < lines.length && !fence.test(lines[i])) code.push(lines[i++])
      i++
      const lang = escapeHTML(start[1].trim().split(/\s/)[0] || 'text')
      blocks.push(`<div class="codeblock"><header>${lang}<button type="button" data-action="copy-code">${escapeHTML(copyLabel)}</button></header><pre><code>${highlight(code.join('\n'))}</code></pre></div>`)
    } else if (title) {
      const tag = 'h' + title[1].length
      blocks.push(`<${tag}>${inline(title[2])}</${tag}>`)
    } else if (line.includes('|') && separator(lines[i])) {
      i++
      const row = (s, tag) => '<tr>' + cells(s).map(c => `<${tag}>${inline(c)}</${tag}>`).join('') + '</tr>'
      const rows = []
      while (lines[i]?.includes('|') && !fence.test(lines[i])) rows.push(row(lines[i++], 'td'))
      blocks.push(`<div class="md-table"><table><thead>${row(line, 'th')}</thead><tbody>${rows.join('')}</tbody></table></div>`)
    } else if (list.test(line)) {
      const ordered = /^\s*\d/.test(line), tag = ordered ? 'ol' : 'ul'
      const items = [line]
      while (list.test(lines[i]) && /^\s*\d/.test(lines[i]) === ordered) items.push(lines[i++])
      blocks.push(`<${tag}>${items.map(s => '<li>' + inline(s.match(list)[2]) + '</li>').join('')}</${tag}>`)
    } else if (line.startsWith('>')) {
      const quote = [line]
      while (lines[i]?.startsWith('>')) quote.push(lines[i++])
      blocks.push('<blockquote>' + quote.map(s => inline(s.replace(/^>\s?/, ''))).join('<br>') + '</blockquote>')
    } else if (/^(-{3,}|\*{3,})$/.test(line)) blocks.push('<hr>')
    else {
      const paragraph = [line]
      while (lines[i]?.trim() && !fence.test(lines[i]) && !heading.test(lines[i]) &&
        !list.test(lines[i]) && !/^(>|---|\*\*\*)/.test(lines[i]) && !separator(lines[i + 1])) {
        paragraph.push(lines[i++])
      }
      blocks.push('<p>' + paragraph.map(inline).join('<br>') + '</p>')
    }
  }
  return blocks.join('')
}
