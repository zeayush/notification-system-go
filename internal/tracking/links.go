package tracking

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"io"
	"strings"

	xhtml "golang.org/x/net/html"
)

// RewriteLinks rewrites the href of every <a> whose value is an absolute
// http(s) URL, has no data-notrack attribute, and for which fn returns ok.
// Every other byte of the input is preserved.
//
// It uses the tokenizer, not html.Parse + html.Render: parse-and-render
// normalises the document (adds <tbody>, re-quotes attributes, moves
// elements), which breaks email-client markup such as Outlook conditional
// comments. Here the raw bytes of every token are copied through, and only
// the <a> start tags that change are re-serialised.
func RewriteLinks(htmlSrc string, fn func(href string) (string, bool)) (string, error) {
	z := xhtml.NewTokenizer(strings.NewReader(htmlSrc))
	var out strings.Builder
	out.Grow(len(htmlSrc) + len(htmlSrc)/4)
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return "", fmt.Errorf("rewrite links: %w", err)
			}
			out.Write(z.Raw()) // an unterminated tail ("<a hre") is kept as is
			return out.String(), nil
		}
		raw := z.Raw() // valid only until the next Next: use it now
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			out.Write(raw)
			continue
		}
		// Token lower-cases names and decodes entities (&amp; → &) in place, in
		// the buffer raw points into: copy raw first, or tags that are passed
		// through come out altered.
		raw = bytes.Clone(raw)
		tok := z.Token()
		if tok.Data != "a" {
			out.Write(raw)
			continue
		}
		rewritten, changed := rewriteAnchor(tok, fn)
		if !changed {
			out.Write(raw)
			continue
		}
		out.WriteString(rewritten)
	}
}

func rewriteAnchor(tok xhtml.Token, fn func(string) (string, bool)) (string, bool) {
	hrefAt := -1
	for i, a := range tok.Attr {
		switch {
		case a.Namespace != "":
		case a.Key == "data-notrack":
			return "", false
		case a.Key == "href":
			hrefAt = i
		}
	}
	if hrefAt < 0 || !trackable(tok.Attr[hrefAt].Val) {
		return "", false
	}
	to, ok := fn(tok.Attr[hrefAt].Val)
	if !ok {
		return "", false
	}
	tok.Attr[hrefAt].Val = to
	return startTag(tok), true
}

// trackable reports whether href is an absolute http(s) URL: not mailto:,
// tel:, an anchor, or a relative URL.
func trackable(href string) bool {
	h := strings.ToLower(strings.TrimSpace(href))
	return strings.HasPrefix(h, "http://") || strings.HasPrefix(h, "https://")
}

// startTag serialises a start tag with every attribute value double-quoted and
// escaped (& → &amp;), so query strings survive the round trip.
func startTag(tok xhtml.Token) string {
	var b bytes.Buffer
	b.WriteByte('<')
	b.WriteString(tok.Data)
	for _, a := range tok.Attr {
		b.WriteByte(' ')
		if a.Namespace != "" {
			b.WriteString(a.Namespace)
			b.WriteByte(':')
		}
		b.WriteString(a.Key)
		b.WriteString(`="`)
		b.WriteString(html.EscapeString(a.Val))
		b.WriteByte('"')
	}
	if tok.Type == xhtml.SelfClosingTagToken {
		b.WriteString("/")
	}
	b.WriteByte('>')
	return b.String()
}

// InjectPixel inserts <img src=pixelURL width="1" height="1" alt=""> before
// the last </body> (any case), or appends it if there is none.
func InjectPixel(htmlSrc, pixelURL string) string {
	img := `<img src="` + html.EscapeString(pixelURL) + `" width="1" height="1" alt="" style="display:block;border:0;">`
	if i := strings.LastIndex(strings.ToLower(htmlSrc), "</body"); i >= 0 {
		return htmlSrc[:i] + img + htmlSrc[i:]
	}
	return htmlSrc + img
}
