package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func kinds(bs []Block) string {
	var out []string
	for _, b := range bs {
		out = append(out, b.Kind)
	}
	return strings.Join(out, " ")
}

func TestFormattingShowsEveryWord(t *testing.T) {
	doc := `# Title

A para with **bold**, ` + "`code`" + ` and [the plan](https://example.com/other).
Second line, see https://example.com/x.

3. third
7. seventh
- dash

| | Now | Then |
|---|:-:|--:|
| Cost | -5 | $500 |

` + "```sh approve-this-too\nrm -rf\n```"
	bs := blocks(doc)
	if got := kinds(bs); got != "heading para item item item table pre" {
		t.Errorf("blocks: %s", got)
	}
	shown := shownText(bs)
	for _, want := range []string{"https://example.com/other", "approve-this-too", "3.", "7.", "-5", "rm -rf"} {
		if !strings.Contains(shown, want) {
			t.Errorf("%q isn't on the page", want)
		}
	}
}

func TestOddMarkdownFallsBackRatherThanHidingWords(t *testing.T) {
	for _, text := range []string{
		"```\ncode\n``` also spend $500",
		"``` spend $500\nnever closed",
		"text\n```a\n```b\n```\nend",
		"[a](b) [c]( d ) ![x](y \"title\")",
		"| a | b |\n|---|---|\n| spend $500",
		"- - nested\n  * star\n1) one",
		"***x*** **a*b** `` ` `` #no-space\n#",
		"[ref]: https://example.com\n<!-- hidden? --> <b>tag</b>",
		"|---|\n|-|\n- |---|",
	} {
		bs := blocks(text)
		if visible(shownText(bs)) != visible(sourceText(text)) && bs[0].Kind != "plain" {
			t.Errorf("%q loses words: %+v", text, bs)
		}
		for _, w := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \n`*#|[]()-", r) }) {
			if !strings.Contains(shownText(bs), w) {
				t.Errorf("%q: %q isn't on the page", text, w)
			}
		}
	}
}

func FuzzFormattingShowsEveryWord(f *testing.F) {
	f.Add("# a\n```x\ny\n``` z\n1. b | c |\n|d|\n|-|\n[e](f)")
	f.Fuzz(func(t *testing.T, text string) {
		shown := shownText(blocks(text))
		for _, w := range strings.FieldsFunc(text, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
			if !strings.Contains(shown, w) {
				t.Errorf("%q isn't shown for %q", w, text)
			}
		}
	})
}

// The page is JavaScript, which these checks can't run. This at least pins down that it
// draws the checked blocks and handles every kind there is.
func TestThePageDrawsTheCheckedBlocks(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("web", "tickets.js"))
	must(t, err)
	page := string(b)
	if !strings.Contains(page, "drawBlocks(t.blocks)") {
		t.Error("the page doesn't draw the checked blocks")
	}
	for _, kind := range []string{"heading", "item", "pre", "table", "plain", "code", "bold", "link"} {
		if !strings.Contains(page, `"`+kind+`"`) {
			t.Errorf("the page doesn't know the kind %q", kind)
		}
	}
}
