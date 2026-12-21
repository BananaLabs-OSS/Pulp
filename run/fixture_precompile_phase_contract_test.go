package run

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Compilation belongs to setup; the existing runtime timeout remains unchanged.
// Reject a future edit that silently puts cold builds back under that deadline.
func TestFixturePreparationPrecedesRuntimeDeadline(t *testing.T) {
	cases := []struct{ file, test, prepare string }{
		{"evolution_app_integration_test.go", "TestEvolutionApplicationDispatchesRealLuaRoute", "prepareEvolutionHostedApplication"},
		{"evolution_app_integration_test.go", "TestEvolutionApplicationMonolithCompatibility", "prepareEvolutionHostedApplication"},
		{"pulp_lua_owner_success_parity_20260725_test.go", "TestPulpLuaOwnerSuccessfulParity20260725", "prepareEvolutionHostedApplication"},
		{"pulp_three_app_resolver_appcall_20260725_test.go", "TestPulpThreeApplicationResolverAppCall20260725", "prepareEvolutionHostedApplication"},
		{"sessions_bananauth_auth_parity_integration_test.go", "TestSessionsBananauthHumanAuthOwnerParity", "sessionsBananauthPrepareOwners"},
		{"sessions_bananauth_auth_parity_integration_test.go", "TestSessionsBananauthHumanAuthLuaAdapterParity", "sessionsBananauthPrepareOwners"},
	}
	for _, item := range cases {
		t.Run(item.test, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), item.file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			var body *ast.BlockStmt
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == item.test {
					body = fn.Body
				}
			}
			if body == nil {
				t.Fatal("fixture missing")
			}
			var preparation, deadline token.Pos
			ast.Inspect(body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name, ok := call.Fun.(*ast.Ident); ok && name.Name == item.prepare {
					preparation = call.Pos()
				}
				if member, ok := call.Fun.(*ast.SelectorExpr); ok && member.Sel.Name == "WithTimeout" {
					if pkg, ok := member.X.(*ast.Ident); ok && pkg.Name == "context" {
						deadline = call.Pos()
					}
				}
				return true
			})
			if preparation == token.NoPos || deadline == token.NoPos || preparation >= deadline {
				t.Fatal("fixture compilation must precede its runtime deadline")
			}
		})
	}
}
