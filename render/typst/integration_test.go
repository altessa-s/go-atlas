// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"
)

const integrationTemplate = `
#set text(font: "Libertinus Serif")
#let data = json("data.json")
#context [#metadata((id: "article", page: here().page())) <atlas-block>]
#data.title
#image("assets/mark.svg", width: 10pt)
#pagebreak()
A reference follows the last article.
#context [#metadata((page: here().page(),)) <atlas-end>]
`

func TestIntegration(t *testing.T) {
	binary := os.Getenv("ATLAS_TYPST_BINARY")
	if binary == "" {
		t.Skip("ATLAS_TYPST_BINARY is unset")
	}
	if regexp.MustCompile(`#\s*(import|include)\s*"@`).MatchString(integrationTemplate) {
		t.Fatal("fixture imports a Typst package")
	}
	fonts := t.TempDir()
	r := integrationRenderer(t, binary, fonts)
	input := Input{
		Template: []byte(integrationTemplate), Data: map[string]string{"title": `#panic("data is text")`},
		Assets:       map[string][]byte{"mark.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><rect width="10" height="10"/></svg>`)},
		CreationTime: time.Unix(1700000000, 0),
	}
	first, err := r.Render(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(first.PDF, []byte("%PDF-")) || first.PageCount != 2 ||
		!slices.Equal(first.Blocks, []BlockPage{{ID: "article", Page: 1}}) {
		t.Fatalf("invalid render result: %d bytes, %d pages, blocks %v", len(first.PDF), first.PageCount, first.Blocks)
	}
	second, err := r.Render(t.Context(), input)
	if err != nil || !bytes.Equal(first.PDF, second.PDF) {
		t.Fatalf("repeat render differs: %v", err)
	}

	limited := integrationRenderer(t, binary, fonts, WithMaxPages(1))
	if _, err := limited.Render(t.Context(), input); err != ErrTooManyPages {
		t.Errorf("page limit error = %v, want %v", err, ErrTooManyPages)
	}
	limited = integrationRenderer(t, binary, fonts, WithMaxPDFBytes(10))
	if _, err := limited.Render(t.Context(), input); err != ErrTooLarge {
		t.Errorf("byte limit error = %v, want %v", err, ErrTooLarge)
	}

	t.Run("cannot read outside root", func(t *testing.T) {
		parent := t.TempDir()
		if err := os.WriteFile(filepath.Join(parent, "outside.txt"), []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		confined := integrationRenderer(t, binary, fonts, WithTempDir(parent))
		input.Template = []byte(`#read("../outside.txt")` + integrationTemplate)
		if _, err := confined.Render(t.Context(), input); err != ErrCompile {
			t.Errorf("out-of-root access error = %v, want %v", err, ErrCompile)
		}
	})

	t.Run("package downloads are disabled", func(t *testing.T) {
		// A dynamic import of an existing registry package exercises the downloader.
		input.Template = []byte(`#let pkg = "@preview/" + "cetz:0.3.4"
#import pkg
` + integrationTemplate)
		if _, err := r.Render(t.Context(), input); err != ErrCompile {
			t.Errorf("package import error = %v, want %v", err, ErrCompile)
		}
	})

	t.Run("end label is required", func(t *testing.T) {
		input.Template = []byte(`#context [#metadata((id: "article", page: here().page())) <atlas-block>]`)
		if _, err := r.Render(t.Context(), input); err != ErrCompile {
			t.Errorf("missing end label error = %v, want %v", err, ErrCompile)
		}
	})
}

func integrationRenderer(t *testing.T, binary, fonts string, opts ...Option) *Renderer {
	t.Helper()
	defaults := []Option{WithBinaryPath(binary), WithFontPath(fonts), WithAllowEmbeddedFonts(), WithTempDir(t.TempDir())}
	r, err := New(t.Context(), append(defaults, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Availability().Available {
		t.Fatalf("renderer unavailable: %+v", r.Availability())
	}
	return r
}
