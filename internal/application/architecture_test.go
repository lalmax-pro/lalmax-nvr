package application_test

import (
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestUseCasesDoNotImportInfrastructure(t *testing.T) {
	const application = "github.com/lalmax-pro/lalmax-nvr/internal/application/"
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if strings.HasPrefix(name, application) {
				continue
			}
			pkg, err := build.Default.Import(name, "", build.FindOnly)
			if err != nil || !pkg.Goroot {
				t.Errorf("%s imports %s: application code may only import the Go standard library or another application package", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
