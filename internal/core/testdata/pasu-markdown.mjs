// What a reply looks like once pasu-markdown.js has drawn it, and that nothing in a reply
// can become more than words, links and the elements the script makes itself.
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";

class Node {
  constructor(tag, text) { this.tag = tag; this.text = text; this.children = []; this.dataset = {}; }
  appendChild(node) {
    if (node.parent) node.parent.children.splice(node.parent.children.indexOf(node), 1);
    node.parent = this;
    this.children.push(node);
    return node;
  }
  get firstChild() { return this.children[0] || null; }
  set textContent(text) { this.children = []; if (text) this.appendChild(new Node("", String(text))); }
  get html() {
    if (!this.tag) return this.text.replace(/&/g, "&amp;").replace(/</g, "&lt;");
    const more = (this.className ? ` class=${this.className}` : "") + (this.href ? ` href=${this.href}` : "") + (this.start ? ` start=${this.start}` : "") + (this.checked ? " checked" : "") + (this.dataset.side ? ` side=${this.dataset.side}` : "");
    return `<${this.tag}${more}>` + this.children.map((c) => c.html).join("") + (["br", "hr", "input"].includes(this.tag) ? "" : `</${this.tag}>`);
  }
}
const context = {
  window: {},
  document: { createElement: (tag) => new Node(tag), createTextNode: (text) => new Node("", text) },
};
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), context);
const draw = (text) => context.window.PasuMarkdown.render(text).children.map((c) => c.html).join("");

const cases = [
  ["Plain words", "<p>Plain words</p>"],
  ["One\ntwo\n\nthree", "<p>One<br>two</p><p>three</p>"],
  ["**bold** *it* ***both*** ~~gone~~ `a*b`", "<p><strong>bold</strong> <em>it</em> <strong><em>both</em></strong> <del>gone</del> <code>a*b</code></p>"],
  ["snake_case_name 2*3*4 \\*as is\\* ** a **", "<p>snake_case_name 2*3*4 *as is* ** a **</p>"],
  ["# Head\ntext", "<h3>Head</h3><p>text</p>"],
  ["- a\n- b\n  1. c\n  2. d\n- e\n\nafter", "<ul><li>a</li><li>b<ol><li>c</li><li>d</li></ol></li><li>e</li></ul><p>after</p>"],
  ["3. c\n4. d", "<ol start=3><li>c</li><li>d</li></ol>"],
  ["- [x] done\n- [ ] not", "<ul><li class=pasu-md-tick><input checked>done</li><li class=pasu-md-tick><input>not</li></ul>"],
  ["> said\n> more\n\n---", "<blockquote><p>said<br>more</p></blockquote><hr>"],
  ["| A | B |\n|---|--:|\n| 1 | `x|y` |", "<div class=pasu-md-table><table><thead><tr><th>A</th><th side=end>B</th></tr></thead><tbody><tr><td>1</td><td side=end><code>x|y</code></td></tr></tbody></table></div>"],
  ["```js\nlet a = '<b>';\n```", "<div class=pasu-md-code><div class=pasu-md-code-bar><span>js</span><button>Copy</button></div><pre><code>let a = '&lt;b>';</code></pre></div>"],
  // A reply that is still arriving can end inside a block of code.
  ["```\nhalf", "<div class=pasu-md-code><div class=pasu-md-code-bar><span>Text</span><button>Copy</button></div><pre><code>half</code></pre></div>"],
  ["[Rule 74](https://a.example/x_(y)) and https://b.example/z.", "<p><a href=https://a.example/x_(y)>Rule 74</a> and <a href=https://b.example/z>https://b.example/z</a>.</p>"],
  // Nothing in a reply is read as HTML, and only web and mail addresses and this site's pages open.
  ["<script>x</script><img src=x onerror=y>", "<p>&lt;script>x&lt;/script>&lt;img src=x onerror=y></p>"],
  ["[a](javascript:alert(1)) [b](data:text/html,x) [c](//d.example)", "<p>[a](javascript:alert(1)) [b](data:text/html,x) [c](//d.example)</p>"],
  // Togavsu's own pages open too, as in a help answer, but never an address that does something.
  ["[Invoices](/billing/invoices) [AI](/admin?tab=ai) [a](/api/v1/me) [b](/logout) [c](/\\\\d.example)", "<p><a href=/billing/invoices>Invoices</a> <a href=/admin?tab=ai>AI</a> [a](/api/v1/me) [b](/logout) [c](/\\d.example)</p>"],
  // A picture isn't fetched: it is a link that a person can choose to open.
  ["![A chart](https://e.example/c.png)", "<p><a href=https://e.example/c.png>A chart</a></p>"],
];
for (const [text, want] of cases) assert.equal(draw(text), want, JSON.stringify(text));

const link = context.window.PasuMarkdown.render("https://b.example/").children[0].children[0];
assert.equal(link.target, "_blank");
assert.equal(link.rel, "noopener noreferrer");

// The longest message the server keeps is drawn at once, however it is written.
const start = Date.now();
for (const bit of ["*", "[", "`a", "**a ", "_a ", "> ", "- ", "| a ", "[a](", "~~"]) draw(bit.repeat(Math.floor(16000 / bit.length)));
const took = Date.now() - start;
assert.ok(took < 5000, "drawing awkward replies took " + took + " ms");
console.log("ok", cases.length, "replies in", took, "ms");
