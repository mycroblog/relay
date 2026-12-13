// SPDX-License-Identifier: AGPL-3.0-only

// Package schema holds the declared schema of the state database, one file per module and dialect
// (ADR-0003 §4). `relay schema apply` brings a database to it.
package schema

import (
	"embed"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Version is the version of the schema that this program declares. Raise it with every change of a .sql
// file. A program runs on a database of its own version and of the next one, whose changes it must survive
// (ADR-0003 §5).
const Version = 1

//go:embed */*.sql
var files embed.FS

// Dialects are the dialects that have a schema.
var Dialects = []string{"postgres", "sqlite"}

// DDL is the whole schema of a dialect: the modules' files in the order of their directory names.
func DDL(dialect string) string {
	if !slices.Contains(Dialects, dialect) {
		panic("schema: unknown dialect " + dialect)
	}
	dirs, err := fs.Glob(files, "*/"+dialect+".sql")
	if err != nil {
		panic(err) // the pattern is valid
	}
	slices.Sort(dirs)
	var b strings.Builder
	for _, p := range dirs {
		raw, err := files.ReadFile(p)
		if err != nil {
			panic(err) // embedded
		}
		b.WriteString("-- " + path.Dir(p) + "\n")
		b.Write(raw)
		b.WriteString("\n")
	}
	return b.String()
}
