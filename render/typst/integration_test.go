// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package typst

import (
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const integrationTemplate = `
#let data = json("data.json")
#set text(font: data.font)
#context [#metadata((id: "article", page: here().page())) <atlas-block>]
#for (key, value) in data [#(key): #value #linebreak()]
#image("assets/mark.svg", width: 10pt)
#pagebreak()
A reference follows the last article.
#context [#metadata((page: here().page(),)) <atlas-end>]
`

func TestIntegration(t *testing.T) {
	binary, fonts := integrationPaths(t)
	if regexp.MustCompile(`#\s*(import|include)\s*"@`).MatchString(integrationTemplate) {
		t.Fatal("fixture imports a Typst package")
	}
	r := integrationRenderer(t, binary, fonts)
	args := []string{"fonts", "--font-path", fonts, "--ignore-system-fonts"}
	if r.embeddedFontFlag {
		args = append(args, "--ignore-embedded-fonts")
	}
	list := exec.CommandContext(t.Context(), binary, args...)
	list.Dir = t.TempDir()
	list.Env = []string{"HOME=" + list.Dir}
	listed, err := list.Output()
	font, _, _ := strings.Cut(string(listed), "\n")
	if err != nil || font == "" {
		t.Fatalf("Typst must find a font in ATLAS_TYPST_FONTS: %v", err)
	}
	input := Input{
		Template: []byte(integrationTemplate),
		Data: map[string]string{
			"title": `#panic("data is text")`, "author": "Atlas", "font": font, "status": "Draft",
		},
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
	for i := range 8 {
		second, err := r.Render(t.Context(), input)
		if err != nil || !bytes.Equal(first.PDF, second.PDF) {
			t.Fatalf("repeat render %d differs: %v", i+1, err)
		}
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

	t.Run("end label is required", func(t *testing.T) {
		input.Template = []byte(`#context [#metadata((id: "article", page: here().page())) <atlas-block>]`)
		if _, err := r.Render(t.Context(), input); err != ErrCompile {
			t.Errorf("missing end label error = %v, want %v", err, ErrCompile)
		}
	})
}

func integrationPaths(t *testing.T) (binary, fonts string) {
	t.Helper()
	binary = os.Getenv("ATLAS_TYPST_BINARY")
	fonts = os.Getenv("ATLAS_TYPST_FONTS")
	if binary == "" || fonts == "" {
		t.Skip("ATLAS_TYPST_BINARY and ATLAS_TYPST_FONTS are required")
	}
	return binary, fonts
}

func integrationRenderer(t *testing.T, binary, fonts string, opts ...Option) *Renderer {
	t.Helper()
	defaults := []Option{WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))), WithBinaryPath(binary), WithFontPath(fonts), WithTempDir(t.TempDir())}
	r, err := New(t.Context(), append(defaults, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Availability().Available {
		t.Fatalf("renderer unavailable: %+v", r.Availability())
	}
	return r
}
