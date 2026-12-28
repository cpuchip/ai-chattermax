package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestComposeForwardsConfigEnv verifies that every runtime env var read by
// config.Load() is explicitly forwarded in docker-compose.yml under the
// chattermax service. Without an explicit entry, a variable set in Dokploy
// never reaches the container.
func TestComposeForwardsConfigEnv(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "config.go", nil, 0)
	if err != nil {
		t.Fatalf("parse config.go: %v", err)
	}

	// Collect env var names read inside Load() (buildDSN's PG* fallbacks are
	// only used when DATABASE_URL is unset, and docker-compose.yml sets DATABASE_URL).
	var readKeys []string
	seen := map[string]bool{}
	addKey := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			readKeys = append(readKeys, k)
		}
	}

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Load" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			var fnName string
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				fnName = fun.Name
			case *ast.SelectorExpr:
				if id, ok := fun.X.(*ast.Ident); ok && id.Name == "os" {
					fnName = "os." + fun.Sel.Name
				}
			}
			switch fnName {
			case "os.Getenv", "envOr", "envInt64", "envFirst":
				// For envFirst(primary, alias...), the primary key is what compose forwards.
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if val, err := strconv.Unquote(lit.Value); err == nil {
						addKey(val)
					}
				}
			}
			return true
		})
	}
	if len(readKeys) == 0 {
		t.Fatalf("found no env vars in config.Load()")
	}

	composePath := filepath.Join("..", "..", "docker-compose.yml")
	raw, err := os.ReadFile(composePath)
	if err != nil {
		t.Fatalf("read %s: %v", composePath, err)
	}

	// Parse the chattermax service's environment: block keys.
	composeKeys := parseChattermaxComposeEnvKeys(string(raw))
	if len(composeKeys) == 0 {
		t.Fatalf("found no chattermax environment keys in docker-compose.yml")
	}

	// Pre-existing optional env vars intentionally left out of docker-compose.yml
	// (COOKIE_SECURE is auto-derived from COOKIE_DOMAIN / HTTPS GOOGLE_REDIRECT_URL).
	preExistingOmitted := map[string]bool{
		"COOKIE_SECURE": true,
	}

	var missing []string
	for _, k := range readKeys {
		if preExistingOmitted[k] {
			continue
		}
		if !composeKeys[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("env var(s) read in internal/config/config.go but missing from docker-compose.yml chattermax.environment: %s", strings.Join(missing, ", "))
	}
}

var composeEnvKeyRe = regexp.MustCompile(`^\s{6}([A-Z][A-Z0-9_]*)\s*:`)

func parseChattermaxComposeEnvKeys(yaml string) map[string]bool {
	out := map[string]bool{}
	inChattermax := false
	inEnv := false
	for _, line := range strings.Split(yaml, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if strings.HasPrefix(trimmed, "  chattermax:") {
			inChattermax = true
			inEnv = false
			continue
		}
		if inChattermax && len(trimmed) > 2 && strings.HasPrefix(trimmed, "  ") && trimmed[2] != ' ' && !strings.HasPrefix(strings.TrimSpace(trimmed), "#") {
			break // next top-level service
		}
		if !inChattermax {
			continue
		}
		if strings.HasPrefix(trimmed, "    environment:") {
			inEnv = true
			continue
		}
		if inEnv && len(trimmed) > 4 && strings.HasPrefix(trimmed, "    ") && trimmed[4] != ' ' && !strings.HasPrefix(strings.TrimSpace(trimmed), "#") {
			inEnv = false
			continue
		}
		if inEnv {
			if m := composeEnvKeyRe.FindStringSubmatch(trimmed); m != nil {
				out[m[1]] = true
			}
		}
	}
	return out
}
