// Package converter converts Azure DevOps HTML rich text into Markdown without
// changing the technical meaning of the original content.
//
// The implementation is a small, purpose-built HTML tokenizer based on
// golang.org/x/net/html so that tables, code blocks, links, lists and entities
// survive the conversion. Nothing is summarised or reworded: text nodes are
// copied verbatim (entities decoded, whitespace normalised as HTML rendering
// would).
package converter

import (
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// LooksLikeHTML reports whether s contains HTML markup that should be
// converted. Plain text containing '<' without a tag is not converted.
func LooksLikeHTML(s string) bool {
	if s == "" || !strings.Contains(s, "<") {
		return false
	}
	tokens := html.NewTokenizer(strings.NewReader(s))
	for {
		tt := tokens.Next()
		switch tt {
		case html.ErrorToken:
			return false
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			switch atom.Lookup(name) {
			case atom.A, atom.B, atom.Br, atom.Div, atom.Em, atom.I, atom.Li, atom.Ol, atom.P,
				atom.Pre, atom.Span, atom.Strong, atom.Table, atom.Td, atom.Th, atom.Tr, atom.Ul,
				atom.U, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Img, atom.Code,
				atom.Blockquote, atom.Hr, atom.S, atom.Del, atom.Sub, atom.Sup, atom.Tbody, atom.Thead:
				return true
			}
		case html.TextToken:
			// Keep scanning.
		}
	}
}

// HTMLToMarkdown converts an HTML fragment into Markdown.
//
// The conversion is lossless with respect to text content: every text node is
// preserved (including Japanese and other Unicode text), and structure is
// mapped to the closest Markdown construct.
func HTMLToMarkdown(input string) string {
	if strings.TrimSpace(input) == "" {
		return ""
	}
	if !LooksLikeHTML(input) {
		return strings.TrimRight(input, "\n")
	}
	doc, err := html.Parse(strings.NewReader(input))
	if err != nil {
		return strings.TrimRight(input, "\n")
	}
	b := &mdBuilder{}
	b.walk(doc)
	return b.finish()
}

// mdBuilder accumulates Markdown.
type mdBuilder struct {
	sb strings.Builder
	// pendingNewlines tracks how many line breaks are owed before the next
	// inline content.
	pending int
	// atLineStart is true when nothing has been written on the current line.
	atLineStart bool
	// listStack holds the ordered state of nested lists.
	listStack []listLevel
	// quoteDepth is the number of nested blockquotes.
	quoteDepth int
	// inPre is >0 inside a <pre> block.
	inPre int
	// preLang holds the language of the current code block.
	preLang string
	// inTableCell suppresses block level breaks inside table cells.
	inTableCell int
	// linkStack holds open hyperlinks.
	linkStack []string
	// listItemHasContent is true when the current list item has text.
	listItemHasContent bool
	// itemContinuation is the prefix used to continue multi-line list items.
	itemContinuation string
}

type listLevel struct {
	ordered bool
	index   int
}

func (b *mdBuilder) walk(n *html.Node) {
	switch n.Type {
	case html.TextNode:
		b.text(n.Data)
		return
	case html.DocumentNode:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			b.walk(c)
		}
		return
	case html.ElementNode:
	default:
		return
	}

	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Head, atom.Title, atom.Noscript, atom.Template:
		return // never emit script/style content
	case atom.Br:
		if b.inTableCell > 0 {
			b.raw(" ")
		} else if b.inPre > 0 {
			b.raw("\n")
		} else {
			b.lineBreak(1)
		}
		return
	case atom.Hr:
		b.blockBreak(2)
		b.raw("---")
		b.blockBreak(2)
		return
	case atom.P, atom.Div, atom.Section, atom.Article, atom.Header, atom.Footer, atom.Main, atom.Nav, atom.Aside:
		b.blockBreak(2)
		b.children(n)
		b.blockBreak(2)
		return
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		level := int(n.Data[1] - '0')
		b.blockBreak(2)
		b.raw(strings.Repeat("#", level) + " ")
		b.children(n)
		b.blockBreak(2)
		return
	case atom.Strong, atom.B:
		b.inlineWrap(n, "**")
		return
	case atom.Em, atom.I, atom.Cite, atom.Var:
		b.inlineWrap(n, "*")
		return
	case atom.Code, atom.Kbd, atom.Samp, atom.Tt:
		if b.inPre == 0 {
			b.raw("`")
			b.children(n)
			b.raw("`")
			return
		}
		b.children(n)
		return
	case atom.Del, atom.S, atom.Strike:
		b.inlineWrap(n, "~~")
		return
	case atom.U:
		b.children(n)
		return
	case atom.Sub, atom.Sup:
		b.children(n)
		return
	case atom.Pre:
		b.codeBlock(n)
		return
	case atom.Blockquote:
		b.blockBreak(2)
		b.quoteDepth++
		b.blockBreak(1)
		b.children(n)
		b.quoteDepth--
		b.blockBreak(2)
		return
	case atom.Ul:
		b.list(n, false)
		return
	case atom.Ol:
		b.list(n, true)
		return
	case atom.Table:
		b.table(n)
		return
	case atom.A:
		b.link(n)
		return
	case atom.Img:
		alt, _ := attr(n, "alt")
		src, _ := attr(n, "src")
		if src == "" {
			return
		}
		b.raw("![" + escapeInlineText(alt) + "](" + escapeLinkTarget(src) + ")")
		return
	case atom.Span, atom.Font, atom.Label, atom.Small, atom.Mark, atom.Abbr, atom.Big,
		atom.Tbody, atom.Thead, atom.Tfoot, atom.Dl, atom.Dt, atom.Dd, atom.Figure,
		atom.Figcaption, atom.Body, atom.Html, atom.Form, atom.Fieldset, atom.Legend,
		atom.Button, atom.Select, atom.Option, atom.Textarea:
		b.children(n)
		return
	default:
		// Unknown element: keep its text.
		b.children(n)
		return
	}
}

