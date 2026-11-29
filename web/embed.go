// Package webassets embeds the keeper's templates and static files, so the
// keeper binary serves its screens without anything on disk.
package webassets

import (
	"embed"
	"io/fs"
)

//go:embed templates static
var files embed.FS

// Templates returns the page templates, rooted at web/templates.
func Templates() fs.FS { return sub("templates") }

// Static returns the files served under /static/, rooted at web/static.
func Static() fs.FS { return sub("static") }

// sub can only fail on an invalid path, and both paths are fixed by the
// embed directive above, so a failure is a build mistake worth a panic.
func sub(dir string) fs.FS {
	f, err := fs.Sub(files, dir)
	if err != nil {
		panic(err)
	}
	return f
}
