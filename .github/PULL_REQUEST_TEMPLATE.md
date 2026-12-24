## Summary

## Verification
- [ ] `make fmt-check` and `make test-go` (if Go changed)
- [ ] `cd web && npm test && npm run build` (if `web/` changed)
- [ ] `cd site && go vet ./... && go test ./... && go run ./tools/sitecheck public` (if `site/` changed)
- [ ] Updated canonical docs (`DESIGN.md` / `UX.md` / `BRAND.md`) or `site/` guides if contract/UI behavior changed