func (b *mdBuilder) children(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.walk(c)
	}
}

const asciiSpace = " \t\n\r\f\v"

// inlineWrap renders children wrapped by an inline emphasis marker, keeping
// leading/trailing whitespace outside the markers ("<b> x </b>" => " **x** ").
func (b *mdBuilder) inlineWrap(n *html.Node, marker string) {
	sub := &mdBuilder{atLineStart: true}
	sub.children(n)
	content := sub.sb.String()
	// Only ASCII whitespace is trimmed: U+00A0 is significant content.
	trimmed := strings.Trim(content, asciiSpace)
	if trimmed == "" {
		b.raw(content)
		return
	}
	leading := content[:len(content)-len(strings.TrimLeft(content, asciiSpace))]
	trailing := content[len(strings.TrimRight(content, asciiSpace)):]
	b.raw(leading + marker + trimmed + marker + trailing)
}

// text emits a text node.
//
// Leading and trailing whitespace are significant in HTML (they separate
// inline elements), so they are emitted explicitly: pending line breaks are
// flushed before a leading space so that the space lands on the new line.
func (b *mdBuilder) text(s string) {
	if b.inPre > 0 {
		b.raw(s)
		return
	}
	collapsed := collapseWhitespace(s)
	if collapsed == "" {
		return
	}
	leading := strings.HasPrefix(collapsed, " ")
	trailing := strings.HasSuffix(collapsed, " ")
	core := strings.Trim(collapsed, " ")
	if core != "" && leading {
		b.flushPending()
		b.raw(" ")
	}
	if core != "" {
		b.raw(core)
	}
	if trailing {
		b.flushPending()
		b.raw(" ")
	}
}

func collapseWhitespace(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	space := false
	for _, r := range s {
		switch r {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			space = true
			continue
		case 0xA0: // non-breaking space is significant content
			if space {
				sb.WriteByte(' ')
			}
			space = false
			sb.WriteRune(' ')
			continue
		}
		if space {
			sb.WriteByte(' ')
		}
		space = false
		sb.WriteRune(r)
	}
	if space {
		sb.WriteByte(' ')
	}
	return sb.String()
}

// raw appends s, applying pending line breaks and block prefixes.
func (b *mdBuilder) raw(s string) {
	if s == "" {
		return
	}
	b.flushPending()
	if b.quoteDepth > 0 && b.atLineStart {
		b.sb.WriteString(strings.Repeat("> ", b.quoteDepth))
		b.atLineStart = false
	}
	b.sb.WriteString(s)
	b.atLineStart = strings.HasSuffix(s, "\n")
}

// rawLine writes s on its own line.
func (b *mdBuilder) rawLine(s string) {
	b.lineBreak(1)
	b.raw(s)
	b.lineBreak(1)
}

func (b *mdBuilder) flushPending() {
	if b.pending == 0 {
		return
	}
	cur := b.sb.String()
	// Do not start output with newlines: the document has no content yet.
	if cur == "" {
		b.pending = 0
		b.atLineStart = true
		return
	}
	existing := 0
	for existing < len(cur) && cur[len(cur)-1-existing] == '\n' {
		existing++
	}
	need := b.pending - existing
	if need > 0 {
		b.sb.WriteString(strings.Repeat("\n", need))
	}
	b.pending = 0
	b.atLineStart = true
}

func (b *mdBuilder) lineBreak(n int) {
	if n > b.pending {
		b.pending = n
	}
}

func (b *mdBuilder) blockBreak(n int) {
	if b.inTableCell > 0 {
		// Inside a table cell only a space is allowed.
		if n > 0 {
			b.raw(" ")
		}
		return
	}
	b.lineBreak(n)
}

