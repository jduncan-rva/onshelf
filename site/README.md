# OnShelf Public Site (`onshelf.cc`)

Independent, zero-build static website for OnShelf. Kept in its own nested Go module (`site/go.mod`) so the root `go ./...` module, `web/`, `web/embed.go`, and `make test` stay completely decoupled.

## Layout

```text
site/
├── go.mod                  # Nested stdlib-only Go module for sitecheck
├── deploy.sh               # Deploys site/public to Cloudflare Pages
├── upload-static.sh        # Uploads static media to the R2 bucket (see Static media)
├── tools/sitecheck/        # Static link, asset, CDN, and color checker
└── public/                 # Deploy output directory (serve directly)
    ├── favicon.svg         # Circular Shelf Seal mark (copied from web/public/favicon.svg)
    ├── assets/
    │   ├── site.css        # BRAND.md tokens, @font-face rules, shared vocabulary, docs layout
    │   ├── site.js         # Shared theme toggle, code copy buttons, scroll reveal, docs TOC/pager
    │   ├── landing.css     # Landing page layout, Bookstore Check stage, and tour styles
    │   ├── landing.js      # Landing page animations and interactive demos
    │   ├── docs-search.js  # Self-hosted docs search (loaded only by /docs/search/)
    │   └── fonts/          # Self-hosted latin variable .woff2 fonts + OFL-1.1 licenses
    ├── index.html          # Landing page (/)
    ├── install.sh          # One-line macOS & Linux installer (verifies SHA-256)
    ├── install.ps1         # One-line Windows PowerShell installer (verifies SHA-256)
    ├── docs/index.html     # Documentation hub (/docs/)
    ├── docs/{self-hosting,upgrading,cloud-hosting,reading,import-export,sso,integrations,ai,api,reference,troubleshooting,contributing}/index.html
    ├── docs/search/index.html  # Search (/docs/search/?q=term)
    ├── robots.txt          # Crawler directives + sitemap pointer
    ├── sitemap.xml         # Sitemap for landing and docs pages
    └── 404.html            # Not-found page
```

Static media (screenshots and other images) is not stored in this tree; it lives in the `onshelf-static` R2 bucket and is served from `https://static.onshelf.cc/`.

## Static media (R2)

Binary media must not be committed to git. Upload it to the `onshelf-static` R2 bucket with the helper and reference the printed URL:

```sh
site/upload-static.sh screenshots/ /path/to/catalog-light.png
# prints https://static.onshelf.cc/screenshots/catalog-light.png
```

- The first argument is the key prefix (safe path segments with a trailing slash); the remaining arguments are local files. File names may use only `[A-Za-z0-9._-]`. Supported types: png, jpg/jpeg, webp, gif, avif, svg, mp4, webm, woff2.
- Settings come from `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`, `R2_BUCKET`, `R2_PUBLIC_BASE_URL`, and `CLOUDFLARE_ACCOUNT_ID` environment variables. Any unset value is read from env-style lines in `$WEDGWOOD_SECRETS_DIR/onshelf-cloudflare` (default `/run/secrets`). Missing keys or files fail the run; credentials are never printed.
- Requires `curl` 7.75 or newer (SigV4 support); no other dependencies.
- Re-uploading the same key overwrites the object, so bump the file name when changing a published image.

Reference uploaded media from HTML by its `https://static.onshelf.cc/` URL. The `sitecheck` rule for this is listed under Check.

## Check

Run from `site/`:

```sh
cd site && test -z "$(gofmt -l .)" && go vet ./... && go test ./... && go run ./tools/sitecheck public
```

`sitecheck` walks every `.html`, `.htm`, and `.css` file under `site/public` and exits non-zero on:

- Broken internal `href`, `src`, `srcset`, `poster`, `@import`, or `url()` targets (directory links resolve to `index.html`; `#anchor` fragments must match an `id` in the target HTML file)
- External stylesheet, font, preconnect, `dns-prefetch`, `modulepreload`, or script requests (`http://`, `https://`, or protocol-relative `//`)
- External media (`img`/`source` `src` and `srcset`, `video` `poster`) that is not under `https://static.onshelf.cc/` (the only trusted media origin; see Static media (R2))
- Forbidden terms (case-insensitive `sadie`, `duncanfamily`, `/home/`, `wedgwood`) in any text file under the checked directory
- Forbidden pure black/white CSS colors (`#000`, `#000000`, `#fff`, `#ffffff`, `rgb(0, 0, 0)`, `rgb(255, 255, 255)`, `black`, `white`)

## Deploy (Cloudflare Pages)

- **Root / build command:** none (static output, no build step)
- **Build output directory:** `site/public`

The `.wedgwood` `site` environment (`https://onshelf.cc`, triggered by CI on `site/public/**` changes, bound only to the `onshelf-cloudflare` secret) runs `site/deploy.sh`. The script reads `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` lines from `$WEDGWOOD_SECRETS_DIR/onshelf-cloudflare` (default `/run/secrets`), fails if the file or either key is missing or empty, and runs `wrangler` from `PATH` (preinstalled in `stack-node`) with `pages deploy <dir> --project-name onshelf --branch main` and a temporary `XDG_CONFIG_HOME`.

Operator prerequisites:

1. Provision the `onshelf-cloudflare` secret as env-style lines (`CLOUDFLARE_API_TOKEN=...`, `CLOUDFLARE_ACCOUNT_ID=...`); the token needs Cloudflare Pages edit permission.
2. Attach `onshelf.cc` as a custom domain of the `onshelf` Pages project.

## Self-Hosted Fonts

Latin variable `.woff2` files from `@fontsource-variable/*` `5.3.1` (SIL Open Font License 1.1; license texts live alongside the fonts in `public/assets/fonts/`):

- `figtree-latin-wght-normal.woff2`, `figtree-latin-wght-italic.woff2` (`Figtree Variable`)
- `literata-latin-wght-normal.woff2`, `literata-latin-wght-italic.woff2` (`Literata Variable`)
- `jetbrains-mono-latin-wght-normal.woff2` (`JetBrains Mono Variable`)

## Shared CSS Vocabulary (`public/assets/site.css`)

Themes automatically follow `prefers-color-scheme` (`Rag Paper` light, `Midnight Cloth` dark) using the semantic tokens from `BRAND.md`.

- **Layout:** `.skip-link`, `.container`, `.container-narrow`, `.site-main`, `.site-section`, `.site-section-ruled`, `.grid-2`, `.grid-3`, `.stack-sm|md|lg`, `.cluster`, `.hairline-list`
- **Chrome:** `.site-header`, `.site-header-inner`, `.site-brand`, `.site-nav`, `.site-nav-link`, `.site-footer`, `.site-footer-inner`, `.site-footer-links`
- **Typography:** `.eyebrow`, `.page-title`, `.page-subtitle`, `.lead`, `.section-heading`, `.section-subtitle`, `.subsection-heading`, `.prose`, `.font-serif-editorial`, `.font-mono-meta`, `.tabular-nums`
- **Surface tiers:** `.panel` (tier 1 recessed), `.elevated` (tier 2 elevated; overlays & verdict hero only), `.code-block` (tier 1 mono `<pre>`). Never nest tier 1/tier 2 inside tier 1/tier 2.
- **Docs:** `.docs-layout`, `.docs-sidebar`, `.docs-main`, `.docs-search`, `.docs-search-input`, `.docs-nav`, `.docs-nav-link`, `.callout`, `.callout-warning`; `.prose` styles `h2`/`h3`, lists, `pre`, and tables. Every docs page has `<nav aria-label="Documentation">` (the search index source) and one `<article class="prose" id="content">`; `h2`/`h3` need stable `id`s to be searchable.
- **Controls & feedback:** `.btn-primary`, `.btn-secondary`, `.btn-quiet`, `.btn-destructive`, `.inline-link`, `.badge` (`.badge-pine|brass|reading|read|dnf|danger|neutral`), `.alert` (`.alert-info|warning|success|error`)
