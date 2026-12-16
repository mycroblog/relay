// SPDX-License-Identifier: AGPL-3.0-only

// Package archtest checks the direction of the dependencies (ADR-0001 §5, NFR-PORT-1): domain (pure
// decisions) ← app (procedures and ports) ← interface and adapter ← platform (assembly) ← cmd.
//
//   - domain imports the standard library, domain, and the libraries of pure functions in pure. A module's
//     domain imports no other module's domain but the shared kernel.
//   - app imports domain and app, and none of the SDKs of databases, brokers or clouds.
//   - interface imports app and domain, not adapter: an entrance does not know what stores the state.
//   - adapter imports app and domain, not interface.
//   - Only adapter, platform, the test helpers and the tools in test/ import the SDKs.
//   - Nothing outside test/ imports what is in it: the tools of testing never get into the relay.
package archtest

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/mycroblog/relay/"

type pkg struct {
	ImportPath string
	Imports    []string
	Standard   bool
}

// pure are libraries without input or output that domain may use: JSON-LD canonicalization for the linked data
// signatures (ADR-0005 §4), and Unicode normalization for hashtags (ADR-0008 §1).
var pure = []string{"github.com/piprate/json-gold/", "golang.org/x/text/"}

// sdks are the module paths that only adapters and the platform may import.
var sdks = []string{
	"github.com/jackc/", "modernc.org/sqlite", "github.com/mycroblog/schemycro", "github.com/nats-io/",
	"github.com/valkey-io/", "cloud.google.com/", "github.com/aws/", "google.golang.org/api",
	"go.opentelemetry.io/otel/sdk", "go.opentelemetry.io/otel/exporters",
}

// layer names the layer of a package of the module: domain, app, interface, adapter, platform, cmd, or other.
func layer(path string) (layer, mod string) {
	rest, ok := strings.CutPrefix(path, module)
	if !ok {
		return "", ""
	}
	parts := strings.Split(rest, "/")
	if parts[0] == "cmd" {
		return "cmd", ""
	}
	if parts[0] != "internal" || len(parts) < 2 {
		return "other", ""
	}
	if len(parts) > 2 {
		mod = parts[2]
	}
	return parts[1], mod
}

func TestDependencies(t *testing.T) {
	out, err := exec.Command("go", "list", "-json=ImportPath,Imports,Standard", "-deps", "../../...").Output()
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	std := map[string]bool{}
	var pkgs []pkg
	for dec.More() {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		std[p.ImportPath] = p.Standard
		if strings.HasPrefix(p.ImportPath, module) {
			pkgs = append(pkgs, p)
		}
	}
	isSDK := func(imp string) bool {
		return slices.ContainsFunc(sdks, func(s string) bool { return strings.HasPrefix(imp, s) })
	}
	for _, p := range pkgs {
		from, fromMod := layer(p.ImportPath)
		tool := strings.HasPrefix(p.ImportPath, module+"test/")
		helper := tool || strings.HasSuffix(p.ImportPath, "test") // dbtest and the like
		for _, imp := range p.Imports {
			to, toMod := layer(imp)
			bad := ""
			switch from {
			case "domain":
				switch {
				case std[imp]:
				case to == "domain" && (toMod == fromMod || toMod == "kernel"):
				case !strings.HasPrefix(imp, module) && slices.ContainsFunc(pure, func(s string) bool { return strings.HasPrefix(imp, s) }):
				default:
					bad = "domain imports only the standard library, pure libraries, its own module and the kernel"
				}
			case "app":
				switch {
				case to == "adapter", to == "interface", to == "platform", to == "cmd":
					bad = "app does not know adapters, entrances or the assembly"
				case isSDK(imp):
					bad = "app does not import SDKs"
				}
			case "interface":
				switch {
				case to == "adapter", to == "platform", to == "cmd":
					bad = "an entrance reaches state through app only"
				case isSDK(imp):
					bad = "an entrance does not import SDKs"
				}
			case "adapter":
				if to == "interface" || to == "platform" || to == "cmd" {
					bad = "an adapter does not know entrances or the assembly"
				}
			case "platform", "cmd", "archtest":
			case "other":
				if isSDK(imp) && !helper {
					bad = "only adapters and the platform import SDKs"
				}
			}
			if from != "adapter" && from != "platform" && from != "cmd" && !helper && bad == "" && isSDK(imp) {
				bad = "only adapters and the platform import SDKs"
			}
			if !tool && strings.HasPrefix(imp, module+"test/") {
				bad = "nothing but the tools of testing imports them"
			}
			if bad != "" {
				t.Errorf("%s imports %s: %s", p.ImportPath, imp, bad)
			}
		}
	}
}
