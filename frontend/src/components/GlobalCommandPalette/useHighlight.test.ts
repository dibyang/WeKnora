import assert from 'node:assert/strict'
import test from 'node:test'
import { highlightExcerpt } from './useHighlight'

test('keyword excerpts center on late hits and omit Markdown formatting and link URLs', () => {
  const source = '# Guide\n\n' + 'Introductory text. '.repeat(25) +
    '\n\n## **源文件**\n\n参阅 [编码规范](https://example.test/style) 和 `UTF-8`。'
  const excerpt = highlightExcerpt(source, '源文件')
  assert.match(excerpt, /^…/)
  assert.match(excerpt, /<mark class="search-highlight">源文件<\/mark> 参阅 编码规范 和 UTF-8/)
  assert.doesNotMatch(excerpt, /https:|\*\*|##/)
})

test('keyword excerpts escape content and treat search punctuation literally', () => {
  const excerpt = highlightExcerpt('`a+b <example>` <img src="https://example.test/image">', 'a+b')
  assert.equal(excerpt, '<mark class="search-highlight">a+b</mark> &lt;example&gt;')
})
