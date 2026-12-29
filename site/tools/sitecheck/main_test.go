package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckSite(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		files     map[string]string
		wantCount int
		wantParts []string
	}{
		{
			name: "clean site with local fonts, directory links, anchors, and external links",
			files: map[string]string{
				"index.html": `<!doctype html>
<html>
<head>
  <link rel="icon" href="/favicon.svg">
  <link rel="stylesheet" href="/assets/site.css">
  <link rel="canonical" href="https://onshelf.cc/">
</head>
<body>
  <a href="/docs/">Docs</a>
  <a href="/docs">Docs no slash</a>
  <a href="/docs/#start">Start</a>
  <a href="#features">Features</a>
  <a href="https://github.com/jduncan-rva/onshelf">GitHub</a>
  <a href="mailto:hello@onshelf.cc">Email</a>
  <section id="features"><img src="/favicon.svg" alt="seal"></section>
  <script>if (1 < 2) { console.log("ok"); }</script>
</body>
</html>`,
				"docs/index.html": `<!doctype html><html><body><h1 id="start">Start</h1><a href="/">Home</a></body></html>`,
				"favicon.svg":     `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
				"assets/site.css": `
/* Never use #000, #fff, black, or white here. */
@font-face {
  font-family: "Figtree Variable";
  src: url("./fonts/figtree.woff2") format("woff2");
}
body {
  background: oklch(0.982 0.006 84);
  color: oklch(0.280 0.016 140);
  white-space: nowrap;
}
.tag {
  background: url("data:image/svg+xml,<svg></svg>");
  color: #1d5441;
  border-color: #000123;
}`,
				"assets/fonts/figtree.woff2": "woff2",
			},
			wantCount: 0,
		},
		{
			name: "flags broken internal href, src, directory index, anchor, and traversal",
			files: map[string]string{
				"index.html": `<!doctype html>
<html><body>
  <a href="/missing.html">Missing</a>
  <img src="/assets/nope.png" alt="">
  <a href="/empty/">Empty dir</a>
  <a href="#absent">Anchor</a>
  <a href="../secret.txt">Escape</a>
</body></html>`,
				"empty/note.txt": "no index.html here",
			},
			wantCount: 5,
			wantParts: []string{
				"broken internal target: /missing.html",
				"broken internal target: /assets/nope.png",
				"broken internal target: /empty/",
				"broken internal anchor: #absent",
				"internal target escapes site root: ../secret.txt",
			},
		},
		{
			name: "flags broken local CSS url() font reference",
			files: map[string]string{
				"assets/site.css": `@font-face { src: url("./fonts/missing.woff2") format("woff2"); }`,
			},
			wantCount: 1,
			wantParts: []string{"broken internal target: ./fonts/missing.woff2"},
		},
		{
			name: "flags external stylesheet, font preload, preconnect, and script requests",
			files: map[string]string{
				"index.html": `<!doctype html>
<html><head>
  <link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Literata">
  <link rel="preload" as="font" href="https://fonts.gstatic.com/s/literata.woff2">
  <link rel="preconnect" href="https://fonts.googleapis.com">
  <script src="//cdn.example.com/app.js"></script>
</head><body></body></html>`,
			},
			wantCount: 4,
			wantParts: []string{
				"fonts.googleapis.com/css2",
				"fonts.gstatic.com/s/literata.woff2",
				"https://fonts.googleapis.com\n",
				"cdn.example.com/app.js",
			},
		},
		{
			name: "flags external CSS @import and @font-face url()",
			files: map[string]string{
				"assets/site.css": `
@import "https://fonts.googleapis.com/css2?family=Figtree";
@import url("https://cdn.example.com/reset.css");
@font-face { src: url("https://fonts.gstatic.com/s/figtree.woff2"); }`,
			},
			wantCount: 3,
			wantParts: []string{
				"external CSS @import: https://fonts.googleapis.com/css2?family=Figtree",
				"external CSS url(): https://cdn.example.com/reset.css",
				"external CSS url(): https://fonts.gstatic.com/s/figtree.woff2",
			},
		},
		{
			name: "flags pure black and white colors across CSS, style blocks, and inline styles",
			files: map[string]string{
				"assets/site.css": `
.a { color: #000; }
.b { background-color: #FFFFFF; }
.c { color: #000000; }
.d { background: #fff; }
.e { color: rgb(0, 0, 0); }
.f { background: rgba(255, 255, 255, 0.9); }
.g { color: black; }
@media (min-width: 600px) {
  .h { border-color: white; }
}`,
				"index.html": `<!doctype html>
<html>
<head><style>.x { color: #000; }</style></head>
<body><p style="background: #fff">Hi</p></body>
</html>`,
			},
			wantCount: 10,
			wantParts: []string{
				"#000",
				"#FFFFFF",
				"#000000",
				"#fff",
				"rgb(0, 0, 0)",
				"rgba(255, 255, 255, 0.9)",
				"black",
				"white",
			},
		},
		{
			name: "allows trusted static.onshelf.cc media and flags other external media",
			files: map[string]string{
				"index.html": `<!doctype html>
<html><body>
  <img src="https://static.onshelf.cc/screenshots/catalog-light.png" alt="">
  <picture>
    <source srcset="https://static.onshelf.cc/screenshots/catalog-dark.png 2x, https://static.onshelf.cc/screenshots/catalog-light.png 1x" media="(prefers-color-scheme: dark)">
  </picture>
  <img src="https://cdn.example.com/x.png" alt="">
  <img src="http://static.onshelf.cc/screenshots/a.png" alt="">
  <img src="https://static.onshelf.cc.evil.com/a.png" alt="">
  <img srcset="https://static.onshelf.cc/a.png 1x, https://cdn.example.com/y.png 2x" alt="">
  <video src="https://cdn.example.com/v.mp4" poster="https://static.onshelf.cc/p.png"></video>
  <a href="https://github.com/jduncan-rva/onshelf">GitHub</a>
</body></html>`,
			},
			wantCount: 5,
			wantParts: []string{
				"external media request in <img>: https://cdn.example.com/x.png",
				"external media request in <img>: http://static.onshelf.cc/screenshots/a.png",
				"external media request in <img>: https://static.onshelf.cc.evil.com/a.png",
				"external media request in <img>: https://cdn.example.com/y.png",
				"external media request in <video>: https://cdn.example.com/v.mp4",
			},
		},
		{
			name: "rejects static.onshelf.cc for non-media script, link, and CSS loads while allowing HTML media",
			files: map[string]string{
				"index.html": `<!doctype html>
<html>
<head>
  <link rel="stylesheet" href="https://static.onshelf.cc/site.css">
  <link rel="preload" as="font" href="https://static.onshelf.cc/fonts/figtree.woff2">
  <link rel="preconnect" href="https://static.onshelf.cc/">
  <script src="https://static.onshelf.cc/app.js"></script>
</head>
<body>
  <img src="https://static.onshelf.cc/screenshots/catalog-light.png" alt="">
  <picture>
    <source srcset="https://static.onshelf.cc/screenshots/catalog-dark.png 2x">
  </picture>
  <video poster="https://static.onshelf.cc/screenshots/poster.png"></video>
</body>
</html>`,
				"assets/site.css": `
@import "https://static.onshelf.cc/import.css";
@import url("https://static.onshelf.cc/reset.css");
@font-face { src: url("https://static.onshelf.cc/fonts/literata.woff2"); }
.hero { background-image: url("https://static.onshelf.cc/screenshots/bg.png"); }`,
			},
			wantCount: 8,
			wantParts: []string{
				"external resource request in <link>: https://static.onshelf.cc/site.css",
				"external resource request in <link>: https://static.onshelf.cc/fonts/figtree.woff2",
				"external resource request in <link>: https://static.onshelf.cc/",
				"external script request in <script>: https://static.onshelf.cc/app.js",
				"external CSS @import: https://static.onshelf.cc/import.css",
				"external CSS url(): https://static.onshelf.cc/reset.css",
				"external CSS url(): https://static.onshelf.cc/fonts/literata.woff2",
				"external CSS url(): https://static.onshelf.cc/screenshots/bg.png",
			},
		},
		{
			name: "flags external video src and audio source media",
			files: map[string]string{
				"index.html": `<!doctype html>
<html><body>
  <video src="https://cdn.example.com/v.mp4"></video>
  <audio><source src="https://cdn.example.com/a.mp3"></audio>
</body></html>`,
			},
			wantCount: 2,
			wantParts: []string{
				"external media request in <video>: https://cdn.example.com/v.mp4",
				"external media request in <source>: https://cdn.example.com/a.mp3",
			},
		},
		{
			name: "flags forbidden terms in HTML, JS, and CSS but skips binary files",
			files: map[string]string{
				"index.html":       `<p>Ask SADIE</p>`,
				"assets/app.js":    `fetch("/home/user/x"); // DuncanFamily`,
				"assets/site.css":  `/* Wedgwood */ body { color: #123456; }`,
				"assets/bin.woff2": "wedgwood\x00binary",
			},
			wantCount: 4,
			wantParts: []string{
				`index.html: forbidden term "sadie"`,
				`assets/app.js: forbidden term "/home/"`,
				`assets/app.js: forbidden term "duncanfamily"`,
				`assets/site.css: forbidden term "wedgwood"`,
			},
		},
		{
			name: "flags pure black and white before nested rules and at-rules without selector false positives",
			files: map[string]string{
				"assets/site.css": `
.card {
  color: #000;
  &:hover {
    background: oklch(0.982 0.006 84);
  }
  @media (min-width: 600px) {
    border-color: #fff;
    &:not(.white) {
      outline-color: oklch(0.280 0.016 140);
    }
  }
  background: black;
}
.trailing {
  color: oklch(0.5 0.1 200);
  &:focus { outline-color: white }
}
@supports (color: white) {
  .pill:is(:hover, .black) {
    color: #123456;
  }
}
@media (min-width: 600px) {
  .item:hover {
    color: #123456;
  }
}`,
			},
			wantCount: 4,
			wantParts: []string{
				"#000",
				"#fff",
				"black",
				"white",
			},
		},
		{
			name: "bare less-than with quotes in HTML text does not skip later checks",
			files: map[string]string{
				"index.html": `<!doctype html>
<html><body>
  <p>Requires curl < 8 and doesn't fail</p>
  <p>Also x < "y" and <= 'z'</p>
  <p>And x<y and isn't closed</p>
  <script src="https://cdn.example.com/app.js"></script>
  <a href="/missing" title="1 > 0">Broken</a>
  <div id="after" style="color: #fff">Hi</div>
  <a href="#after">Valid anchor</a>
  <a href="#absent">Broken anchor</a>
  <img src="https://cdn.example.com/x.png" alt="">
</body></html>`,
			},
			wantCount: 5,
			wantParts: []string{
				"external script request in <script>: https://cdn.example.com/app.js",
				"broken internal target: /missing",
				"forbidden pure black/white color in CSS: #fff",
				"broken internal anchor: #absent",
				"external media request in <img>: https://cdn.example.com/x.png",
			},
		},
		{
			name: "preserves trailing slash on unquoted attributes while parsing self-closing tags",
			files: map[string]string{
				"favicon.svg": `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
				"index.html": `<!doctype html>
<html><body>
  <a href=/>Home</a>
  <img src=/favicon.svg/>
  <img src=/favicon.svg alt="ok"/>
  <img src="/favicon.svg"/>
  <img src="/favicon.svg" />
  <br/>
</body></html>`,
			},
			wantCount: 1,
			wantParts: []string{
				"broken internal target: /favicon.svg/",
			},
		},
		{
			name: "flags broken unquoted root link when index.html is missing",
			files: map[string]string{
				"docs/index.html": `<!doctype html><html><body><a href=/>Home</a></body></html>`,
			},
			wantCount: 1,
			wantParts: []string{
				"broken internal target: /",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for rel, content := range tc.files {
				full := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", rel, err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatalf("write %s: %v", rel, err)
				}
			}

			res, err := checkSite(dir)
			if err != nil {
				t.Fatalf("checkSite returned error: %v", err)
			}
			if len(res.findings) != tc.wantCount {
				t.Fatalf("got %d findings, want %d:\n%v", len(res.findings), tc.wantCount, res.findings)
			}

			var joined strings.Builder
			for _, f := range res.findings {
				joined.WriteString(f.file + ": " + f.msg + "\n")
			}
			got := joined.String()
			for _, part := range tc.wantParts {
				if !strings.Contains(got, part) {
					t.Errorf("expected finding containing %q in:\n%s", part, got)
				}
			}
		})
	}
}
