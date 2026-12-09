package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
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
