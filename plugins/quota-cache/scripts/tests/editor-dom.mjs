// One compound of a selector: a tag, classes, [attr="value"], #id and
// :not(:disabled), or :scope. Anything else is refused, so a selector the
// editor starts to use is never matched loosely.
function compound(text) {
  if (text === ':scope') return {scope: true}
  const part = {tag: null, classes: [], attrs: [], id: null, enabled: false}
  const pattern = /[a-z][a-z0-9]*|\.[\w-]+|#[\w-]+|\[([\w-]+)="([^"]*)"\]|:not\(:disabled\)/giy
  let match
  while (pattern.lastIndex < text.length && (match = pattern.exec(text))) {
    const token = match[0]
    if (token[0] === '.') part.classes.push(token.slice(1))
    else if (token[0] === '#') part.id = token.slice(1)
    else if (token[0] === '[') part.attrs.push([match[1], match[2]])
    else if (token[0] === ':') part.enabled = true
    else part.tag = token.toUpperCase()
  }
  if (!match) throw new Error('unsupported selector ' + text)
  return part
}
// A selector as steps, each with the combinator before it: ' ' or '>'.
function steps(selector) {
  const out = []
  let combinator = ' '
  // Whitespace inside [attr="value"] belongs to the value.
  for (const token of selector.trim().match(/(?:\[[^\]]*\]|[^\s[])+/g)) {
    if (token === '>') { combinator = '>'; continue }
    out.push({combinator, part: compound(token)})
    combinator = ' '
  }
  return out
}

export class FakeText {
  constructor(text) { this.data = String(text); this.parentNode = null }
  get textContent() { return this.data }
  isEqualNode(other) { return other instanceof FakeText && other.data === this.data }
  remove() { if (this.parentNode) this.parentNode.removeChild(this) }
}
export class FakeElement {
  constructor(tag) { this.tagName = tag.toUpperCase(); this.attrs = new Map(); this.childNodes = []; this.parentNode = null; this.listeners = {}; this.hidden = false; this.disabled = false }
  setAttribute(name, value) { this.attrs.set(name, String(value)) }
  getAttribute(name) { return this.attrs.has(name) ? this.attrs.get(name) : null }
  hasAttribute(name) { return this.attrs.has(name) }
  removeAttribute(name) { this.attrs.delete(name) }
  get attributes() { return [...this.attrs].map(([name, value]) => ({name, value})) }
  get id() { return this.getAttribute('id') || '' }
  get parentElement() { return this.parentNode }
  get className() { return this.getAttribute('class') || '' }
  set className(value) { this.setAttribute('class', value) }
  get classes() { return this.className.split(/\s+/).filter(Boolean) }
  addEventListener(type, listener) { (this.listeners[type] ||= []).push(listener) }
  click() { for (const listener of this.listeners.click || []) listener({currentTarget: this, preventDefault() {}}) }
  adopt(node) { const child = typeof node === 'string' ? new FakeText(node) : node; if (child.parentNode) child.parentNode.removeChild(child); child.parentNode = this; return child }
  append(...nodes) { for (const node of nodes) this.childNodes.push(this.adopt(node)) }
  prepend(...nodes) { this.childNodes.unshift(...nodes.map(node => this.adopt(node))) }
  after(...nodes) { const parent = this.parentNode; const at = parent.childNodes.indexOf(this) + 1; parent.childNodes.splice(at, 0, ...nodes.map(node => parent.adopt(node))) }
  removeChild(node) { const at = this.childNodes.indexOf(node); if (at >= 0) this.childNodes.splice(at, 1); node.parentNode = null; return node }
  replaceChild(next, old) { const child = this.adopt(next); this.childNodes[this.childNodes.indexOf(old)] = child; old.parentNode = null; return old }
  replaceWith(node) { this.parentNode.replaceChild(node, this) }
  replaceChildren(...nodes) { for (const child of [...this.childNodes]) this.removeChild(child); this.append(...nodes) }
  remove() { if (this.parentNode) this.parentNode.removeChild(this) }
  get lastChild() { return this.childNodes[this.childNodes.length - 1] || null }
  get textContent() { return this.childNodes.map(child => child.textContent).join('') }
  set textContent(text) { this.replaceChildren(String(text)) }
  isEqualNode(other) {
    if (!(other instanceof FakeElement) || other.tagName !== this.tagName || other.attrs.size !== this.attrs.size || other.childNodes.length !== this.childNodes.length) return false
    for (const [name, value] of this.attrs) if (other.getAttribute(name) !== value) return false
    return this.childNodes.every((child, i) => child.isEqualNode(other.childNodes[i]))
  }
  contains(node) { for (let at = node; at; at = at.parentNode) if (at === this) return true; return false }
  get isConnected() { let at = this; while (at.parentNode) at = at.parentNode; return at.tagName === 'BODY' }
  getClientRects() { return this.isConnected && !this.hidden ? [{}] : [] }
  focus() { if (this.ownerDocument) this.ownerDocument.activeElement = this }
  scrollIntoView() {}
  get descendants() { return this.childNodes.filter(child => child instanceof FakeElement).flatMap(child => [child, ...child.descendants]) }
  matches(part, scope) {
    if (part.scope) return this === scope
    return (!part.tag || part.tag === this.tagName) && part.classes.every(name => this.classes.includes(name)) &&
      part.attrs.every(([name, value]) => this.getAttribute(name) === value) && (!part.id || this.id === part.id) && (!part.enabled || !this.disabled)
  }
  querySelectorAll(selector) {
    const chain = steps(selector)
    const fits = (element, i) => {
      if (!element.matches(chain[i].part, this)) return false
      if (i === 0) return chain[0].part.scope || this.contains(element)
      if (chain[i].combinator === '>') return !!element.parentNode && fits(element.parentNode, i - 1)
      for (let at = element.parentNode; at; at = at.parentNode) if (fits(at, i - 1)) return true
      return false
    }
    return this.descendants.filter(element => fits(element, chain.length - 1))
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null }
  // What a reader sees: hidden elements and their text left out.
  get shownText() { return this.hidden ? '' : this.childNodes.map(child => (child instanceof FakeText ? child.data : child.shownText)).join('') }
}
export class FakeForm extends FakeElement {}

// The editor keys as the status route answers them, with no organization.
export const editorKey = extra => ({available: true, reason: '', revision: '', max_api_credit_items: 16, max_renewal_items: 0, max_batch_bytes: 4096,
  credentials: [], renewal_orphans: [], api_credit_orphans: [], held_api_credits: [],
  organizations: {available: true, reason: '', revision: '', max_items: 16, max_ops: 16, items: []}, ...extra})
