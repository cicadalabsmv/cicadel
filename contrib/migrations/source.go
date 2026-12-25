package migrations

import (
	"io/fs"
	"os"
	"path/filepath"
)

func readSourceDir(d Definition) ([]fs.DirEntry, error) {
	if d.Source != nil {
		return fs.ReadDir(d.Source, ".")
	}
	return os.ReadDir(d.Directory)
}
func readSourceFile(d Definition, name string) ([]byte, error) {
	if d.Source != nil {
		return fs.ReadFile(d.Source, name)
	}
	return os.ReadFile(filepath.Join(d.Directory, name))
}
