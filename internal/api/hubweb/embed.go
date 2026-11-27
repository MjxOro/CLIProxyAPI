// Package hubweb embeds the hub dashboard: the static export of the Next.js app in
// web/hub, which `bun run build` there writes into dist/. Without a build, dist holds only
// .gitkeep and Built reports false.
package hubweb

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var files embed.FS

// site is dist/ as the root. fs.Sub fails only for an invalid path, and "dist" is valid.
var site, _ = fs.Sub(files, "dist")

// FS returns the exported site rooted at dist/.
func FS() fs.FS { return site }

// Built reports whether the dashboard was built into this binary.
func Built() bool {
	_, errStat := fs.Stat(site, "index.html")
	return errStat == nil
}
