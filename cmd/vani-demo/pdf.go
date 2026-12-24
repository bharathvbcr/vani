package main

import (
	"bytes"
	"fmt"
	"strings"
)

// pdfLine is one line of a one-page document. Size 0 is a blank half line.
type pdfLine struct {
	Text   string
	Size   float64
	Bold   bool
	Indent float64
}

const (
	pdfWidth, pdfHeight = 612.0, 792.0
	pdfMargin           = 54.0
)

// makePDF draws lines on Letter pages in Helvetica. The stores check that a
// resume is a PDF and the app draws it, so an invented resume needs a real one;
// rkb and Chrome, which draw the owner's, are not part of a demo.
func makePDF(title string, lines []pdfLine) []byte {
	var pages []string
	var page strings.Builder
	y := pdfHeight - pdfMargin
	flush := func() {
		pages = append(pages, page.String())
		page.Reset()
		y = pdfHeight - pdfMargin
	}
	for _, l := range lines {
		if l.Size == 0 {
			y -= 6
			continue
		}
		font := "F1"
		if l.Bold {
			font = "F2"
		}
		for i, part := range wrap(l.Text, int((pdfWidth-2*pdfMargin-l.Indent)/(l.Size*0.5))) {
			if y < pdfMargin+l.Size {
				flush()
			}
			y -= l.Size * 1.35
			x := pdfMargin + l.Indent
			if i > 0 && strings.HasPrefix(l.Text, "\u2022 ") {
				x += l.Size * 0.6 // under the text, not the bullet
			}
			fmt.Fprintf(&page, "BT /%s %.1f Tf %.1f %.1f Td (%s) Tj ET\n", font, l.Size, x, y, pdfText(part))
		}
	}
	flush()

	var out bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	out.WriteString("%PDF-1.4\n")
	var kids []string
	for i := range pages {
		kids = append(kids, fmt.Sprintf("%d 0 R", 6+2*i))
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>")
	obj(fmt.Sprintf("<< /Title (%s) /Producer (vani-demo) >>", pdfText(title)))
	for i, p := range pages {
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.0f %.0f] /Resources << /Font << /F1 3 0 R /F2 4 0 R >> >> /Contents %d 0 R >>", pdfWidth, pdfHeight, 7+2*i))
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(p), p))
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R /Info 5 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return out.Bytes()
}

// pdfText is s as the inside of a PDF string in WinAnsi. A character the
// encoding lacks becomes a question mark.
func pdfText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '(' || r == ')' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r >= 32 && r < 127:
			b.WriteRune(r)
		case r == '\u2022':
			b.WriteString(`\225`)
		case r == '\u2013':
			b.WriteString(`\226`)
		case r == '\u2019':
			b.WriteString(`\222`)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

func wrap(s string, width int) []string {
	var out []string
	line := ""
	for _, w := range strings.Fields(s) {
		switch {
		case line == "":
			line = w
		case len(line)+1+len(w) > width:
			out = append(out, line)
			line = w
		default:
			line += " " + w
		}
	}
	return append(out, line)
}
