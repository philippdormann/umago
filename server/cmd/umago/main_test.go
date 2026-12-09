package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"

	"github.com/philippdormann/umago/server/internal/config"
	"github.com/philippdormann/umago/server/internal/events"
)

// TestEnrichmentWired guards the production wiring in run(): the event
// writer enriches queued hits (user-agent parsing, bot dropping, GeoIP)
// only when its Enrich hook is set, and run() is the only place that connects
// it to the API server. Losing that one assignment silently disables
// enrichment in the real binary while the API tests — which wire the hook
// manually — keep passing, so this asserts on the main.go source itself.
func TestEnrichmentWired(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var enrichPos, startPos token.Pos
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Enrich" || i >= len(n.Rhs) {
					continue
				}
				if rhs, ok := n.Rhs[i].(*ast.SelectorExpr); ok && rhs.Sel.Name == "EnrichBatch" {
					enrichPos = n.Pos()
				}
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Start" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "writer" && startPos == token.NoPos {
					startPos = n.Pos()
				}
			}
		}
		return true
	})
	if enrichPos == token.NoPos {
		t.Fatal("main.go never assigns writer.Enrich = srv.EnrichBatch; ingest enrichment would never run in the real binary")
	}
	if startPos != token.NoPos && enrichPos > startPos {
		t.Fatal("writer.Enrich must be assigned before writer.Start: the flush loop reads it without synchronization")
	}
}

// TestPropsOptionsWiring guards the regression where UMAGO_PROPS_MAX_BYTES
// and UMAGO_PROPS_ALLOWED_KEYS were parsed into cfg but never reached
// Server.PropsOptions (and, via the copy in run, the imports service), so
// they gated nothing in production.
func TestPropsOptionsWiring(t *testing.T) {
	cfg := config.Config{PropsMaxBytes: 128, PropsAllowedKeys: []string{"plan", "meta.src"}}
	got := propsOptions(cfg)
	want := events.PropsOptions{MaxBytes: 128, AllowedKeys: []string{"plan", "meta.src"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("propsOptions: got %+v, want %+v", got, want)
	}

	// The wired options must actually gate: disallowed keys are dropped
	// and an oversized payload is dropped whole.
	filtered := events.ParseProps([]byte(`{"plan":"pro","secret":"hunter2","meta":{"src":"ad","secret":"x"}}`), got)
	if filtered["plan"] != "pro" {
		t.Fatalf("plan should be kept: %v", filtered)
	}
	if _, ok := filtered["secret"]; ok {
		t.Fatalf("secret should be filtered out: %v", filtered)
	}
	if meta, ok := filtered["meta"].(map[string]any); !ok || meta["src"] != "ad" {
		t.Fatalf("meta.src should be kept: %v", filtered)
	} else if _, ok := meta["secret"]; ok {
		t.Fatalf("meta.secret should be filtered out: %v", filtered)
	}
	big := []byte(`{"plan":"` + strings.Repeat("x", 200) + `"}`)
	if events.ParseProps(big, got) != nil {
		t.Fatal("oversized props should be dropped whole")
	}

	// Unset config stays the zero value, which ParseProps treats as the
	// package defaults (8 KiB cap, every key allowed).
	if def := propsOptions(config.Config{}); def.MaxBytes != 0 || def.AllowedKeys != nil {
		t.Fatalf("zero config should give zero options, got %+v", def)
	}
}
