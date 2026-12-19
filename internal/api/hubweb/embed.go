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

// Built reports whether the multi-route app was built into this binary: both the
// public landing page (index.html) and the dashboard entry (hub/index.html) must
// be present in the embedded dist.
func Built() bool {
	for _, name := range []string{"index.html", "hub/index.html"} {
		info, errStat := fs.Stat(site, name)
		if errStat != nil || info.IsDir() {
			return false
		}
	}
	return true
}