func (b *mdBuilder) codeBlock(n *html.Node) {
	lang := ""
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && c.DataAtom == atom.Code {
			if cls, ok := attr(c, "class"); ok {
				for _, f := range strings.Fields(cls) {
					if strings.HasPrefix(f, "language-") {
						lang = strings.TrimPrefix(f, "language-")
					} else if strings.HasPrefix(f, "lang-") {
						lang = strings.TrimPrefix(f, "lang-")
					}
				}
			}
		}
	}
	// Extract the raw text of the code block (preserving whitespace).
	var text strings.Builder
	var collect func(*html.Node)
	collect = func(node *html.Node) {
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			switch c.Type {
			case html.TextNode:
				text.WriteString(c.Data)
			case html.ElementNode:
				if c.DataAtom == atom.Br {
					text.WriteString("\n")
					continue
				}
				collect(c)
			}
		}
	}
	collect(n)
	content := strings.ReplaceAll(text.String(), "\r\n", "\n")
	content = strings.Trim(content, "\n")
	if strings.TrimSpace(content) == "" {
		return
	}
	fence := "```"
	for strings.Contains(content, fence) {
		fence += "`"
	}
	b.blockBreak(2)
	b.raw(fence + lang)
	b.raw("\n")
	b.raw(content)
	b.raw("\n" + fence)
	b.blockBreak(2)
}

func (b *mdBuilder) list(n *html.Node, ordered bool) {
	b.blockBreak(2)
	b.listStack = append(b.listStack, listLevel{ordered: ordered})
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || c.DataAtom != atom.Li {
			continue
		}
		level := b.listStack[len(b.listStack)-1]
		b.lineBreak(1)
		var marker string
		if level.ordered {
			level.index++
			b.listStack[len(b.listStack)-1] = level
			marker = itoa(level.index) + ". "
		} else {
			marker = "- "
		}
		indent := strings.Repeat("  ", len(b.listStack)-1)
		b.raw(indent + marker)
		b.listItemHasContent = false
		for cc := c.FirstChild; cc != nil; cc = cc.NextSibling {
			if cc.Type == html.ElementNode && (cc.DataAtom == atom.Ul || cc.DataAtom == atom.Ol) {
				b.list(cc, cc.DataAtom == atom.Ol)
				continue
			}
			b.walk(cc)
		}
		b.lineBreak(1)
	}
	b.listStack = b.listStack[:len(b.listStack)-1]
	b.blockBreak(2)
}

func (b *mdBuilder) link(n *html.Node) {
	href, _ := attr(n, "href")
	var text strings.Builder
	sub := &mdBuilder{atLineStart: true}
	sub.children(n)
	text.WriteString(strings.TrimSpace(sub.sb.String()))
	label := text.String()
	if href == "" {
		b.raw(label)
		return
	}
	if label == "" {
		label = href
	}
	b.raw("[" + label + "](" + escapeLinkTarget(href) + ")")
}

func (b *mdBuilder) table(n *html.Node) {
	rows := tableRows(n)
	if len(rows) == 0 {
		b.children(n)
		return
	}
	// Determine the column count.
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return
	}
	b.blockBreak(2)
	for i, row := range rows {
		cells := make([]string, cols)
		for j := 0; j < cols; j++ {
			if j < len(row) {
				sub := &mdBuilder{atLineStart: true, inTableCell: 1}
				sub.walk(row[j])
				cells[j] = strings.Join(strings.Fields(sub.sb.String()), " ")
			}
		}
		b.raw("| " + strings.Join(cells, " | ") + " |")
		b.raw("\n")
		if i == 0 {
			sep := make([]string, cols)
			for j := range sep {
				sep[j] = "---"
			}
			b.raw("| " + strings.Join(sep, " | ") + " |")
			b.raw("\n")
		}
	}
	b.blockBreak(2)
}

func tableRows(n *html.Node) [][]*html.Node {
	var rows [][]*html.Node
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.DataAtom {
			case atom.Tr:
				var cells []*html.Node
				for cell := c.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type == html.ElementNode && (cell.DataAtom == atom.Td || cell.DataAtom == atom.Th) {
						cells = append(cells, cell)
					}
				}
				rows = append(rows, cells)
			case atom.Table, atom.Tbody, atom.Thead, atom.Tfoot:
				// Nested tables are flattened into their own rows.
				visit(c)
			}
		}
	}
	visit(n)
	return rows
}

func (b *mdBuilder) finish() string {
	s := b.sb.String()
	s = strings.ReplaceAll(s, "\r\n", "\n")
	// Normalise excessive blank lines to a single blank line.
	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	s = strings.Join(lines, "\n")
	return strings.TrimSpace(s)
}

func attr(n *html.Node, name string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val, true
		}
	}
	return "", false
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}

// escapeInlineText escapes characters that would break inline Markdown.
func escapeInlineText(s string) string {
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	return s
}

// escapeLinkTarget percent-free escaping: parentheses are escaped so that the
// link does not terminate early.
func escapeLinkTarget(s string) string {
	s = strings.ReplaceAll(s, " ", "%20")
	s = strings.ReplaceAll(s, "(", `\(`)
	s = strings.ReplaceAll(s, ")", `\)`)
	return s
}
