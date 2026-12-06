// Package blender carries ChimeraLink's Blender add-on (blender/chimeralink_render,
// docs/SPEC.md §9.10) and zips it as a Blender extension.
package blender

import (
	"archive/zip"
	"bytes"
	"embed"
	"io"
	"io/fs"
	"time"
)

// The add-on's files, named one by one: a pattern would leave out __init__.py (its
// name starts with "_") and could take in Python's __pycache__.
//
//go:embed chimeralink_render/blender_manifest.toml chimeralink_render/__init__.py chimeralink_render/cli.py
var files embed.FS

// ZipName is the add-on's file name next to the builds and in the download folder.
const ZipName = "chimeralink-blender.zip"

// Dir is the add-on's folder in this package's files.
const Dir = "chimeralink_render"

// zipTime is the time of every entry, so the same files always make the same zip.
var zipTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Files returns the add-on's files (blender_manifest.toml at the root).
func Files() fs.FS {
	sub, err := fs.Sub(files, Dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// WriteZip writes the add-on as a Blender extension zip: its files at the root of the
// zip in name order, with a fixed time and mode, so it comes out the same every time.
func WriteZip(w io.Writer) error {
	add := Files()
	names, err := fs.Glob(add, "*")
	if err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	for _, name := range names { // fs.Glob returns them sorted
		data, err := fs.ReadFile(add, name)
		if err != nil {
			return err
		}
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: zipTime}
		h.SetMode(0o644)
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := fw.Write(data); err != nil {
			return err
		}
	}
	return zw.Close()
}

// Zip returns the add-on's zip.
func Zip() ([]byte, error) {
	var buf bytes.Buffer
	if err := WriteZip(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
