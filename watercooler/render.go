package main

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Proposals are written in Markdown and shown formatted. Formatting must never hide
// words, because an approval covers all of them. So blocks checks its own output, and
// falls back to the plain text if anything would go missing.

type Span struct {
	Kind string `json:"kind"` // text, code, bold or link
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}

type Block struct {
	Kind  string     `json:"kind"` // heading, para, item, pre, table or plain
	Level int        `json:"level,omitempty"`
	Mark  string     `json:"mark,omitempty"` // a list item's own number, or the label on a code block
	Spans []Span     `json:"spans,omitempty"`
	Rows  [][][]Span `json:"rows,omitempty"`
}

var (
	headingLine = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	itemLine    = regexp.MustCompile(`^\s*(?:[-*]|(\d+)\.)\s+(.*)$`)
	tableLine   = regexp.MustCompile(`^\s*\|.*\|\s*$`)
	tableRule   = regexp.MustCompile(`^\s*\|(\s*:?-+:?\s*\|)+\s*$`)
	inlineMark  = regexp.MustCompile("`([^`]+)`" + `|\*\*([^*]+)\*\*|\[([^\]]+)\]\(([^)\s]+)\)|(https?://[^\s<>"'` + "`" + `]+[^\s<>"'` + "`" + `.,;:!?)\]])`)
)

func blocks(text string) []Block {
	out := format(text)
	if visible(shownText(out)) != visible(sourceText(text)) {
		return []Block{{Kind: "plain", Spans: []Span{{Kind: "text", Text: text}}}}
	}
	return out
}

func format(text string) []Block {
	var out []Block
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); {
		l := lines[i]
		switch {
		case strings.TrimSpace(l) == "":
			i++
		case strings.HasPrefix(l, "```"):
			b := Block{Kind: "pre", Mark: strings.TrimSpace(l[3:])}
			var code []string
			for i++; i < len(lines) && lines[i] != "```"; i++ {
				code = append(code, lines[i])
			}
			i++
			b.Spans = []Span{{Kind: "text", Text: strings.Join(code, "\n")}}
			out = append(out, b)
		case headingLine.MatchString(l):
			m := headingLine.FindStringSubmatch(l)
			out = append(out, Block{Kind: "heading", Level: len(m[1]), Spans: spans(m[2])})
			i++
		case itemLine.MatchString(l):
			m := itemLine.FindStringSubmatch(l)
			b := Block{Kind: "item", Spans: spans(m[2])}
			if m[1] != "" {
				b.Mark = m[1] + "."
			}
			out = append(out, b)
			i++
		case tableLine.MatchString(l):
			b := Block{Kind: "table"}
			for ; i < len(lines) && tableLine.MatchString(lines[i]); i++ {
				if tableRule.MatchString(lines[i]) {
					continue
				}
				var row [][]Span
				for _, c := range strings.Split(strings.Trim(strings.TrimSpace(lines[i]), "|"), "|") {
					row = append(row, spans(strings.TrimSpace(c)))
				}
				b.Rows = append(b.Rows, row)
			}
			out = append(out, b)
		default:
			para := []string{l}
			for i++; i < len(lines) && isPara(lines[i]); i++ {
				para = append(para, lines[i])
			}
			out = append(out, Block{Kind: "para", Spans: spans(strings.Join(para, " "))})
		}
	}
	return out
}

func isPara(l string) bool {
	return strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "```") && !headingLine.MatchString(l) && !itemLine.MatchString(l) && !tableLine.MatchString(l)
}

func spans(s string) []Span {
	out := []Span{}
	add := func(kind, text, url string) {
		if text != "" {
			out = append(out, Span{kind, text, url})
		}
	}
	at := 0
	for _, m := range inlineMark.FindAllStringSubmatchIndex(s, -1) {
		add("text", s[at:m[0]], "")
		group := func(n int) string { return s[m[2*n]:m[2*n+1]] }
		switch {
		case m[2] >= 0:
			add("code", group(1), "")
		case m[4] >= 0:
			add("bold", group(2), "")
		case m[6] >= 0:
			// The address is shown beside the words, so a link can't say one place and mean another.
			add("text", group(3)+" (", "")
			add("link", group(4), group(4))
			add("text", ")", "")
		default:
			add("link", group(5), group(5))
		}
		at = m[1]
	}
	add("text", s[at:], "")
	return out
}

// shownText is every word the page puts on screen, in order.
func shownText(bs []Block) string {
	var sb strings.Builder
	put := func(ss []Span) {
		for _, s := range ss {
			sb.WriteString(s.Text)
		}
	}
	for _, b := range bs {
		sb.WriteString(b.Mark)
		put(b.Spans)
		for _, r := range b.Rows {
			for _, c := range r {
				put(c)
			}
		}
	}
	return sb.String()
}

// sourceText drops the only things the formatting may replace: table rules, and the
// dash or star in front of a list item.
func sourceText(text string) string {
	var sb strings.Builder
	code := false
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "```") && (!code || l == "```") {
			code = !code
			sb.WriteString(l)
			continue
		}
		if m := itemLine.FindStringSubmatch(l); m != nil && !code && m[1] == "" {
			l = m[2]
		}
		if code || !tableRule.MatchString(l) {
			sb.WriteString(l)
		}
	}
	return sb.String()
}

// visible leaves out white space and Markdown's own marks, which formatting may drop.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("#*|`[]()", r) {
			return -1
		}
		return r
	}, s)
}

// hiddenRune finds a character that can't be seen or that reorders the text around it.
func hiddenRune(s string) (string, bool) {
	rs := []rune(s)
	for i, r := range rs {
		joinsEmoji := r == 0x200D && i > 0 && i < len(rs)-1 && rs[i-1] > 0x2000 && rs[i+1] > 0x2000
		switch {
		case r == '\n', r == '\t', r == ' ', r == 0xFE0F, r == 0xA0, joinsEmoji:
		case !unicode.IsGraphic(r), // control, format, unassigned and private characters
			unicode.Is(unicode.Variation_Selector, r),
			unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r),
			r == 0x2800: // a blank braille cell
			return "U+" + strings.ToUpper(strconv.FormatInt(int64(r), 16)), true
		}
	}
	return "", false
}
