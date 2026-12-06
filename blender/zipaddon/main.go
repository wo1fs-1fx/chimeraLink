// Command zipaddon writes ChimeraLink's Blender add-on as a Blender extension zip
// (scripts/build.sh runs it): go run ./blender/zipaddon FILE
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"chimeralink/blender"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./blender/zipaddon FILE")
		os.Exit(2)
	}
	if err := write(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "zipaddon:", err)
		os.Exit(1)
	}
}

// write saves the zip at path, replacing it only once the new one is complete.
func write(path string) error {
	data, err := blender.Zip()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".zipaddon-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
